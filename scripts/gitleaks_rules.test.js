// The repo's gitleaks config (.gitleaks.toml), with its .gitattributes and
// .gitignore, finds the keys it is for, as the pre-commit hook and CI's
// gitleaks workflow run it: a private key saved as *.key outside the
// circuits' key directories is committed as itself, not as a Git LFS
// pointer, so both runs read it; and the setup ceremony's signing key
// (`rayls-ceremony signing-key`'s file) is flagged by its own rule. Every key is
// made here, in a scratch repo or dir, and removed with it.
//
//   node --test scripts/gitleaks_rules.test.js   (the gitleaks workflow)
//
// Needs gitleaks (8.30.1, as CI pins it) and git-lfs on PATH. Without them
// it skips, except under CI, where it fails.

const test = require('node:test');
const assert = require('node:assert');
const crypto = require('crypto');
const fs = require('fs');
const os = require('os');
const path = require('path');
const { spawnSync } = require('child_process');
const { GIT_ENV, git, scratchRepo } = require('./test_git');

const ROOT = path.join(__dirname, '..');

// tools says whether gitleaks and git-lfs run; under CI their absence fails
// the test rather than skip it.
function tools(t) {
  const ok = ['gitleaks version', 'git-lfs version'].every((c) => {
    const [cmd, ...args] = c.split(' ');
    return spawnSync(cmd, args, { env: GIT_ENV, encoding: 'utf8' }).status === 0;
  });
  if (!ok) {
    assert.ok(!process.env.CI, 'gitleaks and git-lfs must be on PATH in CI');
    t.skip('needs gitleaks and git-lfs');
  }
  return ok;
}

// gitleaks runs gitleaks with args in dir and the repo's config, and returns
// each finding as "<file> <rule>".
function gitleaks(dir, ...args) {
  const report = path.join(os.tmpdir(), `gitleaks-rules-${process.pid}-${crypto.randomUUID()}.json`);
  try {
    const r = spawnSync('gitleaks', [...args, '--config', path.join(ROOT, '.gitleaks.toml'), '--redact', '--no-banner',
      '--exit-code', '3', '--report-format', 'json', '--report-path', report], { cwd: dir, env: GIT_ENV, encoding: 'utf8' });
    assert.ok(r.status === 0 || r.status === 3, r.stdout + r.stderr);
    return JSON.parse(fs.readFileSync(report, 'utf8')).map((f) => `${f.File} ${f.RuleID}`).sort();
  } finally {
    fs.rmSync(report, { force: true });
  }
}

// signingKey returns a key file's text as `rayls-ceremony signing-key` writes it.
const signingKey = () => `ed25519-seed:${crypto.randomBytes(32).toString('hex')}\n`;

test('a private key force-added as *.key outside the key directories is committed as itself, and both gitleaks runs report it', (t) => {
  if (!tools(t)) return;
  const dir = scratchRepo('gitleaks-key');
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  for (const f of ['.gitattributes', '.gitignore', '.gitleaksignore']) fs.copyFileSync(path.join(ROOT, f), path.join(dir, f));
  // The clone's LFS filters, as `git lfs install` sets them for a developer.
  git(dir, 'lfs', 'install', '--local', '--skip-smudge');
  git(dir, 'add', '-A');
  git(dir, 'commit', '-qm', 'base');

  const { privateKey } = crypto.generateKeyPairSync('ec', { namedCurve: 'P-256' });
  const pem = privateKey.export({ type: 'pkcs8', format: 'pem' });
  const key = 'enygma_payments/gnark-server/prover.key';
  fs.mkdirSync(path.join(dir, path.dirname(key)), { recursive: true });
  fs.writeFileSync(path.join(dir, key), pem);
  git(dir, 'add', '-f', key);

  // The pre-commit hook's command (gitleaks' .pre-commit-hooks.yaml at v8.30.1).
  assert.deepStrictEqual(gitleaks(dir, 'git', '--pre-commit', '--staged'), [`${key} private-key`]);
  git(dir, 'commit', '-qm', 'add a key');
  // CI's command (.github/workflows/gitleaks.yml).
  assert.deepStrictEqual(gitleaks(dir, 'detect', '--source', '.'), [`${key} private-key`]);
  assert.strictEqual(git(dir, 'cat-file', '-p', `HEAD:${key}`), pem.trim(), 'git holds the key itself, not an LFS pointer');
});

test("the setup ceremony's signing key is flagged by its own rule", (t) => {
  if (!tools(t)) return;
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'gitleaks-sign-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  fs.writeFileSync(path.join(dir, 'sign.key'), signingKey());
  assert.deepStrictEqual(gitleaks(dir, 'dir', '.'), ['sign.key enygma-ceremony-signing-key']);
});
