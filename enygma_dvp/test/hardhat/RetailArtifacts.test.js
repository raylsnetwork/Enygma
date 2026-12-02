// The retail deploy (enygma_retail_payments/scripts/cmd/deploy) deploys
// committed artifacts as they are, so each must be the build of its source
// (#415, #421). Most are copies of this project's artifacts in
// enygma_retail_payments/contracts/abis/, the entries of
// enygma_retail_payments/scripts/copy_dvp_abis.sh; the rest are built from
// retail's own sources, the entries of scripts/retail_artifacts.js. This spec
// checks each against a fresh build, and that the deploy loads no artifact
// outside the two lists. Poseidon.sol's build is circomlibjs's, which
// hardhat.config.js writes after each compile (PoseidonArtifacts.test.js
// checks it).
const { expect } = require("chai");
const hre = require("hardhat");
const fs = require("fs");
const path = require("path");
const { RETAIL_BUILDS, buildRetailArtifacts } = require("../../scripts/retail_artifacts.js");

const { artifacts } = hre;
const RETAIL = path.join(__dirname, "../../../enygma_retail_payments");
const SCRIPT = path.join(RETAIL, "scripts/copy_dvp_abis.sh");
const ABIS = path.join(RETAIL, "contracts/abis");
const DEPLOY = path.join(RETAIL, "scripts/cmd/deploy");

// copiedArtifacts returns the ARTIFACTS entries of copy_dvp_abis.sh: each an
// artifact's path under enygma_dvp/artifacts, <sourceName>/<contract>.json.
function copiedArtifacts() {
  const block = fs.readFileSync(SCRIPT, "utf8").match(/^ARTIFACTS=\(\n([\s\S]*?)^\)/m);
  expect(block, "copy_dvp_abis.sh has no ARTIFACTS=( … ) list").to.not.equal(null);
  return block[1]
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line && !line.startsWith("#"));
}

// sortedKeys returns value with every object's keys in sorted order.
function sortedKeys(value) {
  if (Array.isArray(value)) return value.map(sortedKeys);
  if (value === null || typeof value !== "object") return value;
  return Object.fromEntries(Object.keys(value).sort().map((key) => [key, sortedKeys(value[key])]));
}

// abiEntries returns an ABI's entries as sorted JSON strings: solc and forge
// write the same entries in different orders.
function abiEntries(abi) {
  return abi.map((entry) => JSON.stringify(sortedKeys(entry))).sort();
}

// The functions of cmd/deploy that read a file, and the argument of each that
// names the artifact it reads: a contract name, for contracts/abis/<name>.json,
// or a path, filepath.Join(projectRoot, "<dir>", …, "<file>.json"). loadConfig
// reads enygmapayment.config.json, no artifact.
const READERS = {
  loadConfig: null,
  loadArtifact: { arg: 0, kind: "name" },
  deployContract: { arg: 2, kind: "name" },
  deployContractWithArgs: { arg: 2, kind: "name" },
  deployContractWithLibraries: { arg: 2, kind: "name" },
  deployContractFromPath: { arg: 2, kind: "path" },
};
const READS_A_FILE = /\b(os\.(ReadFile|Open|OpenFile|ReadDir)|ioutil\.ReadFile)\(/;

// deployFunctions returns the functions of cmd/deploy's Go files (tests
// aside), each with its name and its text without comment lines; the text
// before the first function is "(package level)".
function deployFunctions() {
  const files = fs.readdirSync(DEPLOY).filter((file) => file.endsWith(".go") && !file.endsWith("_test.go"));
  expect(files, "cmd/deploy has no Go files").to.not.deep.equal([]);
  const functions = [];
  for (const file of files) {
    const text = fs
      .readFileSync(path.join(DEPLOY, file), "utf8")
      .split("\n")
      .filter((line) => !line.trim().startsWith("//"))
      .join("\n");
    const chunks = text.split(/^(?=func )/m);
    for (const chunk of chunks) {
      const name = chunk.match(/^func (?:\([^)]*\)\s*)?(\w+)/);
      functions.push({ name: name ? name[1] : "(package level)", file, body: chunk });
    }
  }
  return functions;
}

