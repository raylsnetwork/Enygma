// make vulncheck (scripts/vulncheck.sh), on a scratch repo with the repo's
// Makefile and Go modules of its own: each module is checked at the oldest
// toolchain its go.mod allows, fails on an advisory its code reaches unless
// VULNCHECK_ACCEPT names it, and fails on a govulncheck run whose advisories
// it cannot count. A stand-in go installs a stand-in govulncheck, which
// prints, in each module, the output its OUT file holds (cut from
// govulncheck v1.10.0's real output) and exits with its EXIT file's code.
// CI's vulncheck workflow runs the real one (.github/workflows/vulncheck.yml).
//
//   node --test scripts/vulncheck.test.js   (make page-check)

const test = require('node:test');
const assert = require('node:assert');
const fs = require('fs');
const path = require('path');
const { spawnSync } = require('child_process');
const { git, makeEnv, scratchRepo } = require('./test_git');

const ROOT = path.join(__dirname, '..');
const at = (dir, f) => path.join(dir, f);

// The stand-in go: `go env GOROOT` prints a GOROOT under the scratch repo;
// `go install <pkg>` puts the stand-in govulncheck in GOBIN and logs the
// toolchain it was built with. Anything else exits 3.
const FAKE_GO = `#!/usr/bin/env bash
here=$(cd "$(dirname "$0")/.." && pwd)
case "$1" in
  env) [ "$2" = GOROOT ] || exit 3; echo "$here/goroot" ;;
  install)
    mkdir -p "$GOBIN" && cp "$here/fake_govulncheck.sh" "$GOBIN/govulncheck"
    echo "$GOTOOLCHAIN $2" >> "$here/installs.log" ;;
  *) echo "fake go: $*" >&2; exit 3 ;;
esac
`;

// The stand-in govulncheck, run as -C <module> ./...: it names the
// toolchain it ran under, then prints <module>/OUT and exits <module>/EXIT.
const FAKE_GOVULNCHECK = `#!/usr/bin/env bash
[ "$1" = -C ] && [ "$3" = ./... ] && [ $# -eq 3 ] || { echo "fake govulncheck: args $*"; exit 9; }
echo "fake govulncheck: GOTOOLCHAIN=$GOTOOLCHAIN in $2"
[ ! -f "$2/OUT" ] || cat "$2/OUT"
exit "$(cat "$2/EXIT" 2>/dev/null || echo 0)"
`;

const CLEAN = 'No vulnerabilities found.\n';

// A standard library advisory, as govulncheck v1.10.0 prints it for a module
// at go1.26.6 (two of its nine advisories, and one trace each).
const STDLIB = `=== Symbol Results ===

Vulnerability #1: GO-2026-6859
    HTTP/1 server crash due to MaxBytesReader header race in net/http
  More info: https://pkg.go.dev/vuln/GO-2026-6859
  Standard library
    Found in: net/http@go1.26.6
    Fixed in: net/http@go1.26.11
    Example traces found:
      #1: cmd/server/main.go:36:30: server.main calls http.Server.ListenAndServe

Vulnerability #2: GO-2026-6809
    Excessive CPU consumption in x509 name constraint checking in crypto/x509
  More info: https://pkg.go.dev/vuln/GO-2026-6809
  Standard library
    Found in: crypto/x509@go1.26.6
    Fixed in: crypto/x509@go1.26.10
    Example traces found:
      #1: cmd/server/main.go:36:30: server.main calls http.Server.ListenAndServe

Your code is affected by 2 vulnerabilities from the Go standard library.
This scan also found 6 vulnerabilities in packages you import and 0
vulnerabilities in modules you require, but your code doesn't appear to call
these vulnerabilities.
Use '-show verbose' for more details.
`;

// The gorilla/websocket advisory, as govulncheck v1.10.0 prints it for a
// relayer (one trace of eight).
const WEBSOCKET = `=== Symbol Results ===

Vulnerability #1: GO-2026-6278
    Gorilla WebSocket Uses Cryptographically Weak PRNG for WebSocket Mask Key in
    github.com/gorilla/websocket
  More info: https://pkg.go.dev/vuln/GO-2026-6278
  Module: github.com/gorilla/websocket
    Found in: github.com/gorilla/websocket@v1.5.3
    Fixed in: github.com/gorilla/websocket@v1.5.4-0.20240701034025-d67f41855da4
    Example traces found:
      #1: server/handler.go:181:31: server.NewHandler calls ethclient.Dial, which eventually calls websocket.Dialer.DialContext

Your code is affected by 1 vulnerability from 1 module.
This scan found no other vulnerabilities in packages you import or modules you
require.
Use '-show verbose' for more details.
`;

const mod = (name, goLine, toolchain, out, exit) => ({
  [`${name}/go.mod`]: `module ex/${name}\n\ngo ${goLine}\n${toolchain ? `\ntoolchain ${toolchain}\n` : ''}`,
  [`${name}/OUT`]: out,
  [`${name}/EXIT`]: `${exit}\n`,
});

