// The ceremony's release (scripts/ceremony_release.sh, and make ceremony-dist)
// takes the tag, the coordinator's address, the repository and the commit as
// data: none that is not plain gets used (audit L14, M8), the notes give
// two-step commands that quote them, and the release is published only while
// its tag names the commit built (audit M10). Its SHA256SUMS holds one sha256
// for each program, or the build fails, and ceremony_reproducible.sh compares
// none that does not (audit CER-3).
//
//   node --test scripts/ceremony_release.test.js   (make page-check)

const test = require('node:test');
const assert = require('node:assert');
const crypto = require('crypto');
const fs = require('fs');
const os = require('os');
const path = require('path');
const { spawnSync } = require('child_process');
const { git, makeEnv, scratchRepo } = require('./test_git');

const ROOT = path.join(__dirname, '..');
const SCRIPT = path.join(__dirname, 'ceremony_release.sh');
const SHA = 'f'.repeat(40);
const KEY = 'cd'.repeat(32);
const GOOD = {
  TAG: 'ceremony-v1.2',
  CEREMONY_URL: 'https://ceremony.example.org:8443',
  CEREMONY_SIGN_KEY: KEY,
  GITHUB_REPOSITORY: 'owner/repo',
  GITHUB_SHA: SHA,
};
const FILES = ['rayls-ceremony-darwin-arm64', 'rayls-ceremony-darwin-amd64', 'rayls-ceremony-linux-amd64', 'rayls-ceremony-linux-arm64',
  'rayls-ceremony-windows-amd64.exe', 'rayls-ceremony-windows-arm64.exe'];

function tmp() {
  return fs.mkdtempSync(path.join(os.tmpdir(), 'ceremony-release-'));
}

function run(args, env, extraPath) {
  const PATH = extraPath ? `${extraPath}:${process.env.PATH}` : process.env.PATH;
  return spawnSync('bash', [SCRIPT, ...args], { env: { PATH, HOME: process.env.HOME, ...env }, encoding: 'utf8' });
}

// dist writes a dist directory with each binary and SHA256SUMS.
function dist() {
  const dir = tmp();
  const sums = FILES.map((f, i) => {
    fs.writeFileSync(path.join(dir, f), f);
    return `${String(i).repeat(64)}  ${f}`;
  });
  fs.writeFileSync(path.join(dir, 'SHA256SUMS'), sums.join('\n') + '\n');
  fs.writeFileSync(path.join(dir, 'BUILD'), 'build\n');
  return dir;
}

test('check takes plain values', () => {
  const r = run(['check'], GOOD);
  assert.strictEqual(r.status, 0, r.stderr);
});

test('check refuses a tag, an address, a repository or a commit that is not plain', () => {
  const marker = path.join(tmp(), 'ran');
  const bad = {
    TAG: [`ceremony-v1$(touch ${marker})`, 'ceremony-v1;id', 'ceremony-v1\nx', 'v1', 'ceremony-v1.', 'ceremony-v`id`'],
    CEREMONY_URL: ['', 'http://ceremony.example.org', 'https://a.example/path', 'https://a.example\nid',
      `https://a.example$(touch ${marker})`, "https://a.example'", 'https://a.example "-X main.x=y', 'https://a.example:123456'],
    CEREMONY_GITHUB_APP: [`Ov23$(touch ${marker})`, 'Ov23 x', "Ov23'", 'x'.repeat(65)],
    CEREMONY_SIGN_KEY: ['ab'.repeat(31), 'AB'.repeat(32), 'ab'.repeat(32) + '\n', `${'ab'.repeat(31)}$(touch ${marker})`, "ab'"],
    GITHUB_REPOSITORY: ['owner', 'owner/repo;id', "o/r'x"],
    GITHUB_SHA: ['abc', 'F'.repeat(40), SHA + '\n'],
  };
  for (const [name, values] of Object.entries(bad)) {
    for (const value of values) {
      const r = run(['check'], { ...GOOD, [name]: value });
      assert.notStrictEqual(r.status, 0, `${name}=${JSON.stringify(value)} was taken`);
    }
  }
  assert.ok(!fs.existsSync(marker), 'a value ran as code');
});

