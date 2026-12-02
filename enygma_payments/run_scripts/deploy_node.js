#!/usr/bin/env node
/**
 * Deploy Enygma + EnygmaVerifier using ethers.js (from contracts/enygma/node_modules).
 * Writes run_scripts/build/enygma/web3/deploy_receipts.json.
 *
 * Usage (from enygma_payments/ root):
 *   OWNER_KEY=34d091c661... node run_scripts/deploy_node.js
 */
const { ethers } = require("../contracts/enygma/node_modules/ethers");
const { execFileSync } = require("node:child_process");
const fs   = require("fs");
const path = require("path");

// Hardhat account[0] — well-known default dev key, public, never a security
// boundary (see .gitleaks.toml, which allowlists it by exact value).
const DEFAULT_OWNER_KEY = "34d091c661db4c814d65c8ae9277b7055c0dde5a752ce5a3fdfd4ea11a8f7154";
const LOCAL_CHAIN_ID = 1337;
const CHAIN_ID       = parseInt(process.env.CHAIN_ID || String(LOCAL_CHAIN_ID));
const RPC_URL        = process.env.RPC_URL    || "http://127.0.0.1:8545";
const EPOCH_INTERVAL = parseInt(process.env.EPOCH_INTERVAL || "1");
// Bounds on Enygma's verifierChangeDelay, in seconds: the contract's
// MAX_VERIFIER_CHANGE_DELAY, and the least this script deploys outside local Hardhat.
const MIN_REMOTE_VERIFIER_CHANGE_DELAY = 24 * 60 * 60;
const MAX_VERIFIER_CHANGE_DELAY = 30 * 24 * 60 * 60;

const ROOT          = path.join(__dirname, "..");
const CONTRACTS_DIR = path.join(ROOT, "contracts", "enygma", "artifacts", "contracts");
const RECEIPTS_PATH = path.join(ROOT, "run_scripts", "build", "enygma", "web3", "deploy_receipts.json");

async function deploy(wallet, artifact, constructorArgs = []) {
  const factory = new ethers.ContractFactory(artifact.abi, artifact.bytecode, wallet);
  const contract = await factory.deploy(...constructorArgs);
  await contract.deploymentTransaction().wait();
  const addr = await contract.getAddress();
  console.log("  deployed at:", addr);
  return addr;
}

// Keep every RPC request on the local endpoint while using either local default.
function localRpcRequest(missingSettings) {
  const request = new ethers.FetchRequest(RPC_URL);
  const getUrl = request.getUrlFunc;
  request.getUrlFunc = async (req, signal) => {
    const response = await getUrl(req, signal);
    if (response.statusCode >= 300 && response.statusCode < 400) {
      throw new Error(`set ${missingSettings} when the local RPC redirects`);
    }
    return response;
  };
  return request;
}

// Seconds before an occupied verifier slot can be replaced, from VERIFIER_CHANGE_DELAY:
// whole seconds in digits only, from one day to 30 days outside local Hardhat; on
// local Hardhat zero (replace at once) is allowed, and the default.
function verifierChangeDelay(value, localChain) {
  if (!value && localChain) return 0;
  if (!/^[0-9]+$/.test(value ?? "")) {
    throw new Error(`set VERIFIER_CHANGE_DELAY to a whole number of seconds, digits only (got ${JSON.stringify(value)})`);
  }
  const delay = Number(value);
  const least = localChain ? 0 : MIN_REMOTE_VERIFIER_CHANGE_DELAY;
  if (delay < least || delay > MAX_VERIFIER_CHANGE_DELAY) {
    throw new Error(`set VERIFIER_CHANGE_DELAY between ${least} and ${MAX_VERIFIER_CHANGE_DELAY} seconds${localChain ? "" : " outside local Hardhat"} (got ${value})`);
  }
  return delay;
}

