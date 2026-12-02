// Builds the contracts that enygma_retail_payments deploys from its own
// Solidity sources (the rest it deploys are copies of this project's build,
// scripts/copy_dvp_abis.sh there), in the Hardhat artifact shape.
// test/hardhat/RetailArtifacts.test.js compares each committed artifact with
// this build. After changing one of the sources, write the artifacts again and
// commit them:
//
//   npx hardhat run scripts/retail_artifacts.js   (from enygma_dvp)
//
// Each source is compiled alone with solc 0.8.24, via-IR, EVM target paris
// and 800 optimizer runs (the settings of hardhat.config.js), and with no
// metadata appended, so the bytecode depends on the source and these settings
// alone: a forge build with the same settings, bytecode_hash = "none" and
// cbor_metadata = false, gives the same bytecode.
const fs = require("fs");
const path = require("path");
const {
  TASK_COMPILE_SOLIDITY_GET_SOLC_BUILD,
  TASK_COMPILE_SOLIDITY_RUN_SOLC,
  TASK_COMPILE_SOLIDITY_RUN_SOLCJS,
} = require("hardhat/builtin-tasks/task-names");

const RETAIL = path.join(__dirname, "../../enygma_retail_payments");

// Each entry: a source's path under enygma_retail_payments and the contract in
// it. The artifact is <the source's directory>/<contract>.json.
const RETAIL_BUILDS = [
  "contracts/user_registry/UserRegistry.sol:UserRegistry",
  "private_tags/contracts/TagChannelRegistry.sol:TagChannelRegistry",
  "private_tags/contracts/TagRegistry.sol:TagRegistry",
].map((entry) => {
  const [source, contract] = entry.split(":");
  return { source, contract, artifact: path.join(path.dirname(source), `${contract}.json`) };
});

const SOLC_VERSION = "0.8.24";
const SETTINGS = {
  viaIR: true,
  evmVersion: "paris",
  optimizer: { enabled: true, runs: 800 },
  metadata: { bytecodeHash: "none", appendCBOR: false },
  outputSelection: {
    "*": {
      "*": [
        "abi",
        "evm.bytecode.object",
        "evm.bytecode.linkReferences",
        "evm.deployedBytecode.object",
        "evm.deployedBytecode.linkReferences",
      ],
    },
  },
};

// buildRetailArtifacts compiles each RETAIL_BUILDS source and returns the
// entries, each with the artifact its build makes.
async function buildRetailArtifacts(hre) {
  const solc = await hre.run(TASK_COMPILE_SOLIDITY_GET_SOLC_BUILD, { quiet: true, solcVersion: SOLC_VERSION });
  const built = [];
  for (const entry of RETAIL_BUILDS) {
    const input = {
      language: "Solidity",
      sources: { [entry.source]: { content: fs.readFileSync(path.join(RETAIL, entry.source), "utf8") } },
      settings: SETTINGS,
    };
    const output = solc.isSolcJs
      ? await hre.run(TASK_COMPILE_SOLIDITY_RUN_SOLCJS, { input, solcJsPath: solc.compilerPath })
      : await hre.run(TASK_COMPILE_SOLIDITY_RUN_SOLC, { input, solcPath: solc.compilerPath, solcVersion: SOLC_VERSION });
    const errors = (output.errors || []).filter((e) => e.severity === "error");
    if (errors.length > 0) {
      throw new Error(`${entry.source} does not compile:\n${errors.map((e) => e.formattedMessage).join("\n")}`);
    }
    const compiled = output.contracts && output.contracts[entry.source] && output.contracts[entry.source][entry.contract];
    if (!compiled) {
      throw new Error(`solc's output for ${entry.source} has no contract ${entry.contract}`);
    }
    built.push({
      ...entry,
      build: {
        _format: "hh-sol-artifact-1",
        contractName: entry.contract,
        sourceName: entry.source,
        abi: compiled.abi,
        bytecode: `0x${compiled.evm.bytecode.object}`,
        deployedBytecode: `0x${compiled.evm.deployedBytecode.object}`,
        linkReferences: compiled.evm.bytecode.linkReferences,
        deployedLinkReferences: compiled.evm.deployedBytecode.linkReferences,
      },
    });
  }
  return built;
}

// writeRetailArtifacts builds each RETAIL_BUILDS source and writes its artifact.
async function writeRetailArtifacts(hre) {
  for (const { artifact, build } of await buildRetailArtifacts(hre)) {
    fs.writeFileSync(path.join(RETAIL, artifact), `${JSON.stringify(build, null, 2)}\n`);
    console.log(`wrote enygma_retail_payments/${artifact}`);
  }
}

module.exports = { RETAIL_BUILDS, buildRetailArtifacts };

if (require.main === module) {
  writeRetailArtifacts(require("hardhat")).catch((err) => {
    console.error(err);
    process.exitCode = 1;
  });
}
