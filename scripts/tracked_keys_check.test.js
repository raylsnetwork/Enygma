// scripts/tracked_keys_check.sh, make check's tracked-keys-check, on the repo
// and in scratch repos; and what the repo's .gitattributes and .gitignore do
// with a *.key: only the circuits' two key directories go through Git LFS
// and are offered to git, so any other key stays out of git, and one
// force-added is a plain file gitleaks reads (scripts/gitleaks_rules.test.js).
//
//   node --test scripts/tracked_keys_check.test.js   (make page-check)

const test = require('node:test');
const assert = require('node:assert');
const fs = require('fs');
const path = require('path');
const { spawnSync } = require('child_process');
const { GIT_ENV, git, makeEnv, scratchRepo } = require('./test_git');

const ROOT = path.join(__dirname, '..');
const SCRIPT = path.join(__dirname, 'tracked_keys_check.sh');
const RETAIL = 'enygma_retail_payments/gnark_circuits/scripts/keys';
const PAYMENTS = 'enygma_payments/gnark-server/keys';

// repoWith makes a scratch repo with the repo's .gitattributes and .gitignore
// and files (path → content), all committed (git add -f, past .gitignore);
// the caller removes it.
function repoWith(files) {
  const dir = scratchRepo('tracked-keys');
  for (const f of ['.gitattributes', '.gitignore']) fs.copyFileSync(path.join(ROOT, f), path.join(dir, f));
  for (const [f, c] of Object.entries(files)) {
    fs.mkdirSync(path.dirname(path.join(dir, f)), { recursive: true });
    fs.writeFileSync(path.join(dir, f), c);
  }
  git(dir, 'add', '-f', '.');
  git(dir, 'commit', '-qm', 'keys');
  return dir;
}

// check runs the script in dir with the listed keys; it returns its exit
// status and output.
function check(dir, listed) {
  const r = spawnSync('bash', [SCRIPT, ...listed], { cwd: dir, env: GIT_ENV, encoding: 'utf8' });
  return { code: r.status, out: r.stdout + r.stderr };
}

const KEYS = [`${RETAIL}/PaymentPK.key`, `${PAYMENTS}/EnygmaVk.key`, `${PAYMENTS}/zkdvp/DepositPk.key`];
const keyFiles = (extra = {}) => ({ ...Object.fromEntries(KEYS.map((k) => [k, 'key\n'])), ...extra });

test("make tracked-keys-check passes on the repo: TRACKED_KEYS is git's every *.key, each in LFS", () => {
  const r = spawnSync('make', ['--no-print-directory', 'tracked-keys-check'], { cwd: ROOT, env: makeEnv, encoding: 'utf8' });
  assert.strictEqual(r.status, 0, r.stdout + r.stderr);
  assert.match(r.stdout, /tracked keys: the 22 circuit keys TRACKED_KEYS lists, all in Git LFS/);
});

test('passes when the tracked *.key files are the listed keys, each in LFS', () => {
  const dir = repoWith(keyFiles({ 'README.md': 'x\n' }));
  try {
    const r = check(dir, KEYS);
    assert.strictEqual(r.code, 0, r.out);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('fails naming a tracked *.key the list leaves out (a TLS key committed by mistake)', () => {
  const dir = repoWith(keyFiles({ 'enygma_payments/gnark-server/prover.key': '-----BEGIN PRIVATE KEY-----\n' }));
  try {
    const r = check(dir, KEYS);
    assert.strictEqual(r.code, 1, r.out);
    assert.match(r.out, /enygma_payments\/gnark-server\/prover\.key is a tracked \*\.key that TRACKED_KEYS does not list/);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('fails naming a listed key git does not track', () => {
  const dir = repoWith(keyFiles());
  try {
    const r = check(dir, [...KEYS, `${RETAIL}/GoneVK.key`]);
    assert.strictEqual(r.code, 1, r.out);
    assert.match(r.out, /TRACKED_KEYS lists enygma_retail_payments\/gnark_circuits\/scripts\/keys\/GoneVK\.key, which git does not track/);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('fails naming a listed key .gitattributes does not send through LFS', () => {
  const dir = repoWith(keyFiles({ 'other/Circuit.key': 'key\n' }));
  try {
    const r = check(dir, [...KEYS, 'other/Circuit.key']);
    assert.strictEqual(r.code, 1, r.out);
    assert.match(r.out, /other\/Circuit\.key is not stored through Git LFS/);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test('fails, naming its usage, on an empty list', () => {
  const dir = repoWith(keyFiles());
  try {
    const r = check(dir, []);
    assert.strictEqual(r.code, 2, r.out);
    assert.match(r.out, /usage: .*TRACKED_KEYS is empty/);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

// ignored says whether the repo's .gitignore keeps each path out of git
// (git check-ignore --no-index: as if untracked).
function ignored(paths) {
  // A non-matching line, or a match on a negation (!pattern), is not ignored.
  const out = git(ROOT, 'check-ignore', '--no-index', '--verbose', '--non-matching', ...paths);
  return Object.fromEntries(out.split('\n').map((l) => {
    const [src, p] = l.split('\t');
    return [p, src !== '::' && !/:!/.test(src)];
  }));
}

test("the repo's .gitignore keeps a stray key and local settings out of git, and offers the circuits' keys", () => {
  const out = [
    'enygma_ceremony/cmd/ceremony/sign.key',
    'enygma_payments/gnark-server/prover.key',
    `${PAYMENTS}/BurnPk.key`,
    `${PAYMENTS}/RelayerPk.key`,
    '.env',
    'enygma_dvp/.env',
    'enygma_dvp/networks.config.js',
  ];
  const offered = [`${RETAIL}/NewPK.key`, `${PAYMENTS}/NewPk.key`, `${PAYMENTS}/zkdvp/NewPk.key`, '.env.example'];
  const got = ignored([...out, ...offered]);
  assert.deepStrictEqual(got, { ...Object.fromEntries(out.map((p) => [p, true])), ...Object.fromEntries(offered.map((p) => [p, false])) });
});

// lfs returns each path's filter attribute under the repo's .gitattributes.
function lfs(paths) {
  const out = git(ROOT, 'check-attr', 'filter', '--', ...paths);
  return Object.fromEntries(out.split('\n').map((l) => {
    const m = /^(.*): filter: (.*)$/.exec(l);
    assert.ok(m, l);
    return [m[1], m[2]];
  }));
}

test("the repo's .gitattributes sends only the circuits' two key directories through LFS", () => {
  assert.deepStrictEqual(lfs([
    `${RETAIL}/PaymentPK.key`, `${PAYMENTS}/EnygmaPk.key`, `${PAYMENTS}/zkdvp/WithdrawPk6.key`,
    'enygma_payments/gnark-server/prover.key', 'enygma_ceremony/cmd/ceremony/sign.key', 'prover.key',
  ]), {
    [`${RETAIL}/PaymentPK.key`]: 'lfs',
    [`${PAYMENTS}/EnygmaPk.key`]: 'lfs',
    [`${PAYMENTS}/zkdvp/WithdrawPk6.key`]: 'lfs',
    'enygma_payments/gnark-server/prover.key': 'unspecified',
    'enygma_ceremony/cmd/ceremony/sign.key': 'unspecified',
    'prover.key': 'unspecified',
  });
});
