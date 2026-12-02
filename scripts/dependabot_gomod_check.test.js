// scripts/dependabot_gomod_check.sh, CI's check that Dependabot's gomod entry
// names every Go module: on the repo, and in scratch repos with a
// dependabot.yml of a given shape; and that ci.yml's discover job runs it.
//
//   node --test scripts/dependabot_gomod_check.test.js   (make page-check)

const test = require('node:test');
const assert = require('node:assert');
const fs = require('fs');
const path = require('path');
const { spawnSync } = require('child_process');
const { GIT_ENV, git, scratchRepo } = require('./test_git');

const ROOT = path.join(__dirname, '..');
const SCRIPT = path.join(__dirname, 'dependabot_gomod_check.sh');
const REAL = fs.readFileSync(path.join(ROOT, '.github/dependabot.yml'), 'utf8');

// check runs the script in a scratch repo holding config as its
// dependabot.yml and a go.mod in each of modules; it returns its exit
// status and output.
function check(config, modules) {
  const dir = scratchRepo('dependabot-gomod');
  try {
    fs.mkdirSync(path.join(dir, '.github'));
    fs.writeFileSync(path.join(dir, '.github/dependabot.yml'), config);
    for (const m of modules) {
      fs.mkdirSync(path.join(dir, m), { recursive: true });
      fs.writeFileSync(path.join(dir, m, 'go.mod'), 'module example\n\ngo 1.26.0\n');
    }
    git(dir, 'add', '.');
    git(dir, 'commit', '-qm', 'modules');
    const r = spawnSync('bash', [SCRIPT], { cwd: dir, env: GIT_ENV, encoding: 'utf8' });
    return { code: r.status, out: r.stdout + r.stderr };
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
}

test("the repo's every Go module is in dependabot.yml's gomod directories", () => {
  const r = spawnSync('bash', [SCRIPT], { cwd: ROOT, env: GIT_ENV, encoding: 'utf8' });
  assert.strictEqual(r.status, 0, r.stdout + r.stderr);
});

test('passes on modules the gomod entry names, with the real dependabot.yml', () => {
  const r = check(REAL, ['enygma_ceremony', 'enygma_dvp/src']);
  assert.strictEqual(r.code, 0, r.out);
});

test('fails naming a module the gomod entry does not name', () => {
  const r = check(REAL, ['enygma_ceremony', 'enygma_newmodule']);
  assert.strictEqual(r.code, 1, r.out);
  assert.match(r.out, /enygma_newmodule has a go\.mod but is not in \.github\/dependabot\.yml's gomod directories/);
  assert.doesNotMatch(r.out, /enygma_ceremony has/);
});

test('a module in a dir only the npm entry names is not covered', () => {
  // "/enygma_dvp", "/scripts" and "/enygma_demo" are npm directories.
  for (const m of ['enygma_dvp', 'scripts', 'enygma_demo']) {
    const r = check(REAL, [m]);
    assert.strictEqual(r.code, 1, `${m}: ${r.out}`);
    assert.match(r.out, new RegExp(`${m} has a go\\.mod but is not in`));
  }
});

test('fails, rather than pass having read nothing, on a dependabot.yml with no gomod entry', () => {
  const npmOnly = 'version: 2\nupdates:\n  - package-ecosystem: npm\n    directories:\n      - "/enygma_dvp"\n';
  const r = check(npmOnly, []);
  assert.strictEqual(r.code, 1, r.out);
  assert.match(r.out, /no gomod directories read/);
});

test('fails on a gomod directories item that is not one quoted path', () => {
  const r = check(REAL.replace('      - "/enygma_ceremony"\n', '      - /enygma_ceremony\n'), ['enygma_dvp/src']);
  assert.strictEqual(r.code, 1, r.out);
  assert.match(r.out, /not one quoted path: +- \/enygma_ceremony/);
});

test("ci.yml's discover job runs the script", () => {
  const yml = fs.readFileSync(path.join(ROOT, '.github/workflows/ci.yml'), 'utf8');
  const step = /- name: Every Go module is listed in dependabot\.yml\n {8}run: (.*)\n/.exec(yml);
  assert.ok(step, 'ci.yml has no "Every Go module is listed in dependabot.yml" step with a one-line run');
  assert.strictEqual(step[1], 'bash scripts/dependabot_gomod_check.sh');
});