test('COMMANDS.txt gives two steps for each system, quoted, and the pinned origin check; the notes give none', () => {
  const dir = dist();
  const r = run(['notes', dir], GOOD);
  assert.strictEqual(r.status, 0, r.stderr);
  const commands = fs.readFileSync(path.join(dir, 'COMMANDS.txt'), 'utf8');
  const notes = fs.readFileSync(path.join(dir, 'notes.md'), 'utf8');
  for (const f of FILES) {
    assert.ok(commands.includes(`'https://github.com/owner/repo/releases/download/ceremony-v1.2/${f}'`), `no quoted download of ${f}`);
  }
  // The download and its check, then, apart, the run, which checks again: a
  // pasted block never runs a program that fails the check.
  assert.match(commands, /1\. Download and check:\ncurl -fsSLO '[^']+\/rayls-ceremony-darwin-arm64' && echo '[0-9a-f]{64}  rayls-ceremony-darwin-arm64' \| shasum -a 256 -c\n2\. Compare [0-9a-f]{64} with the announcement, then run, for Phase 1:\necho '[0-9a-f]{64}  rayls-ceremony-darwin-arm64' \| shasum -a 256 -c && chmod \+x 'rayls-ceremony-darwin-arm64' && '\.\/rayls-ceremony-darwin-arm64'\n/);
  assert.match(commands, /\nif \(\(Get-FileHash 'rayls-ceremony-windows-amd64\.exe' -Algorithm SHA256\)\.Hash -ne '[0-9a-f]{64}'\) \{ throw '[^\n]*' \}; & '\.\\rayls-ceremony-windows-amd64\.exe'\n/);
  // A Phase 2's run takes the SRS's sha256 the participant adds; pasted as
  // it is, the program stops for want of it (the second review, 17).
  assert.match(commands, /a Phase 2, this, adding a space and the SRS's sha256 the announcement gives at the end:\necho '[0-9a-f]{64}  rayls-ceremony-darwin-arm64' \| shasum -a 256 -c && chmod \+x 'rayls-ceremony-darwin-arm64' && '\.\/rayls-ceremony-darwin-arm64' join -srs-sha256\n/);
  // The run last on its line, so the sha256 added at its end is the flag's.
  assert.match(commands, /\}; & '\.\\rayls-ceremony-windows-amd64\.exe' join -srs-sha256\n/);
  assert.match(commands, /Get-FileHash 'rayls-ceremony-windows-amd64\.exe' -Algorithm SHA256\)\.Hash -eq '[0-9a-f]{64}'\) \{ 'rayls-ceremony-windows-amd64\.exe matches this release' \} else \{ throw/);
  // From source, one line each, every step only on the one before it, in
  // a new directory, and the program built there run (the second review, 13).
  const sources = commands.split('\n').filter((l) => l.includes('--no-checkout'));
  assert.strictEqual(sources.length, 4, 'not two lines from source for each shell');
  assert.ok(sources[0].startsWith('d="$(mktemp -d)" && git clone --quiet --no-checkout \'https://github.com/owner/repo.git\' "$d/src" && '), sources[0]);
  assert.ok(sources[0].endsWith(` && "$d/rayls-ceremony" join -url 'https://ceremony.example.org:8443' -sign-key '${KEY}'`), sources[0]);
  assert.strictEqual(sources[1], sources[0] + ' -srs-sha256');
  // PowerShell: each git and go run is checked before the next step.
  for (const line of sources.slice(2)) {
    const steps = line.split('; ');
    for (const [i, step] of steps.entries()) {
      if (/^(git|go) /.test(step)) {
        assert.match(steps[i + 1], /^if \(\$LASTEXITCODE -ne 0\) \{ throw /, `${step} is not checked`);
      }
    }
    assert.match(line, /if \(\(git -C "\$d\\src" rev-parse HEAD\) -ne 'f{40}'\) \{ throw /);
    assert.match(line, /& "\$d\\rayls-ceremony\.exe" join -url 'https:\/\/ceremony\.example\.org:8443' -sign-key '[0-9a-f]{64}'( -srs-sha256)?$/);
    assert.ok(!/(^|; )cd /.test(line), 'a PowerShell line changes into a directory');
  }
  // No command is a comment, which interactive zsh would run as one.
  assert.doesNotMatch(commands, /^#/m, 'COMMANDS.txt holds a comment');
  assert.ok(commands.includes("gh attestation verify FILE --repo 'owner/repo' --signer-workflow 'owner/repo/.github/workflows/ceremony-release.yml' --source-ref 'refs/tags/ceremony-v1.2' --source-digest '" + SHA + "' --deny-self-hosted-runners"),
    'the origin check is not pinned');
  assert.ok(commands.includes("gh release verify-asset 'ceremony-v1.2' FILE --repo 'owner/repo'"), 'no check that a file is this release\'s');
  // Each line pastes as it is: no placeholder the shell reads as a redirection.
  assert.doesNotMatch(commands, /<[a-z ]+>/, 'COMMANDS.txt holds a <placeholder>');
  // The notes say what the commands from source pass, and no more.
  assert.match(notes, /which pass the coordinator's address, the signing key to the program built/);
  // The notes, editable after publishing, describe and run nothing: the
  // commands are in COMMANDS.txt, whose sha256 the announcement gives
  // (the remediation review, section 5).
  assert.ok(notes.startsWith("**Before you run anything, compare with the ceremony's announcement.**"), 'the notes do not open with the announcement');
  for (const command of ['```', 'curl ', 'Invoke-WebRequest', 'Get-FileHash', 'git clone', 'go build &&', 'gh attestation', 'gh release']) {
    assert.ok(!notes.includes(command), `the notes hold a command: ${command}`);
  }
  assert.match(notes, /check its sha256 against the one the announcement gives, never against these notes/);
  const sum = crypto.createHash('sha256').update(commands).digest('hex');
  assert.match(r.stdout, new RegExp(`COMMANDS\\.txt has sha256 ${sum}: announce it`), 'the run does not say COMMANDS.txt\'s sha256, to announce');
  for (const [i, f] of FILES.entries()) {
    assert.ok(notes.includes(`| \`${f}\` | \`${String(i).repeat(64)}\` |`), `no sha256 for ${f} in the notes`);
  }
});

test('each command says what it takes', () => {
  for (const args of [['notes'], ['publish'], ['notes', 'a', 'b'], ['what']]) {
    const r = run(args, GOOD);
    assert.notStrictEqual(r.status, 0, `${args} ran`);
    assert.match(r.stderr, /notes DIST|publish DIST|usage:/);
  }
});

test('notes write COMMANDS.txt\'s sha256 to the job summary, when there is one', () => {
  const dir = dist();
  const summary = path.join(tmp(), 'summary');
  assert.strictEqual(run(['notes', dir], { ...GOOD, GITHUB_STEP_SUMMARY: summary }).status, 0);
  const sum = crypto.createHash('sha256').update(fs.readFileSync(path.join(dir, 'COMMANDS.txt'))).digest('hex');
  assert.match(fs.readFileSync(summary, 'utf8'), new RegExp(`COMMANDS\\.txt has sha256 \`${sum}\``));
});

test('notes name the GitHub app, when the release has one', () => {
  const dir = dist();
  assert.strictEqual(run(['notes', dir], { ...GOOD, CEREMONY_GITHUB_APP: 'Ov23.ceremony' }).status, 0);
  assert.match(fs.readFileSync(path.join(dir, 'notes.md'), 'utf8'), /client ID `Ov23\.ceremony`/);
  // A program built from source checks the app too.
  const commands = fs.readFileSync(path.join(dir, 'COMMANDS.txt'), 'utf8');
  assert.strictEqual(commands.split("join -url 'https://ceremony.example.org:8443' -github-app 'Ov23.ceremony'").length - 1, 4, 'the from-source commands do not pass -github-app');
  const none = dist();
  assert.strictEqual(run(['notes', none], GOOD).status, 0);
  assert.doesNotMatch(fs.readFileSync(path.join(none, 'notes.md'), 'utf8'), /client ID/);
});

test('notes refuse a dist without each sha256, or plain values', () => {
  const dir = dist();
  fs.writeFileSync(path.join(dir, 'SHA256SUMS'), `${'0'.repeat(64)}  rayls-ceremony-darwin-arm64\n`);
  assert.notStrictEqual(run(['notes', dir], GOOD).status, 0);
  assert.notStrictEqual(run(['notes', dist()], { ...GOOD, TAG: 'ceremony-v1;id' }).status, 0);
});

// fakeGh puts a gh on PATH that answers the tag's commit from moves, one
// answer each time it is asked (the last one repeating), and logs every call.
// An empty answer is an API that did not answer. Options: annotated, the
// tag's ref names a tag object, which names the commit; nested, through a
// second tag object; selfTag, a tag object naming itself; verifyFails,
// release verify fails that many times first; existing, the ids of the
// releases for the tag already there; deleteFails, release delete fails.
function fakeGh(moves, { annotated, nested, selfTag, verifyFails = 0, existing = '', deleteFails } = {}) {
  const dir = tmp();
  const log = path.join(dir, 'log');
  const answers = path.join(dir, 'answers');
  const E = 'e'.repeat(40);
  const D = 'd'.repeat(40);
  fs.writeFileSync(answers, moves.join('\n') + '\n');
  fs.writeFileSync(path.join(dir, 'fails'), `${verifyFails}`);
  fs.writeFileSync(path.join(dir, 'gh'), `#!/usr/bin/env bash
echo "$*" >> '${log}'
if [[ "$1 $2" == "release verify" ]]; then
  n=$(cat '${dir}/fails'); [[ $n -gt 0 ]] && { echo $((n - 1)) > '${dir}/fails'; exit 1; }
elif [[ "$1 $2" == "release delete" ]]; then
  [[ -n '${deleteFails ? 'yes' : ''}' ]] && exit 1
elif [[ "$1 $2" == "api repos/owner/repo/releases" ]]; then
  printf '%s' '${existing}'
elif [[ "$1 $2" == "api repos/owner/repo/git/ref/tags/ceremony-v1.2" ]]; then
  sha=$(head -1 '${answers}')
  [[ $(wc -l < '${answers}') -gt 1 ]] && sed -i.bak 1d '${answers}'
  if [[ -n '${annotated || selfTag ? 'yes' : ''}' ]]; then echo "${E} tag"; echo "$sha" > '${answers}.tagged'; else echo "$sha commit"; fi
elif [[ "$1 $2" == "api repos/owner/repo/git/tags/${E}" ]]; then
  if [[ -n '${selfTag ? 'yes' : ''}' ]]; then echo "${E} tag"
  elif [[ -n '${nested ? 'yes' : ''}' ]]; then echo "${D} tag"
  else echo "$(cat '${answers}.tagged') commit"; fi
elif [[ "$1 $2" == "api repos/owner/repo/git/tags/${D}" ]]; then
  echo "$(cat '${answers}.tagged') commit"
fi
exit 0
`);
  fs.chmodSync(path.join(dir, 'gh'), 0o755);
  return { dir, calls: () => (fs.existsSync(log) ? fs.readFileSync(log, 'utf8').trim().split('\n') : []) };
}

test('publish publishes a draft, then the release, while the tag names the commit built', () => {
  const gh = fakeGh([SHA]);
  const r = run(['publish', dist()], GOOD, gh.dir);
  assert.strictEqual(r.status, 0, r.stderr);
  const calls = gh.calls().filter((c) => c.startsWith('release'));
  assert.match(calls[0], /^release create ceremony-v1\.2 --repo owner\/repo --draft --verify-tag/);
  assert.match(calls[0], /COMMANDS\.txt/);
  assert.match(calls[1], /^release edit ceremony-v1\.2 --repo owner\/repo --draft=false/);
  assert.match(calls[2], /^release verify ceremony-v1\.2/);
});

test('publish follows an annotated tag to the commit it names', () => {
  const ok = fakeGh([SHA], { annotated: true });
  assert.strictEqual(run(['publish', dist()], GOOD, ok.dir).status, 0);
  const nested = fakeGh([SHA], { annotated: true, nested: true }); // a tag of a tag
  assert.strictEqual(run(['publish', dist()], GOOD, nested.dir).status, 0);
  const self = fakeGh([SHA], { selfTag: true }); // never a commit
  const r = run(['publish', dist()], GOOD, self.dir);
  assert.notStrictEqual(r.status, 0);
  assert.match(r.stderr, /after following 5 tags/);
  const moved = fakeGh(['a'.repeat(40)], { annotated: true });
  assert.notStrictEqual(run(['publish', dist()], GOOD, moved.dir).status, 0);
});

test('publish says an API that did not answer is not a tag that moved, and where the release stands', () => {
  const before = fakeGh(['']);
  let r = run(['publish', dist()], GOOD, before.dir);
  assert.notStrictEqual(r.status, 0);
  assert.match(r.stderr, /did not say which commit .*nothing is published/);
  assert.deepStrictEqual(before.calls().filter((c) => c.startsWith('release')), []);
  const draft = fakeGh([SHA, '']);
  r = run(['publish', dist()], GOOD, draft.dir);
  assert.notStrictEqual(r.status, 0);
  assert.match(r.stderr, /did not say which commit .*a draft release .* is left/);
  assert.deepStrictEqual(draft.calls().filter((c) => c.startsWith('release')).map((c) => c.split(' ')[1]), ['create']);
  const published = fakeGh([SHA, SHA, '']);
  r = run(['publish', dist()], GOOD, published.dir);
  assert.notStrictEqual(r.status, 0);
  assert.match(r.stderr, /did not say which commit .*is published, but not checked/);
  assert.doesNotMatch(r.stderr, /moved/);
});

test('publish waits for the release to verify, and says so when it never does', () => {
  const late = fakeGh([SHA], { verifyFails: 2 });
  assert.strictEqual(run(['publish', dist()], { ...GOOD, VERIFY_WAIT: '0' }, late.dir).status, 0);
  const never = fakeGh([SHA], { verifyFails: 100 });
  const r = run(['publish', dist()], { ...GOOD, VERIFY_WAIT: '0' }, never.dir);
  assert.notStrictEqual(r.status, 0);
  assert.match(r.stderr, /is published, but gh release verify/);
});

test('publish publishes nothing while a release of the tag, or a draft, exists', () => {
  const gh = fakeGh([SHA], { existing: '12345' });
  const r = run(['publish', dist()], GOOD, gh.dir);
  assert.notStrictEqual(r.status, 0);
  assert.match(r.stderr, /exists already/);
  assert.deepStrictEqual(gh.calls().filter((c) => c.startsWith('release')), []);
});

test('publish says so when the draft a moved tag left cannot be deleted', () => {
  const gh = fakeGh([SHA, 'a'.repeat(40)], { deleteFails: true });
  const r = run(['publish', dist()], GOOD, gh.dir);
  assert.notStrictEqual(r.status, 0);
  assert.match(r.stderr, /could not be deleted/);
});

test('publish publishes nothing when the tag names another commit', () => {
  const gh = fakeGh(['a'.repeat(40)]);
  const r = run(['publish', dist()], GOOD, gh.dir);
  assert.notStrictEqual(r.status, 0);
  assert.deepStrictEqual(gh.calls().filter((c) => c.startsWith('release')), []);
});

test('publish deletes the draft when the tag moves before it is published', () => {
  const gh = fakeGh([SHA, 'a'.repeat(40)]);
  const r = run(['publish', dist()], GOOD, gh.dir);
  assert.notStrictEqual(r.status, 0);
  const calls = gh.calls().filter((c) => c.startsWith('release'));
  assert.match(calls[0], /^release create/);
  assert.match(calls[1], /^release delete ceremony-v1\.2 --repo owner\/repo --yes/);
  assert.strictEqual(calls.length, 2, `published anyway: ${calls}`);
});

test('publish fails, loudly, when the tag moves as the release is published', () => {
  const gh = fakeGh([SHA, SHA, 'a'.repeat(40)]);
  const r = run(['publish', dist()], GOOD, gh.dir);
  assert.notStrictEqual(r.status, 0);
  assert.match(r.stderr, /moved .* as the release was published/);
  assert.ok(!gh.calls().some((c) => c.startsWith('release verify')), 'verified a release at another commit');
});

test('notes name the signing key, when the release has one', () => {
  const key = 'ab'.repeat(32);
  const dir = dist();
  assert.strictEqual(run(['notes', dir], { ...GOOD, CEREMONY_SIGN_KEY: key }).status, 0);
  assert.match(fs.readFileSync(path.join(dir, 'notes.md'), 'utf8'), new RegExp(`signed with the key \`${key}\``));
  // A program built from source checks the key too.
  const commands = fs.readFileSync(path.join(dir, 'COMMANDS.txt'), 'utf8');
  assert.strictEqual(commands.split(`join -url 'https://ceremony.example.org:8443' -sign-key '${key}'`).length - 1, 4, 'the from-source commands do not pass -sign-key');
});

test('a ceremony\'s release is built for its signing key; a rehearsal\'s, tagged so, may be built for none, and says so', () => {
  const none = { ...GOOD, CEREMONY_SIGN_KEY: '' };
  const r = run(['check'], none);
  assert.notStrictEqual(r.status, 0, 'a ceremony\'s release with no signing key was taken');
  assert.match(r.stderr, /a ceremony's release is built for its signing key/);
  assert.strictEqual(run(['check'], { ...none, TAG: 'ceremony-v1.2-rehearsal' }).status, 0);
  for (const tag of ['ceremony-v1.2-rehearsalx', 'ceremony-v1.2-other', 'ceremony-v-rehearsal']) {
    assert.notStrictEqual(run(['check'], { ...none, TAG: tag }).status, 0, `the tag ${tag} was taken`);
  }
  const dir = dist();
  assert.strictEqual(run(['notes', dir], { ...none, TAG: 'ceremony-v1.2-rehearsal' }).status, 0);
  assert.ok(fs.readFileSync(path.join(dir, 'notes.md'), 'utf8').startsWith("**A REHEARSAL'S RELEASE, fit for a rehearsal only.**"));
  const ceremony = dist();
  assert.strictEqual(run(['notes', ceremony], GOOD).status, 0);
  assert.doesNotMatch(fs.readFileSync(path.join(ceremony, 'notes.md'), 'utf8'), /REHEARSAL/);
});

// fakeTools puts a git and a go on PATH that log what they are asked to the
// file LOG: git clones into a new directory, checks out, and says HEAD is
// HEAD_SHA, each failing when FAIL_CLONE or FAIL_CHECKOUT is set; go build
// writes, at -o, a program that logs LAUNCHED and its arguments, unless
// FAIL_BUILD is set.
function fakeTools() {
  const dir = tmp();
  fs.writeFileSync(path.join(dir, 'git'), `#!/bin/bash
echo "git $*" >> "$LOG"
if [ "$1" = clone ]; then [ -n "$FAIL_CLONE" ] && exit 1; for a; do dest=$a; done; mkdir -p "$dest"; exit 0; fi
if [ "$1" = -C ] && [ "$3" = checkout ]; then [ -n "$FAIL_CHECKOUT" ] && exit 1; exit 0; fi
if [ "$1" = -C ] && [ "$3" = rev-parse ]; then echo "$HEAD_SHA"; exit 0; fi
exit 2
`, { mode: 0o755 });
  fs.writeFileSync(path.join(dir, 'go'), `#!/bin/bash
echo "go $*" >> "$LOG"
[ -n "$FAIL_BUILD" ] && exit 1
[ "$3" = build ] && [ "$4" = -o ] || exit 2
printf '#!/bin/sh\necho "LAUNCHED $*" >> "$LOG"\n' > "$5" && chmod +x "$5"
`, { mode: 0o755 });
  return dir;
}

test('the command from source runs only the program it built, at the commit announced, in a new directory', () => {
  const dir = dist();
  assert.strictEqual(run(['notes', dir], GOOD).status, 0);
  const [phase1, phase2] = fs.readFileSync(path.join(dir, 'COMMANDS.txt'), 'utf8').split('\n').filter((l) => l.startsWith('d="$(mktemp -d)"'));
  const tools = fakeTools();
  // Run from an existing checkout at the commit announced, with a change
  // in it, and a program built there before, which is never run.
  const checkout = tmp();
  fs.mkdirSync(path.join(checkout, '.git'));
  fs.writeFileSync(path.join(checkout, 'changed.go'), 'package main\n');
  fs.writeFileSync(path.join(checkout, 'rayls-ceremony'), '#!/bin/sh\necho "OLD $*" >> "$LOG"\n', { mode: 0o755 });
  const attempt = (line, env) => {
    const log = path.join(tmp(), 'log');
    fs.writeFileSync(log, '');
    const r = spawnSync('bash', ['-c', line], {
      cwd: checkout, encoding: 'utf8',
      env: { PATH: `${tools}:${process.env.PATH}`, HOME: process.env.HOME, LOG: log, HEAD_SHA: SHA, ...env },
    });
    return { status: r.status, log: fs.readFileSync(log, 'utf8') };
  };
  const ok = attempt(phase1, {});
  assert.strictEqual(ok.status, 0, ok.log);
  assert.match(ok.log, new RegExp(`^LAUNCHED join -url https://ceremony\\.example\\.org:8443 -sign-key ${KEY}$`, 'm'));
  const clone = /^git clone --quiet --no-checkout https:\/\/github\.com\/owner\/repo\.git (\S+)$/m.exec(ok.log);
  assert.ok(clone && !fs.realpathSync(path.dirname(clone[1])).startsWith(fs.realpathSync(checkout)), `cloned into ${clone && clone[1]}, not a new directory`);
  assert.match(attempt(`${phase2} ${'e'.repeat(64)}`, {}).log, new RegExp(`LAUNCHED join .* -srs-sha256 ${'e'.repeat(64)}$`, 'm'));
  for (const [what, env] of [['a clone that fails', { FAIL_CLONE: '1' }], ['a checkout that fails', { FAIL_CHECKOUT: '1' }],
    ['another commit checked out', { HEAD_SHA: 'e'.repeat(40) }], ['a build that fails', { FAIL_BUILD: '1' }]]) {
    const r = attempt(phase1, env);
    assert.notStrictEqual(r.status, 0, `${what}: the line succeeded`);
    assert.doesNotMatch(r.log, /LAUNCHED|OLD/, `${what}: a program ran\n${r.log}`);
  }
});

test('make ceremony-dist takes CEREMONY_URL, CEREMONY_GITHUB_APP and CEREMONY_SIGN_KEY as data, from the command line or the environment', () => {
  const marker = path.join(tmp(), 'ran');
  const cases = [];
  for (const url of [`https://x$(shell touch ${marker})`, `https://x\`touch ${marker}\``, 'https://a.example "-X main.x=y']) {
    cases.push(['CEREMONY_URL', url, /CEREMONY_URL is a plain https:\/\/host\[:port\]/]);
  }
  for (const app of [`Ov23$(shell touch ${marker})`, `Ov23\`touch ${marker}\``, 'Ov23 -X main.x=y']) {
    cases.push(['CEREMONY_GITHUB_APP', app, /CEREMONY_GITHUB_APP is a GitHub OAuth app's client ID/]);
  }
  for (const key of [`${'ab'.repeat(31)}$(shell touch ${marker})`, `${'ab'.repeat(31)}\`touch ${marker}\``, `${'ab'.repeat(32)} -X main.x=y`]) {
    cases.push(['CEREMONY_SIGN_KEY', key, /CEREMONY_SIGN_KEY is the public half of the coordinator's signing key/]);
  }
  for (const [name, value, refusal] of cases) {
    for (const how of ['line', 'env']) {
      const args = ['-C', ROOT, 'ceremony-dist'];
      if (how === 'line') args.push(`${name}=${value}`);
      const r = spawnSync('make', args, { env: { ...makeEnv, ...(how === 'env' ? { [name]: value } : {}) }, encoding: 'utf8' });
      assert.notStrictEqual(r.status, 0, `${how} ${name}=${value} was built`);
      assert.match(r.stderr, refusal);
    }
  }
  assert.ok(!fs.existsSync(marker), 'a value ran as code');
});

test('the ceremony checks out with LF line endings everywhere', () => {
  for (const f of ['enygma_ceremony/coordinator/page.html', 'enygma_ceremony/cmd/rayls-ceremony/main.go', 'enygma_ceremony/go.mod']) {
    assert.strictEqual(git(ROOT, 'check-attr', 'eol', '--', f), `${f}: eol: lf`);
  }
});

test('the release workflow builds with read access alone, checking first, and publishes through the script', () => {
  const yml = fs.readFileSync(path.join(ROOT, '.github/workflows/ceremony-release.yml'), 'utf8');
  const build = /\n  build:\n([\s\S]*?)\n  publish:\n/.exec(yml);
  assert.ok(build, 'no build job before a publish job');
  assert.match(build[1], /permissions:\n      contents: read\n    env:/);
  assert.doesNotMatch(build[1], /: write/);
  const steps = build[1];
  const checks = steps.indexOf('scripts/ceremony_release.sh check');
  const builds = steps.indexOf('make ceremony-dist');
  assert.ok(checks >= 0 && builds >= 0, 'the build job neither checks nor builds');
  assert.ok(checks < builds, 'built before checking');
  assert.match(yml.slice(build.index + build[0].length), /needs: build[\s\S]*run: scripts\/ceremony_release\.sh publish dist/);
  // publish checks the tag, the address and the key again: each job is given them.
  for (const job of [build[1], yml.slice(build.index + build[0].length)]) {
    for (const v of ['CEREMONY_URL: ${{ vars.CEREMONY_URL }}', 'CEREMONY_SIGN_KEY: ${{ vars.CEREMONY_SIGN_KEY }}', 'TAG: ${{ github.ref_name }}']) {
      assert.ok(job.includes(v), `a job is not given ${v}`);
    }
  }
});

// sumsPath makes a directory for PATH holding only what sums needs besides
// the hashing tools (awk, wc, cat), and each of tools, a name and a script.
function sumsPath(tools) {
  const dir = tmp();
  for (const name of ['awk', 'wc', 'cat']) {
    const at = spawnSync('bash', ['-c', `command -v ${name}`], { encoding: 'utf8' }).stdout.trim();
    assert.ok(at.startsWith('/'), `no ${name} on PATH`);
    fs.symlinkSync(at, path.join(dir, name));
  }
  for (const [name, script] of Object.entries(tools)) {
    fs.writeFileSync(path.join(dir, name), script, { mode: 0o755 });
  }
  return dir;
}

// A sha256sum, or with -a 256 a shasum, as the real ones print; MISSING
// is a tool that fails as an absent one does, SILENT one that prints nothing
// and succeeds.
const HASHER = `#!${process.execPath}
const args = process.argv.slice(2);
if (require('path').basename(process.argv[1]) === 'shasum' && args.splice(0, 2).join(' ') !== '-a 256') process.exit(2);
for (const f of args) {
  const h = require('crypto').createHash('sha256').update(require('fs').readFileSync(f)).digest('hex');
  console.log(h + '  ' + f);
}
`;
const MISSING = '#!/bin/sh\necho "$0: command not found" >&2\nexit 127\n';
const SILENT = '#!/bin/sh\nexit 0\n';

// programs writes a dist directory with each program and no SHA256SUMS.
function programs() {
  const dir = tmp();
  for (const f of FILES) fs.writeFileSync(path.join(dir, f), f);
  return dir;
}

test('sums hashes with sha256sum, or shasum where there is none, and fails rather than leave SHA256SUMS short', () => {
  const bash = spawnSync('bash', ['-c', 'command -v bash'], { encoding: 'utf8' }).stdout.trim();
  const sums = (tools) => {
    const dir = programs();
    const r = spawnSync(bash, [SCRIPT, 'sums', dir], { env: { PATH: sumsPath(tools) }, encoding: 'utf8' });
    const file = path.join(dir, 'SHA256SUMS');
    return { ...r, sums: fs.existsSync(file) ? fs.readFileSync(file, 'utf8') : null };
  };
  const want = FILES.map((f) => `${crypto.createHash('sha256').update(f).digest('hex')}  ${f}`).sort().join('\n') + '\n';
  for (const tools of [{ sha256sum: HASHER }, { shasum: HASHER }, { sha256sum: HASHER, shasum: MISSING }]) {
    const r = sums(tools);
    assert.strictEqual(r.status, 0, `${Object.keys(tools)}: ${r.stderr}`);
    assert.strictEqual(r.sums.split('\n').sort().join('\n').trim() + '\n', want, `${Object.keys(tools)}: SHA256SUMS`);
    assert.strictEqual(r.stdout, r.sums, 'sums does not print SHA256SUMS');
  }
  // No sha256sum, and a shasum that fails, as on a minimal Linux: the
  // build fails, rather than succeed with an empty SHA256SUMS.
  let r = sums({ shasum: MISSING });
  assert.notStrictEqual(r.status, 0, `a shasum that fails made SHA256SUMS: ${JSON.stringify(r.sums)}`);
  assert.match(r.stderr, /hashing the programs in .* with shasum -a 256 failed/);
  r = sums({});
  assert.notStrictEqual(r.status, 0, 'no hashing tool at all made SHA256SUMS');
  // A tool that succeeds and hashes nothing, or not every program.
  r = sums({ sha256sum: SILENT });
  assert.notStrictEqual(r.status, 0, 'an empty SHA256SUMS was taken');
  assert.match(r.stderr, /SHA256SUMS holds 0 lines, not one for each of the 6 programs/);
  r = sums({ sha256sum: HASHER.replace('for (const f of args)', 'for (const f of args.slice(1))') });
  assert.notStrictEqual(r.status, 0, 'a SHA256SUMS short of one program was taken');
});

test('check-sums takes one sha256 for each program, and nothing else', () => {
  assert.strictEqual(run(['check-sums', dist()], {}).status, 0);
  const bad = {
    empty: '',
    short: (lines) => lines.slice(1),
    extra: (lines) => [...lines, `${'a'.repeat(64)}  ceremony-plan9-amd64`],
    twice: (lines) => [lines[0], ...lines.slice(0, 5)],
    'not a sha256': (lines) => [`${'a'.repeat(63)}  ${FILES[0]}`, ...lines.slice(1)],
  };
  for (const [what, edit] of Object.entries(bad)) {
    const dir = dist();
    const file = path.join(dir, 'SHA256SUMS');
    const lines = fs.readFileSync(file, 'utf8').trim().split('\n');
    fs.writeFileSync(file, typeof edit === 'string' ? edit : edit(lines).join('\n') + '\n');
    const r = run(['check-sums', dir], {});
    assert.notStrictEqual(r.status, 0, `${what}: taken`);
  }
});

test('make ceremony-dist writes SHA256SUMS with sums', () => {
  const makefile = fs.readFileSync(path.join(ROOT, 'Makefile'), 'utf8');
  const recipe = /\nceremony-dist: ##[^\n]*\n((?:\t[^\n]*\n)+)/.exec(makefile);
  assert.ok(recipe, 'no ceremony-dist recipe in the Makefile');
  const lines = recipe[1].trimEnd().split('\n');
  assert.strictEqual(lines[lines.length - 1], '\t@scripts/ceremony_release.sh sums enygma_ceremony/dist', 'the recipe does not end writing SHA256SUMS with sums');
  assert.doesNotMatch(recipe[1], /SHA256SUMS|shasum|sha256sum/, 'the recipe hashes the programs itself');
});

test('ceremony_reproducible.sh fails on SHA256SUMS without one sha256 for each program, rather than compare them', () => {
  const sums = FILES.map((f) => `${'a'.repeat(64)}  ${f}\n`).join('');
  const repro = (built) => {
    const repo = scratchRepo('ceremony-repro');
    fs.writeFileSync(path.join(repo, 'built'), built);
    fs.writeFileSync(path.join(repo, 'Makefile'),
      'ceremony-dist:\n\tmkdir -p enygma_ceremony/dist && cp built enygma_ceremony/dist/SHA256SUMS\n');
    git(repo, 'add', 'built', 'Makefile');
    git(repo, 'commit', '-qm', 'built');
    const r = spawnSync('bash', [path.join(__dirname, 'ceremony_reproducible.sh')], { cwd: repo, env: makeEnv, encoding: 'utf8' });
    fs.rmSync(repo, { recursive: true, force: true });
    return r;
  };
  const ok = repro(sums);
  assert.strictEqual(ok.status, 0, ok.stderr);
  assert.match(ok.stdout, /built the same programs/);
  for (const [what, built] of [['empty', ''], ['short of one program', sums.split('\n').slice(1).join('\n')]]) {
    const r = repro(built);
    assert.notStrictEqual(r.status, 0, `two SHA256SUMS ${what} passed`);
    assert.match(r.stderr, /SHA256SUMS holds \d+ lines, not one for each of the 6 programs/);
    assert.doesNotMatch(r.stdout, /built the same programs/);
  }
});