// make runs make with args in a fresh scratch repo holding the Makefile, the
// script, the stand-ins and the modules in files, with the stand-in go first
// on PATH and the repo as the cache; it returns the exit code, the output and
// the stand-in go's install log, then removes the repo.
function make(files, ...args) {
  const dir = scratchRepo('vulncheck-test');
  try {
    Object.entries(files).forEach(([f, c]) => {
      fs.mkdirSync(path.dirname(at(dir, f)), { recursive: true });
      fs.writeFileSync(at(dir, f), c);
    });
    fs.cpSync(at(ROOT, 'Makefile'), at(dir, 'Makefile'));
    // Copied, not rewritten, so it keeps its mode.
    fs.cpSync(at(__dirname, 'vulncheck.sh'), at(dir, 'scripts/vulncheck.sh'));
    git(dir, 'add', '-A');
    git(dir, 'commit', '-qm', 'init');
    fs.mkdirSync(at(dir, 'fakebin'));
    fs.mkdirSync(at(dir, 'goroot/bin'), { recursive: true });
    fs.writeFileSync(at(dir, 'fakebin/go'), FAKE_GO, { mode: 0o755 });
    fs.writeFileSync(at(dir, 'fake_govulncheck.sh'), FAKE_GOVULNCHECK, { mode: 0o755 });
    const r = spawnSync('make', ['--no-print-directory', 'vulncheck', ...args], {
      cwd: dir,
      encoding: 'utf8',
      env: { ...makeEnv, PATH: `${at(dir, 'fakebin')}:${makeEnv.PATH}`, XDG_CACHE_HOME: at(dir, 'cache') },
    });
    const log = at(dir, 'installs.log');
    return { code: r.status, out: r.stdout + r.stderr, installs: fs.existsSync(log) ? fs.readFileSync(log, 'utf8') : '' };
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
}

const passes = (r) => assert.strictEqual(r.code, 0, r.out);
const fails = (r, re) => {
  assert.notStrictEqual(r.code, 0, r.out);
  assert.match(r.out, re);
};

test('passes on modules whose code reaches no advisory', () => {
  const r = make({ ...mod('a', '1.26.11', '', CLEAN, 0), ...mod('b', '1.26.0', 'go1.26.11', CLEAN, 0) }, 'VULNCHECK_ACCEPT=');
  passes(r);
  assert.match(r.out, /vulncheck: a \(go1\.26\.11\): no advisory its code reaches/);
  assert.match(r.out, /vulncheck: b \(go1\.26\.11\): no advisory its code reaches/);
});

test("fails on a standard library advisory a module's code reaches, naming each, and checks the other modules", () => {
  const r = make({ ...mod('old', '1.26.0', 'go1.26.6', STDLIB, 3), ...mod('ok', '1.26.11', '', CLEAN, 0) }, 'VULNCHECK_ACCEPT=');
  fails(r, /vulncheck: old \(go1\.26\.6\): its code reaches GO-2026-6859 GO-2026-6809: raise the go\.mod's toolchain line/);
  assert.match(r.out, /vulncheck: ok \(go1\.26\.11\): no advisory its code reaches/);
});

test('runs govulncheck at the toolchain line, or else at go<go line>, built with that toolchain', () => {
  const r = make({ ...mod('pinned', '1.26.0', 'go1.26.6', CLEAN, 0), ...mod('plain', '1.26.11', '', CLEAN, 0) }, 'VULNCHECK_ACCEPT=');
  passes(r);
  assert.match(r.out, /GOTOOLCHAIN=go1\.26\.6 in pinned\n/);
  assert.match(r.out, /GOTOOLCHAIN=go1\.26\.11 in plain\n/);
  assert.strictEqual(r.installs, 'go1.26.6 golang.org/x/vuln/cmd/govulncheck@v1.10.0\ngo1.26.11 golang.org/x/vuln/cmd/govulncheck@v1.10.0\n');
});

test('builds govulncheck once per toolchain', () => {
  const r = make({ ...mod('a', '1.26.11', '', CLEAN, 0), ...mod('b', '1.26.0', 'go1.26.11', CLEAN, 0) }, 'VULNCHECK_ACCEPT=');
  passes(r);
  assert.strictEqual(r.installs, 'go1.26.11 golang.org/x/vuln/cmd/govulncheck@v1.10.0\n');
});

test('fails on a go.mod whose toolchain it cannot read', () => {
  fails(make({ ...mod('short', '1.26', '', CLEAN, 0) }, 'VULNCHECK_ACCEPT='), /vulncheck: short\/go\.mod names no toolchain to check \(read "go1\.26"\)/);
});

test('passes on an advisory VULNCHECK_ACCEPT names, saying so', () => {
  const r = make({ ...mod('relayer', '1.26.11', '', WEBSOCKET, 3) }, 'VULNCHECK_ACCEPT=GO-2026-6278');
  passes(r);
  assert.match(r.out, /vulncheck: relayer \(go1\.26\.11\): GO-2026-6278 reached, accepted \(VULNCHECK_ACCEPT\)/);
});

test('fails on an advisory VULNCHECK_ACCEPT does not name', () => {
  fails(make({ ...mod('relayer', '1.26.11', '', WEBSOCKET, 3) }, 'VULNCHECK_ACCEPT=GO-2026-6859'), /vulncheck: relayer \(go1\.26\.11\): its code reaches GO-2026-6278/);
});

test('fails on reported advisories it cannot read, rather than reading them as none', () => {
  const reshaped = WEBSOCKET.replace('Vulnerability #1: GO-2026-6278', 'Vulnerability #1 GO-2026-6278');
  fails(make({ ...mod('relayer', '1.26.11', '', reshaped, 3) }, 'VULNCHECK_ACCEPT=GO-2026-6278'), /vulncheck: relayer \(go1\.26\.11\): govulncheck reported advisories, but this script read 0 of 1/);
});

test('fails when it reads fewer advisories than govulncheck counts', () => {
  const more = STDLIB.replace('affected by 2 vulnerabilities', 'affected by 3 vulnerabilities');
  fails(make({ ...mod('old', '1.26.0', 'go1.26.6', more, 3) }, 'VULNCHECK_ACCEPT=GO-2026-6859 GO-2026-6809'), /this script read 2 of 3/);
});

test('fails when govulncheck does not say how many advisories it found', () => {
  const uncounted = STDLIB.replace(/^Your code is affected[^\n]*\n/m, '');
  fails(make({ ...mod('old', '1.26.0', 'go1.26.6', uncounted, 3) }, 'VULNCHECK_ACCEPT=GO-2026-6859 GO-2026-6809'), /this script read 2 of an unknown number/);
});

test('fails on a govulncheck run that did not finish', () => {
  fails(make({ ...mod('broken', '1.26.11', '', 'govulncheck: loading packages: there are errors\n', 1) }, 'VULNCHECK_ACCEPT='), /vulncheck: broken \(go1\.26\.11\): govulncheck did not finish \(exit 1\)/);
});

test('over every module, fails on an accepted advisory no module reaches any more', () => {
  const files = { ...mod('relayer', '1.26.11', '', WEBSOCKET, 3), ...mod('a', '1.26.11', '', CLEAN, 0) };
  passes(make(files, 'VULNCHECK_ACCEPT=GO-2026-6278'));
  fails(make(files, 'VULNCHECK_ACCEPT=GO-2026-6278 GO-2026-6859'), /VULNCHECK_ACCEPT entry GO-2026-6859: no module's code reaches it any more: delete it from the Makefile/);
});

test('with MODULE, checks that module only, and leaves accepted advisories it does not reach alone', () => {
  const files = { ...mod('relayer', '1.26.11', '', WEBSOCKET, 3), ...mod('a', '1.26.11', '', CLEAN, 0) };
  const r = make(files, 'VULNCHECK_ACCEPT=GO-2026-6278', 'MODULE=a');
  passes(r);
  assert.doesNotMatch(r.out, /in relayer/);
});

test('the script, given no module, fails printing its usage', () => {
  const r = spawnSync('bash', [at(__dirname, 'vulncheck.sh'), 'golang.org/x/vuln/cmd/govulncheck@v1.10.0', ''], { encoding: 'utf8', env: makeEnv });
  assert.strictEqual(r.status, 2, r.stdout + r.stderr);
  assert.match(r.stderr, /usage: scripts\/vulncheck\.sh/);
});

// The workflow runs make vulncheck weekly and on each change to a go.mod or
// go.sum: a module's toolchain line moves only by hand, and advisories are
// published with no change to the repo.
test("CI's vulncheck workflow runs make vulncheck weekly and on a go.mod or go.sum change", () => {
  const yml = fs.readFileSync(at(ROOT, '.github/workflows/vulncheck.yml'), 'utf8');
  assert.match(yml, /^ {2}schedule:\n {4}- cron: "[^"]+"\n/m);
  for (const on of ['push', 'pull_request']) {
    const trigger = new RegExp(`^  ${on}:\\n(?: {4}[^\\n]*\\n)*? {4}paths:\\n((?: {6}- [^\\n]*\\n)+)`, 'm').exec(yml);
    assert.ok(trigger, `vulncheck.yml has no ${on} paths list`);
    for (const p of ['**/go.mod', '**/go.sum', 'Makefile', 'scripts/vulncheck.sh', '.github/workflows/vulncheck.yml']) {
      assert.ok(trigger[1].includes(`- "${p}"\n`), `vulncheck.yml's ${on} paths miss ${p}`);
    }
  }
  assert.match(yml, /^ {6}- run: make vulncheck\n/m);
});