async function main() {
  const verifierArtifactPath = path.join(CONTRACTS_DIR, "EnygmaVerifier.sol", "Verifier.json");
  const localChain = CHAIN_ID === LOCAL_CHAIN_ID && ["http://127.0.0.1:8545", "http://localhost:8545"].includes(RPC_URL);
  const missingSettings = ["OWNER_KEY", "VERIFIER_CHANGE_DELAY"]
    .filter(name => !process.env[name])
    .join(" and ");
  if (missingSettings && !localChain) {
    throw new Error(`set ${missingSettings} for deployments outside local Hardhat`);
  }
  const VERIFIER_CHANGE_DELAY = verifierChangeDelay(process.env.VERIFIER_CHANGE_DELAY, localChain);
  const connection = missingSettings ? localRpcRequest(missingSettings) : RPC_URL;
  const provider = new ethers.JsonRpcProvider(connection, CHAIN_ID);
  if (missingSettings) {
    const rpcChainId = await provider.send("eth_chainId", []).catch(() => null);
    if (rpcChainId !== `0x${LOCAL_CHAIN_ID.toString(16)}`) {
      throw new Error(`set ${missingSettings} when the local RPC cannot confirm chain ID ${LOCAL_CHAIN_ID}`);
    }
  }
  const reviewedPath = process.env.REVIEWED_VERIFIER_ARTIFACT;
  if (!localChain && !reviewedPath) {
    throw new Error("set REVIEWED_VERIFIER_ARTIFACT to the reviewed transfer verifier build for remote deployment");
  }
  const reviewedArtifactPath = reviewedPath ? path.resolve(reviewedPath) : verifierArtifactPath;
  const reviewedArtifact = JSON.parse(fs.readFileSync(reviewedArtifactPath));
  const verifierArtifact = JSON.parse(fs.readFileSync(verifierArtifactPath));
  if (reviewedArtifact.deployedBytecode !== verifierArtifact.deployedBytecode) {
    throw new Error("local verifier build differs from the reviewed runtime");
  }
  if (!localChain) {
    execFileSync("bash", [path.join(__dirname, "verify_production_keys.sh"), reviewedArtifactPath], { stdio: "inherit" });
  }
  const wallet = new ethers.NonceManager(new ethers.Wallet(process.env.OWNER_KEY || DEFAULT_OWNER_KEY, provider));
  console.log("Deployer:", await wallet.getAddress());
  console.log("Block:", await provider.getBlockNumber());

  console.log(`\nDeploying Enygma (epochInterval=${EPOCH_INTERVAL}, verifierChangeDelay=${VERIFIER_CHANGE_DELAY})...`);
  const enygmaArtifact = JSON.parse(fs.readFileSync(path.join(CONTRACTS_DIR, "Enygma.sol", "Enygma.json")));
  const tokenAddr = await deploy(wallet, enygmaArtifact, [EPOCH_INTERVAL, VERIFIER_CHANGE_DELAY]);

  console.log("\nDeploying EnygmaVerifier...");
  const verifierAddr = await deploy(wallet, verifierArtifact, []);

  execFileSync("go", [
    "run", "./cmd/verify_deployed_verifier",
    "-vk", "keys/EnygmaVk.key",
    "-artifact", reviewedArtifactPath,
    "-rpc", RPC_URL,
    "-address", verifierAddr,
  ], { cwd: path.join(ROOT, "gnark-server"), stdio: "inherit" });

  const receipts = {
    TOKEN:    { contractAddress: tokenAddr },
    VERIFIER: { contractAddress: verifierAddr, runtimeHash: ethers.keccak256(reviewedArtifact.deployedBytecode) },
  };

  fs.mkdirSync(path.dirname(RECEIPTS_PATH), { recursive: true });
  fs.writeFileSync(RECEIPTS_PATH, JSON.stringify(receipts, null, 2));
  console.log("\nWrote", RECEIPTS_PATH);
  console.log(JSON.stringify(receipts, null, 2));
}

main().catch(e => { console.error(e); process.exit(1); });