// callArgs returns the top-level arguments of the call whose "(" is at
// text[open], each as written.
function callArgs(text, open) {
  const args = [];
  let depth = 0;
  let start = open + 1;
  for (let i = open; i < text.length; i++) {
    const c = text[i];
    if (c === '"' || c === "`") {
      const end = c === "`" ? text.indexOf("`", i + 1) : text.slice(i + 1).search(/(?<!\\)"/) + i + 1;
      i = end;
    } else if (c === "(" || c === "[" || c === "{") {
      depth++;
    } else if (c === ")" || c === "]" || c === "}") {
      depth--;
      if (depth === 0) {
        args.push(text.slice(start, i).trim());
        return args;
      }
    } else if (c === "," && depth === 1) {
      args.push(text.slice(start, i).trim());
      start = i + 1;
    }
  }
  throw new Error(`unclosed call at ${text.slice(open, open + 60)}`);
}

// artifactPath returns the artifact path, under enygma_retail_payments, that
// a reader's argument names, or null when the argument is not a literal.
function artifactPath(kind, arg) {
  if (kind === "name") {
    const name = arg.match(/^"(\w+)"$/);
    return name ? `contracts/abis/${name[1]}.json` : null;
  }
  const join = arg.match(/^filepath\.Join\(\s*projectRoot((?:\s*,\s*"[\w.-]+")+)\s*,?\s*\)$/s);
  return join ? [...join[1].matchAll(/"([\w.-]+)"/g)].map((m) => m[1]).join("/") : null;
}

// deployedArtifacts returns the artifact paths cmd/deploy loads, read from
// each call of a READERS function outside the READERS functions themselves.
function deployedArtifacts() {
  const functions = deployFunctions();
  const unknown = functions.filter((f) => READS_A_FILE.test(f.body) && !(f.name in READERS));
  expect(
    unknown.map((f) => `${f.file}: ${f.name}`),
    "these read a file: add each to RetailArtifacts.test.js's READERS with the argument naming what it reads",
  ).to.deep.equal([]);
  const gone = Object.keys(READERS).filter((name) => !functions.some((f) => f.name === name));
  expect(gone, "READERS in RetailArtifacts.test.js names functions cmd/deploy no longer has").to.deep.equal([]);

  const paths = [];
  const unreadable = [];
  for (const f of functions.filter((fn) => !(fn.name in READERS))) {
    for (const [name, reader] of Object.entries(READERS)) {
      if (!reader) continue;
      for (const call of f.body.matchAll(new RegExp(`\\b${name}\\(`, "g"))) {
        const arg = callArgs(f.body, call.index + name.length)[reader.arg] || "";
        const found = artifactPath(reader.kind, arg);
        if (found) paths.push(found);
        else unreadable.push(`${f.file}: ${f.name} calls ${name} with ${arg}`);
      }
    }
  }
  expect(unreadable, "cannot read which artifact these calls load: name it with a literal").to.deep.equal([]);
  return paths;
}

describe("Retail's copies of enygma_dvp artifacts", function () {
  const entries = copiedArtifacts();

  it("lists at least the Verifier the retail deploy ships", function () {
    expect(entries).to.include("contracts/core/contracts/Verifier.sol/Verifier.json");
  });

  for (const entry of entries) {
    const sourceName = path.dirname(entry);
    const contract = path.basename(entry, ".json");
    const file = path.basename(entry);
    const copyPath = path.join(path.relative(path.join(RETAIL, ".."), ABIS), file);

    it(`${copyPath} is this project's build of ${sourceName}`, async function () {
      const built = await artifacts.readArtifact(`${sourceName}:${contract}`);
      const copy = JSON.parse(fs.readFileSync(path.join(ABIS, file), "utf8"));
      const fix = `: copy enygma_dvp/artifacts/${entry} over ${copyPath} (bash enygma_retail_payments/scripts/copy_dvp_abis.sh)`;
      expect(copy.sourceName, `${copyPath}'s sourceName` + fix).to.equal(sourceName);
      // === rather than equal: a failure would print both bytecodes, tens of KB.
      expect(copy.bytecode === built.bytecode, `${copyPath}'s creation bytecode differs from the build` + fix).to.equal(true);
      expect(copy.deployedBytecode === built.deployedBytecode, `${copyPath}'s runtime bytecode differs from the build` + fix).to.equal(true);
      expect(copy.abi, `${copyPath}'s ABI differs from the build` + fix).to.deep.equal(built.abi);
    });
  }

  it("holds no file in contracts/abis/ that copy_dvp_abis.sh does not copy", function () {
    const copied = entries.map((entry) => path.basename(entry));
    const stray = fs.readdirSync(ABIS).filter((file) => !copied.includes(file));
    expect(stray, "add these to copy_dvp_abis.sh's ARTIFACTS, or delete them if retail never loads them").to.deep.equal([]);
  });
});

describe("Retail's builds of its own sources", function () {
  let builds;

  before(async function () {
    builds = await buildRetailArtifacts(hre);
  });

  for (const { source, contract, artifact } of RETAIL_BUILDS) {
    const shown = `enygma_retail_payments/${artifact}`;

    it(`${shown} is the build of ${source}`, function () {
      const { build } = builds.find((b) => b.artifact === artifact);
      const committed = JSON.parse(fs.readFileSync(path.join(RETAIL, artifact), "utf8"));
      const fix = `: write it again (npx hardhat run scripts/retail_artifacts.js, in enygma_dvp)`;
      expect(committed.contractName, `${shown}'s contractName` + fix).to.equal(contract);
      expect(committed.sourceName, `${shown}'s sourceName` + fix).to.equal(source);
      // === rather than equal: a failure would print both bytecodes.
      expect(committed.bytecode === build.bytecode, `${shown}'s creation bytecode differs from the build` + fix).to.equal(true);
      expect(committed.deployedBytecode === build.deployedBytecode, `${shown}'s runtime bytecode differs from the build` + fix).to.equal(true);
      expect(abiEntries(committed.abi), `${shown}'s ABI differs from the build` + fix).to.deep.equal(abiEntries(build.abi));
    });
  }
});

describe("The artifacts the retail deploy loads", function () {
  it("are each a copy or a build this spec checks", function () {
    const loaded = deployedArtifacts();
    expect(loaded, "found no deploy of the Verifier or the UserRegistry in cmd/deploy").to.include.members([
      "contracts/abis/Verifier.json",
      "contracts/user_registry/UserRegistry.json",
    ]);
    const pinned = [
      ...copiedArtifacts().map((entry) => `contracts/abis/${path.basename(entry)}`),
      ...RETAIL_BUILDS.map((b) => b.artifact),
    ];
    const unpinned = [...new Set(loaded.filter((p) => !pinned.includes(p)))];
    expect(
      unpinned,
      "cmd/deploy loads these, which nothing pins: copy them with copy_dvp_abis.sh or build them in scripts/retail_artifacts.js",
    ).to.deep.equal([]);
  });
});
