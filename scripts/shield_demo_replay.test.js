// The shield demo page, played and replayed in jsdom on real runs' events.
//
// The fixtures are the events of TestShieldDemoScenario's default run and of
// TestShieldDemoWalkthrough's walkthrough (enygma_retail_payments/test/13_…
// and 14_…, which write them on every passing live run). Each test opens
// index.html as /?fast with pausing off, feeds each event to the page as
// /events delivers it, plays the run out on a virtual clock, then replays
// every finished step's hop details, opening the hop detail panel's folds on
// each. The walkthrough is one this page started: its Walkthrough button
// sends the fixture's run options, and the test presses Next at every gate,
// feeding the events that followed each release only once it has; /release
// and the on-chain proof check's eth_call are answered from the fixture's
// run. A test fails on any exception the page throws; on a step not shown as
// succeeded at the end; on a step's replay stepping through a different
// number of hop details than the run sent; on a field element in an HTTP
// body that the panel does not show digit for digit; on a body with a proof
// not shown in full behind "show in full"; and, for the walkthrough, on Next
// pressed a different number of times than the run had gates, or a
// walkthrough card (payment 1's columns, the replay's refusal, the on-chain
// proof check, a formula card) that never showed while it played, a formula
// card's value not shown digit for digit, and on the check not
// showing verifyProof → true, then false once tampered. In both, a formula
// card must show its privacy argument, and its values fold only with a
// walkthrough's values; the hop detail fold must open by itself for a
// formula card in the walkthrough, and never in the full run. Each proof hop's
// prover card must name its circuit and constraint count, and show its
// witness, proof and signals digit for digit only in the walkthrough. The cards show only
// as their hops play; replaying a step shows the same hop details (the
// witness, the refusal) in the hop detail panel. With tags on, the Tag
// channel concept moment must hold before its step's hops, its four beats
// lighting in turn, and a run play six moments; with tags off, five. Two
// first tests check the fixtures still hold the cases this is there for.
// A page that joins a run partway (pausing on) is fed what /events replays of
// the run so far, its live event, then the rest. Straight after the replay it
// must show every step's row, those finished succeeded, the run running, and
// no gate or moment; it must then play only the moments of steps starting
// after it joined, numbered "Idea i of n" as a page that saw the run start
// would. Joining a walkthrough at a gate, it must just watch: no step or
// action gate, no /release. A page opened after a run must show it finished
// at once, and the page that started a walkthrough must still drive it after
// /events reconnects. A vault past its first tree, which no fixture holds,
// is fed to the hop detail panel directly: it must show the vault's full
// trees, the tree a batch started and the leaf strip up to its last leaf.
//
//   node --test scripts/shield_demo_replay.test.js   (make page-check)

const test = require('node:test');
const assert = require('node:assert');
const fs = require('fs');
const path = require('path');
const { JSDOM, VirtualConsole } = require('jsdom');

const DEMO = path.join(__dirname, '..', 'enygma_retail_payments', 'shield_demo');
const PAGE = fs.readFileSync(path.join(DEMO, 'index.html'), 'utf8');
// fixture reads testdata/name: { defaults, events } (the walkthrough's adds run and ethCall).
const fixture = name => JSON.parse(fs.readFileSync(path.join(DEMO, 'testdata', name), 'utf8'));
const DEFAULT_RUN = fixture('default_run.events.json');
const WALKTHROUGH = fixture('walkthrough.events.json');

// tick lets the page's pending promises and jsdom's queued tasks run.
const tick = () => new Promise(r => setImmediate(r));

// clock replaces a window's timers and performance.now with a virtual
// clock that only moves when run says so. A timer callback's exception is
// recorded in errors, not thrown.
function clock(win, errors) {
  let now = 0, seq = 0;
  const timers = new Map();
  win.setTimeout = (fn, ms = 0, ...args) => {
    timers.set(++seq, { at: now + Math.max(0, Number(ms) || 0), seq, fn, args });
    return seq;
  };
  win.clearTimeout = id => { timers.delete(id); };
  Object.defineProperty(win.performance, 'now', { value: () => now });
  return {
    // run fires every timer due within ms of now, in order, the time
    // jumping to each; it fails past limit timers (a timer loop).
    run(ms, limit = 1e6) {
      const end = now + ms;
      for (let n = 0; ; n++) {
        let next = null;
        for (const t of timers.values()) if (t.at <= end && (!next || t.at < next.at || (t.at === next.at && t.seq < next.seq))) next = t;
        if (!next) break;
        if (n > limit) throw new Error(`more than ${limit} timers: a timer loop?`);
        timers.delete(next.seq);
        now = next.at;
        try { next.fn(...next.args); } catch (err) { errors.push(err); }
      }
      now = end;
    },
    pending: () => timers.size,
  };
}

// open loads the page as /?fast with pausing off (on with pausing), on
// fixture f. /defaults answers with the fixture's, and /status with status;
// with walk, /run, /release and the on-chain check's eth_call to the
// fixture's node answer as the fixture's run did, each recorded in requests.
// Any other request is an error: a full run the page did not start sends
// none. /events opens with an empty replay, its live event sent, unless
// joining: the test then feeds the replay and the live event itself.
async function open(f, { walk = false, pausing = false, status = 'run', joining = false } = {}) {
  const errors = [];
  const vc = new VirtualConsole();
  vc.on('jsdomError', err => errors.push(err));
  vc.on('error', (...a) => errors.push(new Error('console.error: ' + a.join(' '))));
  let source = null, timers = null;
  const resized = [];
  const requests = { run: [], release: 0, ethCall: [] };
  const dom = new JSDOM(PAGE, {
    url: 'http://localhost:9092/?fast',
    runScripts: 'dangerously',
    pretendToBeVisual: true,
    virtualConsole: vc,
    beforeParse(win) {
      timers = clock(win, errors);
      win.localStorage.setItem('enygmaRetailShieldPause', pausing ? 'on' : 'off');
      // What a browser has and jsdom lacks; layout is all zeros here.
      // Each ResizeObserver's callback is kept in resized, for a test to call as a resize would.
      win.ResizeObserver = class { constructor(cb) { resized.push(cb); } observe() {} unobserve() {} disconnect() {} };
      win.SVGElement.prototype.getBBox = () => ({ x: 0, y: 0, width: 0, height: 0 });
      win.SVGElement.prototype.beginElement = () => {};
      win.structuredClone ||= v => win.JSON.parse(win.JSON.stringify(v));
      win.EventSource = class { constructor(url) { assert.strictEqual(url, '/events'); source = this; } close() {} };
      // answer is a 200 response with JSON value v, parsed in the page's realm.
      const answer = v => { const body = JSON.stringify(v); return { ok: true, status: 200, json: async () => win.JSON.parse(body), text: async () => body }; };
      win.fetch = async (url, init = {}) => {
        if (url === '/defaults') return answer(f.defaults);
        if (url === '/status') return answer({ state: status });
        if (walk && url === '/run') { requests.run.push(JSON.parse(init.body)); return answer({ status: 'started' }); }
        if (walk && url === '/release') { requests.release++; return answer({ status: 'released' }); }
        if (walk && url === f.defaults.chain?.rpcUrl) {
          const { method, params: [{ to, data }] } = JSON.parse(init.body);
          requests.ethCall.push(data);
          if (method !== 'eth_call' || to !== f.defaults.chain.verifier) throw new Error(`unexpected ${method} to ${to}`);
          if (!(data in f.ethCall)) throw new Error(`an eth_call the run never made: ${data.slice(0, 74)}…`);
          return answer({ jsonrpc: '2.0', id: 1, result: f.ethCall[data] });
        }
        throw new Error(`unexpected request to ${url}`);
      };
    },
  });
  const onRejection = err => errors.push(err);
  process.on('unhandledRejection', onRejection);
  test.after(() => { process.off('unhandledRejection', onRejection); dom.window.close(); });
  await tick();
  assert.ok(source, 'the page opened no EventSource');
  source.onopen?.();
  if (!joining) source.onmessage({ data: JSON.stringify(LIVE) });
  return { win: dom.window, doc: dom.window.document, source, timers, errors, requests, resized };
}

// LIVE ends /events' replay of the run so far.
const LIVE = { kind: 'live' };

// feed sends events to the page as /events delivers them, each a few
// virtual ms after the last; an exception names its event's index in the
// fixture, the first being at.
function feed({ source, timers, errors }, events, at = 0) {
  events.forEach((e, i) => {
    try { source.onmessage({ data: JSON.stringify(e) }); } catch (err) { err.message = `event ${at + i} (${e.kind}): ${err.message}`; errors.push(err); }
    timers.run(5);
  });
}

// playOut plays what the page has queued until no timer is left: the run's
// end, or a gate nothing releases by itself. Moments with pausing off
// release themselves after 8 s; it gives the queue all the time it needs.
async function playOut({ timers }) {
  await tick();
  for (let i = 0; i < 1000 && timers.pending(); i++) { timers.run(1000); await tick(); }
}

// finished fails unless the page shows its run done with every step
// succeeded, and returns the steps.
function finished({ doc }) {
  assert.strictEqual(doc.getElementById('statusText').textContent, 'done', 'the run did not play to its end');
  const all = [...doc.querySelectorAll('#steps .st')];
  assert.ok(all.length > 0, 'no steps');
  const unfinished = all.filter(el => !el.classList.contains('success')).map(el => el.id);
  assert.deepStrictEqual(unfinished, [], 'steps not shown as succeeded');
  return all;
}

// failOn fails with every exception the page has thrown so far.
function failOn(errors, when) {
  if (errors.length) assert.fail(`${errors.length} exception(s) ${when}:\n` + errors.map(e => e.stack || e).join('\n\n'));
}

// stripProofs drops a body's proof arrays, the one value the panel shortens:
// the gnark server's "proof" and the relayer requests' "usdrProof" (the
// page's proofKey), each a flat array of numbers.
const stripProofs = raw => raw.replace(/"(usdr)?proof"\s*:\s*\[[^\]]*\]/gi, '');
// fieldElements are a body's runs of 16 or more digits outside its proofs:
// field elements, bare or quoted, too long for a JS number.
const fieldElements = raw => stripProofs(raw).match(/\d{16,}/g) || [];
const hasProof = raw => stripProofs(raw) !== raw;

// ARGUMENT is each formula card's privacy argument, as checkFormulas expects
// it: its property (the title), its equation, what the chain sees, what stays
// private, why it holds, its line (note), for a card whose ✓ says what it
// checked rather than "equals" the chain's value, what it says (check) and,
// for a card whose ✓ (or ✗) is not the engine's, whether it shows ✓ (ok). A
// part that depends on the formula detail d is a function of it.
const ARGUMENT = {
  spendKey: {
    property: 'Only the owner can spend', eq: 'pk_spend = Poseidon(sk_spend)',
    sees: /pk_spend, in the UserRegistry and inside every commitment to the Sender/, private: /^stays private\s*sk_spend$/,
    why: /Poseidon is one-way, so pk_spend reveals nothing about sk_spend\..*needs sk_spend inside the proof.*nullifier’s key.*only its holder can spend the notes sent to pk_spend/,
    // A walkthrough's says its fold holds a throwaway demo key; a full run's has no fold to say it of.
    note: d => d.formula.chain ? /throwaway/ : /^$/,
  },
  commitment: {
    property: 'Hiding', eq: 'commitment = Poseidon(pk_spend, salt, amount, token)',
    sees: /the commitment/, private: /pk_spend.*salt.*amount.*token/, why: /Poseidon is one-way.*random salt.*guessed amount can’t be checked/,
    note: /opening is public on chain[^.]*\. Privacy starts at the first spend/,
  },
  conservation: {
    property: 'Amounts hidden, yet balanced', eq: 'Σin = Σout: in₀ = out₀ + out₁, with no fee in the circuit; and every value 0 ≤ v < 10³⁶',
    sees: /only commitments: the spent note’s, behind its nullifier, and the two new ones/, private: /^stays private\s*every amount: the spent note’s, the payment’s, the change$/,
    why: /amounts sit inside the commitments, hidden as the commitment card’s Hiding says\..*circuit proves Σin = Σout over these hidden amounts.*range check is why no one can mint.*“negative” amount.*0 ≤ v < 10³⁶ rules that out/,
    // A walkthrough's ✓ is the amounts summing, in range, and the Verifier accepting the proof.
    check: d => d.formula.ok ? /: the amounts sum, each is in range, and the chain answers true to the Verifier.s verifyProof/ : /: not all hold of the amounts summing/,
  },
  feeConservation: {
    property: 'Amounts hidden, the fee exact', eq: 'Σin = out₀ + out₁: in₀ = out₀ + out₁, with out₀ = Fee, the public fixed fee; and every value 0 ≤ v < 10³⁶',
    sees: /^chain sees\s*the public Fee, and only commitments: the spent USDr note’s, behind its nullifier, the relayer’s fee note and the change$/, private: /^stays private\s*the spent USDr note’s amount and the change$/,
    why: /As on the payment’s conservation card, the amounts sit inside the commitments, the circuit proves Σin = out₀ \+ out₁ over them.*range check rules out a “negative” change\. One more constraint pins out₀, the relayer’s fee note, to Fee, a public input EnygmaDvp checks equals its fixed fee: the relayer is paid exactly the fee, no more and no less, while the payer’s USDr balance stays hidden\.$/,
    // A walkthrough's ✓ is the amounts summing, in range, and out₀ the public Fee EnygmaDvp requires.
    check: d => d.formula.ok ? new RegExp(`: the amounts sum, each is in range, and out₀ equals the public Fee, ${d.formula.chain.value}, EnygmaDvp.s usdrFixedFeeAmount`) : /: not all hold of the amounts summing/,
  },
  noteEncryption: {
    property: 'Only the recipient (and the auditor) can read it',
    eq: '(capsule, ss) = ML-KEM-768.Encaps(view key) → salt, k = HKDF(ss) → sealed = AES-GCM_k(token, amount); the recipient: ss = Decaps(view key, capsule), the same salt and k, opens sealed, and Poseidon(pk_spend, salt, amount, token) = commitment',
    sees: /the capsule and the sealed payload/, private: /^stays private\s*the shared secret ss, the salt, the amount, the token$/,
    why: /Only the view key’s holder can decapsulate the capsule to the shared secret.*ML-KEM-768 is post-quantum.*AES-GCM fails to open under any other key.*The auditor reads the note too: it recovers every user’s view key/,
  },
  tagChannelSetup: {
    property: 'Only the payee (and the auditor) can open it',
    eq: '(ss, c₁) = ML-KEM-768.Encaps(pk_view); k_ch = HKDF-SHA256(ss, "enygma-channel-key-v1"); c₂ = AES-256-GCM_k_ch(msg ‖ senderId; AAD = c₁); bitmap = every registered user',
    sees: /^chain sees\s*the record in TagChannelRegistry: c₁, c₂ and the bitmap, sent by the relayer$/, private: /^stays private\s*the shared secret ss, who the payee is, and the payer’s senderId inside c₂$/,
    why: /only its holder can decapsulate c₁ to ss, and the auditor, which recovers every user’s view key\..*c₁ bound in as associated data.*The bitmap sets every registered user’s bit, so it names nobody.*msg\.sender is the relayer’s, not the payer’s\.$/,
    note: /^Every later payment between the two, in this direction, rides on ss: its tag and the key its note is sealed with derive from it, so no payment carries a capsule of its own\..*senderId in c₂\.$/,
  },
  tagChannelDetection: {
    property: 'Only the payee (and the auditor) recognises it',
    eq: 'for each record: ss′ = ML-KEM-768.Decaps(sk_view, c₁); k′ = HKDF-SHA256(ss′, "enygma-channel-key-v1"); AES-256-GCM.Open_k′(c₂; AAD = c₁) opens: mine, fails: not mine',
    sees: /^chain sees\s*nothing new: the scan only reads the records$/, private: /^stays private\s*which record the payee opened, and that they opened one at all$/,
    why: /^why it holdsDecaps never fails: ML-KEM’s implicit rejection returns a secret for any capsule.*the AEAD’s authentication fails, and that failure means “not mine”\. The scan only reads, and a read leaves nothing on chain\.$/,
    // A walkthrough's ✓ is the scan's real counts.
    check: /: \d+ records? checked, 1 opened: .*'s scan of the records TagChannelRegistry published since their last one/,
  },
  tag: {
    property: 'Unlinkable, one per block and direction', eq: 't = Poseidon("enygma-tag-v1", ss mod p, block_n, pk_spend^payee)',
    sees: /^chain sees\s*the tag t and block_n in the payment’s own ChannelPayment event, sent by the relayer$/, private: /^stays private\s*the shared secret ss, who the payee is, and who paid$/,
    why: /Poseidon is one-way and only the payer and the payee hold ss.*block_n changes it every block.*The payee’s spend key is in it so the two directions differ: without it, a payment each way over one tag channel for the same block would get the same tag and match the payer’s own scan\. The domain constant keeps it apart from every other hash over ss\.$/,
    note: /^The payer tags the payment for block_n.*before proving it; it settles in block_n or up to 100 blocks later\..*computes, for each block, the tag of every channel they hold/,
    // A walkthrough's ✓ names block_n and payment 1's transaction.
    check: /: equals the tag EnygmaDvp.s ChannelPayment event logged for block_n \d+, in the payment.s own transaction \(tx 0x[0-9a-f]{64}, block \d+\)/,
  },
  channelPayment: {
    property: 'Settles with its tag and note, or not at all',
    eq: 'h = keccak256(abi.encode(keccak256("enygma-channel-payment-v1"), block_n, t, ctxt)) mod p, the proof’s StCiphertextHash',
    sees: /^chain sees\s*block_n, t and ctxt in the calldata and the ChannelPayment event, and h among the proof’s public inputs$/, private: /^stays private\s*nothing more: h is a hash of what is already public$/,
    why: /The proof was made for h, so it verifies only with this block_n, t and ctxt.*can’t drop the tag, swap the sealed note or move it to another block\..*neither kind of proof settles as the other\.$/,
    // A walkthrough's ✓ names the proof's public input and payment 1's transaction.
    check: /: equals the proof.s StCiphertextHash, the Payment public input EnygmaDvp compared it with before settling \(tx 0x[0-9a-f]{64}\)$/,
  },
  tagPayload: {
    property: 'Only the payee (and the auditor) can read it',
    eq: 'k_b = HKDF-SHA256(ss, "enygma-block-key-v1" ‖ block_n ‖ pk_spend^payee); ctxt = AES-256-GCM_k_b(amount ‖ token ‖ salt); the payee opens ctxt, and Poseidon(pk_spend, salt, amount, token) = commitment',
    sees: /^chain sees\s*ctxt beside the tag in the ChannelPayment event, and the note’s commitment in the vault$/, private: /^stays private\s*the block key k_b, the amount, the token, the salt$/,
    why: /k_b derives from ss.*AES-GCM fails under any other key.*the key changes with the block and the direction.*the payee hashes the opening with their pk_spend to the commitment the payment settled before keeping the note\.$/,
    // A walkthrough's ✓ names the vault's Commitment event and payment 1's transaction.
    check: /: equals the vault.s Commitment event for Ana.s note \(tx 0x[0-9a-f]{64}\)$/,
  },
  groth16: {
    property: 'Zero-knowledge and soundness', eq: 'on BN254: e(A, B) = e(α, β) · e(L, γ) · e(C, δ), with L = IC₀ + Σ xᵢ · ICᵢ',
    sees: /^chain sees\s*the proof \(A, B, C\) and the public inputs$/, private: /the whole witness/,
    why: /^why it holdsZero-knowledge: the proof reveals nothing beyond its public inputs.*Soundness: no one can make a proof that checks without a valid witness, so the chain can trust a proof it can’t look inside\.$/,
    note: /A, B and C are the proof.*L is the public inputs xᵢ folded into one point/,
    // A walkthrough's ✓ is the chain's answer to the page's on-chain check: ✗ once TAMPER changed an input.
    ok: d => d.formula.ok && !tampered,
    check: d => tampered
      ? new RegExp(`: TAMPER changed one public input, ${verifyProofCall().tamper.name.replace(/[[\]]/g, '\\$&')} 0x.* → 0x.*, and the chain answers false to the Verifier.s verifyProof`)
      : /: the chain answers true to the Verifier.s verifyProof/,
  },
  merklePath: {
    property: 'Anonymity', eq: 'nodeᵢ₊₁ = Poseidon(left, right): nodeᵢ and siblingᵢ, ordered by bit i of the leaf index, from node₀ = leaf up 16 levels to root = node₁₆',
    sees: d => new RegExp(`the root and the tree number, tree ${d.tree}$`), private: /the leaf and its position/,
    // A walkthrough's names the crowd: the leaves its tree held when the root was taken.
    why: d => new RegExp(`the note is one of the ${d.formula.leaves ? `${d.formula.leaves} ` : ''}leaves of tree ${d.tree}, not which\\. A deeper tree means a larger crowd to hide in`),
  },
  nullifier: {
    property: 'Unlinkable, spend-once', eq: 'nullifier = Poseidon(sk_spend, tree · 2¹⁶ + leaf index, vault)',
    sees: /the nullifier/, private: /sk_spend.*position/,
    why: /Linking a nullifier to its note needs sk_spend.*same key at the same position of another vault has another nullifier.*same note always gives the same nullifier, so the vault refuses a second spend/,
    // A walkthrough's points at its own replay; a full run's at a walkthrough's.
    note: d => d.formula.chain ? /^The replay shows that refusal: after payment 2/ : /^A walkthrough’s replay shows that refusal: after payment 2/,
  },
};

// TIE_LINE is the relay hop's line on how a USDr fee is tied to its payment.
const TIE_LINE = /^How the fee is tied to the payment: the fee proof names it\. Its public input CiphertextHash hashes the payment proof’s public inputs with the fee note’s ciphertexts, and EnygmaDvp recomputes it from the payment beside it, so the fee settles only with that payment, in one transaction, whoever submits them\. The payment does not name the fee: whoever holds it can settle it alone, and the relayer goes unpaid\. And the relayer checks off chain, from the fee note’s opening sent with the request, that the fee note is its own\.$/;

// firstTie is run f's first hop relaying a payment with its USDr fee (its
// request goes to /relay/payment_usdr_fee, or /relay/channel_payment_usdr_fee
// over a tag channel): the one hop the tie line shows on.
const firstTie = f => f.events.find(e => e.kind === 'hop' && e.label === 'relay' && (e.hopDetail || []).some(d => d.kind === 'http' && /\/relay\/(channel_)?payment_usdr_fee$/.test(d.url)));

// checkTie fails unless the hop detail panel shows the fee's tie line on
// hop h exactly when h is run f's first fee-paying relay, and nowhere else.
// It returns 1 if it showed.
function checkTie(doc, f, h, where) {
  const ties = h === firstTie(f);
  const shown = [...doc.querySelectorAll('#hopPanel .tie')];
  assert.strictEqual(shown.length, ties ? 1 : 0, `${where}: the fee's tie line ${ties ? 'missing on a fee-paying relay' : `on ${h.label}`}`);
  if (ties) assert.match(shown[0].textContent, TIE_LINE, `${where}: the fee's tie line`);
  return ties ? 1 : 0;
}

// tampered says whether the walkthrough's on-chain proof check was last
// sent tampered: the Groth16 card's ✓ follows it.
let tampered = false;

// checkFormulas fails unless the hop detail panel shows one formula card
// per formula detail of hop h, each with its privacy argument (ARGUMENT),
// and, only when the detail carries values (a walkthrough's), one line with
// its ✓ (or ✗) naming the chain's value and a closed "this run's values"
// fold with every input, the result and the chain's value digit for digit,
// in order. A value-less detail (a full run's) shows no value, check or
// fold. It returns how many values it checked.
function checkFormulas(doc, h, where) {
  const fs = (h.hopDetail || []).filter(d => d.kind === 'formula');
  const shown = [...doc.querySelectorAll('#hopPanel .formula')];
  assert.strictEqual(shown.length, fs.length, `${where}: formula cards shown`);
  let n = 0;
  fs.forEach(({ formula: f }, i) => {
    const card = shown[i], at = `${where}, ${f.name} formula`;
    const a = ARGUMENT[f.name], part = v => typeof v === 'function' ? v(fs[i]) : v;
    assert.ok(a, `${at}: a formula the replay test has no argument for`);
    assert.strictEqual(card.querySelector('.fprop')?.textContent, a.property, `${at}: its property as the title`);
    assert.strictEqual(card.querySelector('.feq')?.textContent, a.eq, `${at}: its equation`);
    const sees = card.querySelector('.farg.sees'), priv = card.querySelector('.farg.priv');
    assert.ok(sees?.querySelector('.vis.pub'), `${at}: a chain-sees line with the public tag`);
    assert.match(sees.textContent, part(a.sees), `${at}: what the chain sees`);
    assert.ok(priv?.querySelector('.vis.priv'), `${at}: a stays-private line with the private tag`);
    assert.match(priv.textContent, part(a.private), `${at}: what stays private`);
    assert.match(card.querySelector('.fwhy')?.textContent || '', part(a.why), `${at}: why it holds`);
    if (a.note) assert.match(card.querySelector('.fnote')?.textContent || '', part(a.note), `${at}: its line`);
    const fold = card.querySelector('details.fvals'), chk = card.querySelector('.fchk');
    if (!f.chain) {
      assert.ok(!fold && !chk && !card.querySelector('.fv'), `${at}: a value-less (full run) card shows a value, check or values fold`);
      return;
    }
    assert.ok(chk, `${at}: no check line`);
    const ok = a.ok ? part(a.ok) : f.ok;
    assert.match(chk.textContent, new RegExp(`^${ok ? '✓' : '✗'} checked against the chain with this run’s values`), `${at}: the check line`);
    assert.ok(chk.textContent.includes(f.chain.name), `${at}: the check line names the chain's value`);
    assert.match(chk.textContent, a.check ? part(a.check) : new RegExp(`: ${ok ? 'equals' : 'differs from'} `), `${at}: what the check line says it checked`);
    assert.ok(fold, `${at}: no "this run's values" fold`);
    assert.strictEqual(fold.querySelector('summary')?.textContent, 'this run’s values', `${at}: the values fold's summary`);
    assert.ok(!fold.open, `${at}: the values fold is open, want it closed`);
    const values = [...card.querySelectorAll('.fv')];
    assert.ok(values.every(v => fold.contains(v)), `${at}: a value outside the values fold`);
    // In card order: each input, the result, then the chain's value.
    const want = [...f.inputs.map(x => x.value), f.result, f.chain.value];
    assert.deepStrictEqual(values.map(v => v.textContent), want, `${at}: its values, digit for digit, in order`);
    n += want.length;
    for (const x of f.inputs) assert.ok(fold.textContent.includes(x.name), `${at}: input ${x.name} unnamed`);
  });
  return n;
}

// checkProvers fails unless the hop detail panel shows one prover card per
// prover detail of hop h, each naming its circuit and its constraint count
// as the gnark server's stats give them, and, only when the detail carries a
// witness (a walkthrough's), the line on who sees the witness and a closed
// fold with every witness value, then the proof and the public signals,
// digit for digit, in order. A full run's shows no value, line or fold. It
// returns how many cards it checked.
function checkProvers(doc, h, where) {
  const ps = (h.hopDetail || []).filter(d => d.kind === 'prover');
  const shown = [...doc.querySelectorAll('#hopPanel .prover')];
  assert.strictEqual(shown.length, ps.length, `${where}: prover cards shown`);
  ps.forEach((d, i) => {
    const card = shown[i], p = d.prover, at = `${where}, ${d.circuit} prover`;
    assert.ok(p.stats, `${at}: no stats from the gnark server`);
    assert.ok(card.textContent.includes(`ran the ${d.circuit} circuit`), `${at}: the circuit`);
    assert.ok(card.querySelector('.pstats').textContent.includes(p.stats.constraints.toLocaleString('en-US')), `${at}: the constraint count`);
    const fold = card.querySelector('details.pvals'), values = [...card.querySelectorAll('.fv')];
    if (!(p.witness || []).length) {
      assert.ok(!fold && !values.length && !card.querySelector('.pnote'), `${at}: a full run’s card shows a value, line or fold`);
      return;
    }
    assert.match(card.querySelector('.pnote')?.textContent || '', /^Whoever proves sees the whole witness\. In this demo the gnark server stands in for proving inside the wallet/, `${at}: who sees the witness`);
    assert.ok(fold && !fold.open, `${at}: no closed witness fold`);
    assert.ok(values.every(v => fold.contains(v)), `${at}: a value outside the fold`);
    assert.deepStrictEqual(values.map(v => v.textContent), [...p.witness.flatMap(w => w.values), ...p.proof, ...p.signals], `${at}: the witness, proof and signals, digit for digit, in order`);
  });
  return ps.length;
}

// proverDetails fails unless every proof hop of fixture f carries one prover
// detail with the gnark server's stats, a witness exactly when withWitness.
function proverDetails(f, withWitness) {
  const proofs = f.events.filter(e => e.kind === 'hop' && e.to === 'gnark' && !e.failed);
  assert.ok(proofs.length > 0, 'no proof hops');
  for (const h of proofs) {
    const ps = (h.hopDetail || []).filter(d => d.kind === 'prover');
    assert.strictEqual(ps.length, 1, `${h.step} ${h.label}: prover details`);
    assert.ok(ps[0].prover.stats?.constraints > 0, `${h.step} ${h.label}: no constraint count from the gnark server`);
    assert.strictEqual(!!ps[0].prover.witness?.length, withWitness, `${h.step} ${h.label}: ${withWitness ? 'no witness in a walkthrough' : 'a witness in a full run'}`);
  }
}

// detailHopsOf is fixture f's hops with a hop detail, per step, in the order the panel keeps them.
function detailHopsOf(f) {
  const out = {};
  for (const e of f.events) if (e.kind === 'hop' && e.hopDetail && e.step) (out[e.step] ||= []).push(e);
  return out;
}

// replayAll clicks each finished step of run f and steps through all its hop
// details with the hop detail panel's folds open, failing on an exception,
// on a hop detail count other than the run's, and on a field element of an
// HTTP body not shown digit for digit or a body with a proof not in full.
async function replayAll(page, f, all) {
  const { doc, timers, errors } = page;
  const $ = id => doc.getElementById(id);
  const detailHops = detailHopsOf(f);
  let replayed = 0, checkedElements = 0, fullProofs = 0, formulaValues = 0, ties = 0, provers = 0;
  for (const el of all) {
    const step = el.id.slice('step-'.length), hops = detailHops[step] || [];
    // Back to live first: a step with no hop details leaves the panel as it was.
    doc.querySelector('#hopPanel [data-replay="live"]')?.click();
    el.click();
    await tick();
    if (!hops.length) { assert.ok(!doc.querySelector('#hopPanel .replay'), `${step} has no hop details but replays`); continue; }
    for (let i = 0; i < hops.length; i++) {
      const bar = doc.querySelector('#hopPanel .replay');
      assert.ok(bar, `${step}: not replaying`);
      assert.match(bar.textContent, new RegExp(`hop detail ${i + 1} of ${hops.length}\\b`), `${step}: the replay bar`);
      for (const id of ['hopValues', 'hopWire']) if ($(id) && !$(id).open) { $(id).open = true; await tick(); }
      timers.run(0);
      failOn(errors, `opening the folds of ${step}'s hop detail ${i + 1}`);

      // Every field element of each body shows as it was sent in the shortened body;
      // a body with a proof shows in full behind "show in full".
      // Each body is checked in its own <pre>: a request often repeats its response's values.
      const http = hops[i].hopDetail.filter(d => d.kind === 'http');
      const wires = [...doc.querySelectorAll('#hopWire .wire')].filter(w => w.querySelector('.lbl')?.textContent === 'request body');
      assert.strictEqual(wires.length, http.length, `${step} hop detail ${i + 1}: HTTP exchanges shown`);
      http.forEach((d, j) => {
        const shown = [...wires[j].querySelectorAll(':scope > pre')].map(p => p.textContent);
        const full = [...wires[j].querySelectorAll(':scope > details pre')].map(p => p.textContent);
        assert.strictEqual(shown.length, 2, `${step} hop detail ${i + 1}, ${d.url}: a request and a response body`);
        [['request', d.request || ''], ['response', d.response || '']].forEach(([part, raw], k) => {
          for (const n of fieldElements(raw)) {
            assert.ok(shown[k].includes(n), `${step} hop detail ${i + 1}, ${d.url} ${part}: ${n} is not shown digit for digit`);
            checkedElements++;
          }
          if (hasProof(raw)) { assert.ok(full.includes(raw), `${step} hop detail ${i + 1}, ${d.url} ${part}: the body in full`); fullProofs++; }
        });
      });
      formulaValues += checkFormulas(doc, hops[i], `${step} hop detail ${i + 1}`);
      ties += checkTie(doc, f, hops[i], `${step} hop detail ${i + 1}`);
      provers += checkProvers(doc, hops[i], `${step} hop detail ${i + 1}`);
      replayed++;
      const next = doc.querySelector('#hopPanel [data-replay="next"]');
      if (i < hops.length - 1) { assert.ok(!next.disabled, `${step}: › disabled at ${i + 1} of ${hops.length}`); next.click(); await tick(); }
    }
    failOn(errors, `replaying ${step}`);
  }
  assert.strictEqual(replayed, Object.values(detailHops).flat().length, 'hop details replayed');
  assert.ok(checkedElements > 0 && fullProofs > 0, `checked ${checkedElements} field elements and ${fullProofs} full bodies`);
  assert.strictEqual(ties, (f.run || f.defaults)?.usdrFee ? 1 : 0, 'relay hops replayed with the fee’s tie line: one in a fee-paying run');
  assert.ok(provers > 0, 'no prover card replayed');
  return { formulaValues, ties };
}

test('the default run fixture is a real default run, with the cases the replay is there for', () => {
  const kinds = DEFAULT_RUN.events.map(e => e.kind);
  assert.strictEqual(kinds[0], 'reset');
  assert.strictEqual(kinds.at(-1), 'done', 'the run did not finish');
  assert.ok(!DEFAULT_RUN.defaults.walkthrough && !kinds.includes('action'), 'a walkthrough, not a default run');
  const details = DEFAULT_RUN.events.flatMap(e => e.hopDetail || []);
  assert.ok(details.some(d => d.kind === 'receipt' && !d.events), 'no receipt that logged no events (a gas funding)');
  const http = details.filter(d => d.kind === 'http');
  assert.ok(http.some(d => hasProof(d.response || '')), 'no proof in an HTTP response');
  assert.ok(http.some(d => /[:[,]\s*\d{16,}\s*[,\]}]/.test(stripProofs(d.request + d.response))),
    'no bare field element outside a proof: the digit-for-digit check would check nothing');
  // A full run's formula details carry only their name, each once on its
  // first hop: the spend key on the Sender's registration, the commitment on
  // the shield, the Merkle path and value conservation on payment 1's proof
  // request, the nullifier on its settlement, and, tags on, note encryption on
  // the audit: each participant opens their note with a tag channel's key;
  // and the tag channel setup and detection on the Sender's tag channel to
  // payment 1's payee, in the channels step.
  const formulas = DEFAULT_RUN.events.filter(e => e.kind === 'hop').flatMap(hop => (hop.hopDetail || []).filter(d => d.kind === 'formula').map(detail => ({ hop, detail })));
  assert.deepStrictEqual(formulas.map(({ hop, detail }) => [hop.step, `${hop.from} → ${hop.to}`, detail.formula.name]),
    [['register', 'actor1 → UserRegistry', 'spendKey'], ['channels', 'actor1 → relayer', 'tagChannelSetup'], ['channels', 'TagChannelRegistry → actor2', 'tagChannelDetection'], ['shield', 'actor1 → Erc20CoinVault', 'commitment'], ['fanout_1', 'actor1 → gnark', 'merklePath'], ['fanout_1', 'actor1 → gnark', 'conservation'], ['fanout_1', 'actor1 → gnark', 'feeConservation'], ['fanout_1', 'actor1 → relayer', 'tag'], ['fanout_1', 'relayer → EnygmaDvp', 'nullifier'], ['fanout_1', 'relayer → EnygmaDvp', 'groth16'], ['fanout_1', 'relayer → EnygmaDvp', 'channelPayment'], ['discover', 'EnygmaDvp → actor2', 'tagPayload'], ['audit', 'Erc20CoinVault → auditor', 'noteEncryption']],
    'formula details: the spend key on the Sender’s registration, the tag channel setup and detection on the Sender’s tag channel to payment 1’s payee, the commitment on the shield, the Merkle path, value conservation, the fee’s value conservation, the tag on its relay, the nullifier, the Groth16 check and the bound payload on payment 1, the sealed note on its payee’s open note, note encryption on the audit');
  for (const { detail } of formulas) assert.deepStrictEqual(Object.keys(detail.formula), ['name'], `a full run’s ${detail.formula.name} formula detail carries values`);
  // Every proof hop carries a prover card's stats, and no witness.
  proverDetails(DEFAULT_RUN, false);
});

test('the page plays the whole default run and replays every step’s hop details without an exception, showing every field element digit for digit', async () => {
  const page = await open(DEFAULT_RUN);
  // Up to each hop with a formula: its value-less card shows as it plays.
  let fed = 0;
  for (const [at, e] of DEFAULT_RUN.events.entries()) {
    if (e.kind !== 'hop' || !(e.hopDetail || []).some(d => d.kind === 'formula')) continue;
    feed(page, DEFAULT_RUN.events.slice(fed, at + 1), fed);
    fed = at + 1;
    await playOut(page);
    checkFormulas(page.doc, e, `${e.step} ${e.label}, live`);
  }
  assert.ok(fed > 0, 'no formula card played');
  feed(page, DEFAULT_RUN.events.slice(fed), fed);
  await playOut(page);
  failOn(page.errors, 'while playing the run');
  assert.ok(!page.doc.getElementById('hopFold').open, 'a full run opened the hop detail fold by itself');
  const all = finished(page);
  await replayAll(page, DEFAULT_RUN, all);
  failOn(page.errors, 'at the end');
});

// The walkthrough's gates: one action event per release.
const GATES = WALKTHROUGH.events.filter(e => e.kind === 'action').length;
// verifyProofCall is the walkthrough's on-chain proof check call, from its verifyProof field.
const verifyProofCall = () => JSON.parse(WALKTHROUGH.events.find(e => e.kind === 'proto' && e.field === 'verifyProof').value);

test('the walkthrough fixture is a real walkthrough, with the cards the replay is there for', () => {
  const kinds = WALKTHROUGH.events.map(e => e.kind);
  assert.strictEqual(kinds[0], 'reset');
  assert.strictEqual(kinds.at(-1), 'done', 'the walkthrough did not finish');
  assert.ok(WALKTHROUGH.run.walkthrough && GATES > 0, 'not a walkthrough');
  const details = WALKTHROUGH.events.flatMap(e => e.hopDetail || []);
  for (const kind of ['witness', 'publicInputs', 'refusal']) assert.ok(details.some(d => d.kind === kind), `no ${kind} hop detail`);
  // Every proof hop carries a prover card's stats and the witness the gnark server received.
  proverDetails(WALKTHROUGH, true);
  assert.ok(details.some(d => d.kind === 'formula' && d.formula.name === 'commitment'), 'no commitment formula on the shield');
  assert.ok(WALKTHROUGH.events.some(e => e.step === 'register' && e.label === 'register' && e.from === 'actor1' && (e.hopDetail || []).some(d => d.kind === 'formula' && d.formula.name === 'spendKey' && d.formula.chain)),
    'no spend key formula, with its values, on the Sender’s registration');
  assert.ok(WALKTHROUGH.events.some(e => e.step === 'fanout_1' && e.label === 'prove Payment' && (e.hopDetail || []).some(d => d.kind === 'formula' && d.formula.name === 'conservation' && d.formula.chain)),
    'no value conservation formula, with its values, on payment 1’s proof request');
  assert.ok(WALKTHROUGH.events.some(e => e.step === 'fanout_1' && e.label === 'prove UsdrFee' && (e.hopDetail || []).some(d => d.kind === 'formula' && d.formula.name === 'feeConservation' && d.formula.chain)),
    'no fee value conservation formula, with its values, on payment 1’s USDr fee proof request');
  // Payment 1's settlement carries the Groth16 card with the proof and public inputs the on-chain check sends.
  const check = verifyProofCall();
  const groth16 = WALKTHROUGH.events.filter(e => e.step === 'fanout_1' && e.from === 'relayer' && e.to === 'EnygmaDvp').flatMap(e => (e.hopDetail || []).filter(d => d.kind === 'formula' && d.formula.name === 'groth16'));
  assert.strictEqual(groth16.length, 1, 'no Groth16 formula on payment 1’s settlement');
  assert.deepStrictEqual(groth16[0].formula.inputs.map(x => x.value), [...check.proof, ...check.inputs.map(x => x.value)],
    'the Groth16 card’s values: the proof and the public inputs the on-chain check sends');
  // It pays the USDr fee and tags every payment, as the Walkthrough button sends the form's defaults.
  assert.ok(WALKTHROUGH.run.usdrFee && WALKTHROUGH.run.tags, 'not a fee-paying, tagged walkthrough');
  for (const action of ['credit', 'channel', 'fee'])
    assert.ok(WALKTHROUGH.events.some(e => e.kind === 'action' && e.action === action), `no ${action} gate`);
  for (const label of ['prove UsdrFee', 'channelPaymentWithUsdrFee', 'scan tags'])
    assert.ok(WALKTHROUGH.events.some(e => e.kind === 'hop' && e.label === label), `no ${label} hop`);
  // Tags on, the participants open their notes by tag, so the audit is the first hop a view key opens a note's ciphertext by.
  assert.ok(WALKTHROUGH.events.some(e => e.step === 'audit' && e.label === 'audit' && e.from === 'Erc20CoinVault' && e.to === 'auditor' && (e.hopDetail || []).some(d => d.kind === 'formula' && d.formula.name === 'noteEncryption' && d.formula.chain)),
    'no note encryption formula, with its values, on the audit');
  // Payment 1 opens its tag channel: the setup card on the Sender's open channel, the detection card on the payee's scan.
  assert.ok(WALKTHROUGH.events.some(e => e.step === 'fanout_1' && e.label === 'open channel' && e.from === 'actor1' && (e.hopDetail || []).some(d => d.kind === 'formula' && d.formula.name === 'tagChannelSetup' && d.formula.chain)),
    'no tag channel setup formula, with its values, on payment 1’s open channel');
  assert.ok(WALKTHROUGH.events.some(e => e.step === 'fanout_1' && e.label === 'scan channels' && e.to === 'actor2' && (e.hopDetail || []).some(d => d.kind === 'formula' && d.formula.name === 'tagChannelDetection' && d.formula.chain)),
    'no tag channel detection formula, with its values, on payment 1’s payee’s scan channels');
  // Payment 1's relay carries the tag card, its settlement the bound payload card; its payee's tag-based open note, the sealed note card.
  assert.ok(WALKTHROUGH.events.some(e => e.step === 'fanout_1' && e.label === 'relay' && e.from === 'actor1' && e.to === 'relayer' && (e.hopDetail || []).some(d => d.kind === 'formula' && d.formula.name === 'tag' && d.formula.chain)),
    'no tag formula, with its values, on payment 1’s relay');
  assert.ok(WALKTHROUGH.events.some(e => e.step === 'fanout_1' && e.label === 'channelPaymentWithUsdrFee' && e.to === 'EnygmaDvp' && (e.hopDetail || []).some(d => d.kind === 'formula' && d.formula.name === 'channelPayment' && d.formula.chain)),
    'no bound payload formula, with its values, on payment 1’s settlement');
  assert.ok(WALKTHROUGH.events.some(e => e.step === 'discover' && e.label === 'open note' && e.to === 'actor2' && (e.hopDetail || []).some(d => d.kind === 'formula' && d.formula.name === 'tagPayload' && d.formula.chain)),
    'no tag payload formula, with its values, on payment 1’s payee’s open note');
  for (const name of ['merklePath', 'nullifier'])
    assert.ok(WALKTHROUGH.events.some(e => e.step === 'fanout_1' && (e.hopDetail || []).some(d => d.kind === 'formula' && d.formula.name === name)), `no ${name} formula on payment 1`);
  // The Merkle path card names its crowd: at least the leaves up to the spent one.
  for (const { formula: f } of details.filter(d => d.kind === 'formula' && d.formula.name === 'merklePath'))
    assert.ok(f.leaves > Number(f.inputs[0].name.match(/#(\d+)/)[1]), `the Merkle path's crowd is ${f.leaves} leaves, want more than its leaf index`);
  const chain = WALKTHROUGH.defaults.chain;
  assert.ok(chain?.rpcUrl && chain.verifier, '/defaults names no Verifier: the on-chain check would not call it');
  const call = verifyProofCall(), one = '0x' + '0'.repeat(63) + '1', zero = '0x' + '0'.repeat(64);
  assert.deepStrictEqual([WALKTHROUGH.ethCall[call.data], WALKTHROUGH.ethCall[call.tamper.data]], [one, zero],
    'the node’s answers to the genuine and the tampered verifyProof calls');
});

test('the page plays a walkthrough it started, Next pressed at every gate, and replays every step’s hop details without an exception', async () => {
  const page = await open(WALKTHROUGH, { walk: true });
  const { doc, errors, requests } = page;
  const tagChannelsSeen = inUse(page);
  const $ = id => doc.getElementById(id);

  // The Walkthrough button sends the fixture's run options, as the form holds /defaults.
  await tick();
  $('walkBtn').click();
  await tick();
  assert.strictEqual(requests.run.length, 1, 'the Walkthrough button sent no /run');
  for (const [k, v] of Object.entries(requests.run[0])) assert.deepStrictEqual(v, WALKTHROUGH.run[k], `/run ${k}`);

  // Each release's events reach the page only once Next has released it.
  const cards = { columns: false, refusal: false, verify: false };
  let formulaLive = false, tieLive = 0;
  const evs = WALKTHROUGH.events;
  let nexts = 0;
  for (let at = 0; at < evs.length;) {
    const gate = evs.findIndex((e, i) => i >= at && e.kind === 'action');
    const end = gate < 0 ? evs.length : gate + 1;
    feed(page, evs.slice(at, end), at);
    at = end;
    await playOut(page);
    failOn(errors, `playing up to gate ${nexts + 1}`);
    checkArcs(doc, WALKTHROUGH, at, `gate ${nexts + 1}`);
    for (const id of Object.keys(cards)) if (!$(id).hidden && $(id).innerHTML) cards[id] = true;
    // A formula card shows in the hop detail panel as its hop plays.
    const latest = evs.slice(0, at).findLast(e => e.kind === 'hop' && e.hopDetail);
    // The relay of a payment with its USDr fee shows how the fee is tied, as it plays.
    if (latest) tieLive += checkTie(doc, WALKTHROUGH, latest, `gate ${nexts + 1}, live`);
    if (latest?.hopDetail.some(d => d.kind === 'formula')) {
      checkFormulas(doc, latest, `gate ${nexts + 1}, live`);
      formulaLive = true;
      // The hop detail fold opened by itself; the presenter closes it, and it stays closed until the next formula hop.
      assert.ok($('hopFold').open, `gate ${nexts + 1}: the hop detail fold did not open by itself for ${latest.label}'s formula card`);
      $('hopFold').open = false;
      await tick();
      assert.ok(!$('hopFold').open, `gate ${nexts + 1}: the presenter could not close the hop detail fold`);
    }
    if (gate < 0) break;
    const { action, step } = evs[gate];
    assert.ok(!$('nextBtn').disabled, `gate ${nexts + 1} (${step}/${action}): Next is off`);
    $('nextBtn').click();
    nexts++;
    await tick();
    assert.strictEqual(requests.release, nexts, `gate ${nexts} (${step}/${action}): /release requests`);
  }
  failOn(errors, 'while playing the walkthrough');
  assert.strictEqual(nexts, GATES, 'Next pressed once per gate');
  assert.ok($('nextBtn').disabled, 'Next still on after the last gate');
  for (const [id, seen] of Object.entries(cards)) assert.ok(seen, `the ${id} card never showed`);
  // The Sender's six tag channels, each audited at the end, each lit at its opening and its tag.
  assert.deepStrictEqual(Object.values(expectedArcs(WALKTHROUGH).state), Array(6).fill('audited'), 'the walkthrough’s tag channels at the end');
  checkInUse(tagChannelsSeen, WALKTHROUGH, 'the walkthrough');
  assert.ok(formulaLive, 'no formula card showed while its hop played');
  assert.strictEqual(tieLive, 1, 'relays of a fee-paying payment that showed the fee’s tie line as they played');
  const all = finished(page);

  // The on-chain proof check asked the fixture's node, and shows its answers.
  const call = verifyProofCall(), verdict = () => $('verify').querySelector('.result')?.textContent;
  assert.deepStrictEqual(requests.ethCall, [call.data], 'the check’s eth_call');
  assert.strictEqual(verdict(), 'verifyProof → true');
  // The Groth16 card on payment 1's settlement follows the check: ✗ once tampered, ✓ again once checked.
  const settle = WALKTHROUGH.events.find(e => e.kind === 'hop' && e.step === 'fanout_1' && e.from === 'relayer' && e.to === 'EnygmaDvp');
  const groth16Mark = () => [...doc.querySelectorAll('#hopPanel .formula')].find(c => c.querySelector('.fprop')?.textContent === 'Zero-knowledge and soundness')?.querySelector('.fchk')?.textContent.slice(0, 1);
  $('step-fanout_1').click();
  await tick();
  for (let i = 0; i < 12 && !groth16Mark(); i++) { doc.querySelector('#hopPanel [data-replay="next"]').click(); await tick(); }
  assert.strictEqual(groth16Mark(), '✓', 'the Groth16 card on payment 1’s settlement, checked');
  checkFormulas(doc, settle, 'payment 1’s settlement, checked');
  $('verify').querySelector('[data-v="tamper"]').click();
  await tick(); await tick();
  assert.strictEqual(verdict(), 'verifyProof → false', 'the tampered call');
  tampered = true;
  assert.strictEqual(groth16Mark(), '✗', 'the Groth16 card did not turn ✗ under TAMPER');
  checkFormulas(doc, settle, 'payment 1’s settlement, tampered');
  $('verify').querySelector('[data-v="check"]').click();
  await tick(); await tick();
  tampered = false;
  assert.strictEqual(groth16Mark(), '✓', 'the Groth16 card did not turn ✓ again once checked');
  $('verify').querySelector('[data-v="tamper"]').click();
  await tick(); await tick();
  tampered = true;
  failOn(errors, 'checking the proof on chain');

  const { formulaValues } = await replayAll(page, WALKTHROUGH, all);
  assert.ok(formulaValues > 0, 'no formula card value checked');
  failOn(errors, 'at the end');
});

// ---- tag channel arcs ------------------------------------------------------

// actorIds maps each user's name to their diagram node, from run f's actor events.
const actorIds = f => Object.fromEntries(f.events.filter(e => e.kind === 'actor' && e.field === 'name').map(e => [e.value, 'actor' + e.actor]));

// participantsOf is run f's participants' nodes, in the order the fan-out pays them.
const participantsOf = f => f.events.filter(e => e.kind === 'actor' && e.field === 'name' && !['Issuer', 'Sender'].includes(e.value)).map(e => 'actor' + e.actor);

// expectedChannels is run f's tag channels as its run options imply them,
// each "payer>payee", in the order the run opens them: the Sender's to every
// participant, then, in a full run, the payer's to the payee of each
// scripted transfer.
function expectedChannels(f) {
  const run = f.run || f.defaults, id = actorIds(f);
  if (!run.tags) return [];
  const out = participantsOf(f).map(p => `${id.Sender}>${p}`);
  if (!run.walkthrough) for (const t of run.script) out.push(`${id[t.from]}>${id[t.to]}`);
  return out;
}

// expectedArcs is each tag channel arc's state once run f's first n events
// have played, as the hops imply it: the k-th "open channel" hop opens the
// k-th expected tag channel, sealed; a "scan channels" hop to its payee after it
// finds it; the audit's hop to the auditor after it audits it. It also gives
// the in-use chips those hops light, in order: one per opening, and one per
// tag, fanout_k's on the Sender's to participant k, transfer_k's on scripted
// transfer k's.
function expectedArcs(f, n = f.events.length) {
  const want = expectedChannels(f), run = f.run || f.defaults, id = actorIds(f), parts = participantsOf(f);
  const state = {}, chips = [];
  let opened = 0;
  for (const h of f.events.slice(0, n)) {
    if (h.kind !== 'hop' || h.failed) continue;
    if (h.label === 'open channel') {
      const key = want[opened++];
      assert.ok(key?.startsWith(h.from + '>'), `open channel hop ${opened} is from ${h.from}, want the payer of ${key}`);
      state[key] = 'sealed';
      chips.push(`${key} 🔒 ss → ${Object.keys(id).find(n => id[n] === key.split('>')[1])}`);
    } else if (h.label === 'scan channels') {
      for (const k in state) if (k.endsWith('>' + h.to) && state[k] === 'sealed') state[k] = 'found';
    } else if (h.label === 'audit' && h.to === 'auditor') {
      // Every tag channel is found before it is audited: sealed, then found, then audited.
      for (const k in state) assert.strictEqual(state[k], 'found', `${k} is ${state[k]} when the audit plays, want found`);
      for (const k in state) state[k] = 'audited';
    } else if (h.label === 'relay' && /a tag only/.test(h.detail || '')) {
      const [, kind, k] = h.step.match(/^(fanout|transfer)_(\d+)$/);
      const t = run.script[k - 1], key = kind === 'fanout' ? `${id.Sender}>${parts[k - 1]}` : `${id[t.from]}>${id[t.to]}`;
      chips.push(`${key} tag on 🔒 ss`);
    }
  }
  return { state, chips };
}

// checkArcs fails unless the arcs drawn are those run f's first n events
// imply, each in its state, joining its rows.
function checkArcs(doc, f, n, where) {
  const got = Object.fromEntries(arcs(doc).map(a => [a.key, a.state.join(' ')]));
  assert.deepStrictEqual(got, expectedArcs(f, n).state, `${where}: the tag channel arcs and their states`);
  checkArcsJoin(doc, where);
}

// inUse records each tag channel chip the diagram shows, "payer>payee text",
// with when it showed and went (virtual ms), and every dot and lit arc
// drawn with one. It times them as the DOM adds and removes them, not as a
// MutationObserver later reports them: feed moves the clock between events.
function inUse({ doc, win }) {
  const seen = { chips: [], dots: 0, hot: 0, left: () => doc.querySelectorAll('#chips .ch-chip, #chips .ch-dot, #chips .ch-hot').length };
  const of = new Map(), { appendChild } = win.Node.prototype, { remove } = win.Element.prototype;
  win.Node.prototype.appendChild = function (n) {
    const cls = n.classList;
    if (cls?.contains('ch-chip')) { const c = { el: n, at: win.performance.now() }; of.set(n, c); seen.chips.push(c); }
    if (cls?.contains('ch-dot')) seen.dots++;
    if (cls?.contains('ch-hot')) seen.hot++;
    return appendChild.call(this, n);
  };
  win.Element.prototype.remove = function () {
    if (of.has(this)) of.get(this).gone = win.performance.now();
    return remove.call(this);
  };
  return seen;
}

// checkInUse fails unless the diagram lit run f's tag channels as its hops
// imply, each with a dot and a lit arc, each for at least the hop's hold
// (MIN_HOLD in /?fast) and gone within two.
function checkInUse(seen, f, where) {
  const want = expectedArcs(f).chips;
  for (const c of seen.chips) c.key = `${c.el.dataset.from}>${c.el.dataset.to} ${c.el.textContent}`;
  assert.deepStrictEqual(seen.chips.map(c => c.key), want, `${where}: the tag channel chips shown, in order`);
  assert.strictEqual(seen.dots, want.length, `${where}: a dot along the arc with each chip`);
  assert.strictEqual(seen.hot, want.length, `${where}: a lit arc with each chip`);
  for (const c of seen.chips) {
    assert.ok(c.gone != null, `${where}: ${c.key} never went`);
    assert.ok(c.gone - c.at >= 120 && c.gone - c.at <= 240, `${where}: ${c.key} showed for ${c.gone - c.at} ms, want the hop's hold (120 ms) to twice it`);
  }
  assert.strictEqual(seen.left(), 0, `${where}: a tag channel chip, dot or lit arc left behind`);
}

// arcs reads the tag channel arcs the diagram draws: each one's payer and
// payee, state, tint, its path's two ends and its payee end mark's centre.
function arcs(doc) {
  return [...doc.querySelectorAll('#diagram .chan .ch-arc')].map(p => {
    const n = (p.getAttribute('d').match(/-?\d+(\.\d+)?/g) || []).map(Number);
    const end = doc.querySelector(`#diagram .chan .ch-end[data-from="${p.dataset.from}"][data-to="${p.dataset.to}"]`);
    return {
      key: `${p.dataset.from}>${p.dataset.to}`, from: p.dataset.from, to: p.dataset.to,
      state: ['sealed', 'found', 'audited'].filter(s => p.classList.contains(s)),
      tint: (p.getAttribute('style') || '').match(/--h:\s*var\((--own\d+)\)/)?.[1],
      start: n.slice(0, 2), finish: n.slice(-2),
      mark: end && [+end.getAttribute('cx'), +end.getAttribute('cy')],
    };
  });
}

// rowY is the y of node id's row on the diagram, from its transform.
const rowY = (doc, id) => +doc.querySelector(`#diagram .node[data-node="${id}"]`).getAttribute('transform').match(/translate\([^,]+,([^)]+)\)/)[1];

// checkArcsJoin fails unless every arc starts on its payer's row and ends,
// at its payee end mark, on its payee's row, coloured by its payer.
function checkArcsJoin(doc, where) {
  for (const a of arcs(doc)) {
    const at = `${where}, tag channel ${a.key}`;
    assert.ok(Math.abs(a.start[1] - rowY(doc, a.from)) <= 13, `${at}: starts at y ${a.start[1]}, not on the payer's row (${rowY(doc, a.from)})`);
    assert.ok(Math.abs(a.finish[1] - rowY(doc, a.to)) <= 13, `${at}: ends at y ${a.finish[1]}, not on the payee's row (${rowY(doc, a.to)})`);
    assert.deepStrictEqual(a.mark, a.finish, `${at}: the payee end mark is not at the arc's payee end`);
    assert.strictEqual(a.tint, '--own' + a.from.slice('actor'.length), `${at}: not coloured by its payer`);
  }
}

test('a default run draws one arc per tag channel, each from its payer’s row to its payee’s, coloured by the payer; they follow a resize, and a new run clears them', async () => {
  const page = await open(DEFAULT_RUN);
  const { doc } = page;
  feed(page, DEFAULT_RUN.events);
  await playOut(page);
  failOn(page.errors, 'while playing the run');
  const want = expectedChannels(DEFAULT_RUN);
  assert.strictEqual(want.length, 12, 'the default run’s options imply 12 tag channels');
  assert.deepStrictEqual(arcs(doc).map(a => a.key).sort(), [...want].sort(), 'the arcs drawn: one per tag channel');
  checkArcsJoin(doc, 'at the end');

  // A taller window: the diagram refits, its rows spread, and the arcs follow them.
  const canvas = doc.getElementById('diagram').parentElement, before = rowY(doc, 'actor7');
  Object.defineProperty(canvas, 'clientWidth', { configurable: true, value: 1200 });
  Object.defineProperty(canvas, 'clientHeight', { configurable: true, value: 840 });
  page.resized.forEach(cb => cb([]));
  failOn(page.errors, 'refitting the diagram');
  assert.ok(rowY(doc, 'actor7') > before + 100, `the rows did not spread on a resize: Felipe's at ${rowY(doc, 'actor7')}, was ${before}`);
  checkArcsJoin(doc, 'after a resize');

  // A new run clears the arcs; its first opening draws only its own.
  page.source.onmessage({ data: JSON.stringify({ kind: 'reset' }) });
  await tick();
  assert.deepStrictEqual(arcs(doc), [], 'arcs left from the last run after a new run’s reset');
  const first = DEFAULT_RUN.events.findIndex(e => e.kind === 'hop' && e.label === 'open channel');
  feed(page, DEFAULT_RUN.events.slice(1, first + 1), 1);
  await playOut(page);
  failOn(page.errors, 'starting a new run');
  checkArcs(doc, DEFAULT_RUN, first + 1, 'a new run’s first opening');
});

test('a default run’s tag channel arcs turn sealed, found and audited at their hops, and light with a dot and a chip on each opening and tag', async () => {
  const page = await open(DEFAULT_RUN);
  const seen = inUse(page);
  const marks = new Set(['open channel', 'scan channels', 'relay', 'audit']);
  let fed = 0;
  for (const [at, e] of DEFAULT_RUN.events.entries()) {
    if (e.kind !== 'hop' || !marks.has(e.label)) continue;
    feed(page, DEFAULT_RUN.events.slice(fed, at + 1), fed);
    fed = at + 1;
    await playOut(page);
    checkArcs(page.doc, DEFAULT_RUN, fed, `after event ${at} (${e.step} ${e.label} → ${e.to})`);
  }
  feed(page, DEFAULT_RUN.events.slice(fed), fed);
  await playOut(page);
  failOn(page.errors, 'while playing the run');
  const end = expectedArcs(DEFAULT_RUN);
  assert.ok(Object.values(end.state).length === 12 && Object.values(end.state).every(s => s === 'audited'), 'every tag channel audited at the end');
  assert.strictEqual(end.chips.length, 24, 'the default run lights 12 openings and 12 tags');
  checkInUse(seen, DEFAULT_RUN, 'the default run');
});

// tagsOff is run f as a tags-off run would send it: no Tag channels step
// (in the steps announced, nor its events), no tag scans, relays that carry
// no tag, and no tag channel fields, with tags off in its options. No
// tags-off run is recorded; the default run, cut, keeps every other hop that
// could draw an arc (the audit).
function tagsOff(f) {
  const cut = e => e.step === 'channels' || (e.kind === 'hop' && e.label === 'scan tags') || (e.kind === 'actor' && e.field === 'channels');
  const events = f.events.filter(e => !cut(e)).map(e => {
    if (e.kind === 'hop' && e.label === 'relay') return { ...e, detail: 'the relayer submits the transaction' };
    if (e.kind !== 'proto' || e.field !== 'steps') return e;
    return { ...e, value: JSON.stringify(JSON.parse(e.value).filter(s => s.id !== 'channels')) };
  });
  return { ...f, defaults: { ...f.defaults, tags: false }, events };
}

test('a tags-off run draws no tag channel arcs', async () => {
  const off = tagsOff(DEFAULT_RUN);
  assert.ok(off.events.some(e => e.kind === 'hop' && e.label === 'audit' && e.to === 'auditor'), 'the cut run lost its audit hop');
  const page = await open(off);
  const seen = inUse(page);
  feed(page, off.events);
  await playOut(page);
  failOn(page.errors, 'while playing a tags-off run');
  finished(page);
  assert.deepStrictEqual(arcs(page.doc), [], 'tag channel arcs on a tags-off run');
  assert.strictEqual(seen.chips.length, 0, 'tag channel chips on a tags-off run');
});

// FIVE_MOMENTS are the kickers of the concept moments every run plays, in
// order; a tags-on run plays the Tag channel moment before them.
const FIVE_MOMENTS = ['Hidden on chain', 'Proof', 'Relayer', 'Finding your notes', 'Auditor'];
// ideas are kickers as the card heads them: "Idea i of n · kicker".
const ideas = kickers => kickers.map((k, i) => `Idea ${i + 1} of ${kickers.length} · ${k}`);

// shownMoments records the kicker of each concept moment the page shows, in
// order, from the nodes the DOM added: a MutationObserver reports them late,
// but keeps each one it added.
function shownMoments({ doc, win }) {
  const shown = [];
  new win.MutationObserver(rs => {
    for (const r of rs) for (const n of r.addedNodes) if (n.classList?.contains('kicker')) shown.push(n.textContent);
  }).observe(doc.getElementById('moment'), { childList: true, subtree: true });
  return shown;
}

// TAG_CHANNEL_BEATS are the Tag channel moment's four beats: where each is,
// its zone, and what it must say.
const TAG_CHANNEL_BEATS = [
  { where: 'In the Sender’s wallet · private', zone: 'wallet', says: /ss, sealed to Ana’s view key in c₁.*keeps ss.*every later tag to Ana/ },
  { where: 'In TagChannelRegistry · public', zone: 'chain', says: /c₁, a sealed c₂, a bitmap of every user.*relayer under its own name.*names no one/ },
  { where: 'In Ana’s wallet · private', zone: 'wallet', says: /c₁ with her view key → ss.*c₂ opens under ss: the channel is hers.*Any other key.*different secret.*c₂ fails/ },
  { where: 'With each payment · public', zone: 'chain', says: /t = Poseidon\(“enygma-tag-v1”, ss, block, Ana’s pk_spend\).*New every block, bound into the payment’s proof: only Ana, the Sender and the auditor recognise it/ },
];

test('a default run holds the Tag channel concept moment before its Tag channels step, its four beats lighting in turn, and plays six moments', async () => {
  const page = await open(DEFAULT_RUN);
  const { doc, timers } = page;
  const shown = shownMoments(page);
  const at = DEFAULT_RUN.events.findIndex(e => e.kind === 'step_started' && e.step === 'channels');
  assert.ok(at > 0, 'the default run has no Tag channels step');
  feed(page, DEFAULT_RUN.events.slice(0, at + 1));
  const card = doc.getElementById('moment');
  for (let i = 0; i < 2000 && card.hidden; i++) { timers.run(100); await tick(); }
  failOn(page.errors, 'up to the Tag channels step');
  assert.ok(!card.hidden, 'no concept moment showed at the Tag channels step');
  assert.strictEqual(card.querySelector('.kicker').textContent, 'Idea 1 of 6 · Tag channel');
  assert.deepStrictEqual(arcs(doc), [], 'a tag channel opened while its concept moment held');
  const beats = [...card.querySelectorAll('.beat')];
  assert.deepStrictEqual(beats.map(b => [b.querySelector('.where').textContent, [...b.classList].filter(c => c !== 'beat' && c !== 'on')]),
    TAG_CHANNEL_BEATS.map(b => [b.where, [b.zone]]), 'the four beats: where each is and its zone');
  TAG_CHANNEL_BEATS.forEach((b, j) => assert.match(beats[j].textContent, b.says, `beat ${j + 1}`));
  const lit = () => card.querySelectorAll('.beat.on').length;
  for (let n = 1; n <= TAG_CHANNEL_BEATS.length; n++) {
    assert.strictEqual(lit(), n, `beats lit, ${(n - 1) * 1.8} s in`);
    timers.run(1800); await tick();
  }
  feed(page, DEFAULT_RUN.events.slice(at + 1), at + 1);
  await playOut(page);
  failOn(page.errors, 'while playing the run');
  finished(page);
  assert.deepStrictEqual(shown, ideas(['Tag channel', ...FIVE_MOMENTS]), 'the concept moments a tags-on run plays');
});

test('a tags-off run plays five concept moments, without the Tag channel one', async () => {
  const off = tagsOff(DEFAULT_RUN);
  const page = await open(off);
  const shown = shownMoments(page);
  feed(page, off.events);
  await playOut(page);
  failOn(page.errors, 'while playing a tags-off run');
  finished(page);
  assert.deepStrictEqual(shown, ideas(FIVE_MOMENTS), 'the concept moments a tags-off run plays');
});

// KEPT are the kinds of a run's events /events replays to a page that joins
// it partway, after the service lines: the broker's runKept and the reset.
const KEPT = new Set(['reset', 'proto', 'step_started', 'step_succeeded', 'step_failed', 'done', 'failed']);
// join feeds a page opened with joining what /events replays to a page that
// joins fixture f's run at event at: the run's events before at that it
// keeps, then the live event.
function join(page, f, at) {
  feed(page, [...f.events.slice(0, at).filter(e => KEPT.has(e.kind)), LIVE]);
}
const stepsOf = f => JSON.parse(f.events.find(e => e.kind === 'proto' && e.field === 'steps').value);
const succeededBefore = (f, at) => f.events.slice(0, at).filter(e => e.kind === 'step_succeeded').length;

// joined checks, straight after the replay, that the page shows fixture f's
// run as it stood at event at: a row for every step, those finished before
// at succeeded, the run running, and no gate or moment held.
function joined({ doc }, f, at) {
  assert.strictEqual(doc.querySelectorAll('#steps .st').length, stepsOf(f).length, 'the stepper’s rows, straight after the replay');
  assert.strictEqual(doc.querySelectorAll('#steps .st.success').length, succeededBefore(f, at), 'the steps shown succeeded, straight after the replay');
  assert.strictEqual(doc.getElementById('statusText').textContent, 'running', 'the status, straight after the replay');
  assert.ok(doc.getElementById('nextBtn').disabled, 'a gate held straight after the replay');
  assert.ok(doc.getElementById('moment').hidden, 'a concept moment showed straight after the replay');
}

test('a page that joins a default run partway shows its steps as the run has them at once, and numbers the moments it plays as a page that saw the run start', async () => {
  const at = DEFAULT_RUN.events.findIndex(e => e.kind === 'hop' && e.step === 'fanout_1');
  assert.ok(at > 0, 'the default run has no hop in payment 1');
  const page = await open(DEFAULT_RUN, { pausing: true, joining: true });
  const shown = shownMoments(page);
  join(page, DEFAULT_RUN, at);
  failOn(page.errors, 'on the replay');
  joined(page, DEFAULT_RUN, at);
  // Pausing off, the rest plays out with no Next.
  page.doc.getElementById('optPause').click();
  feed(page, DEFAULT_RUN.events.slice(at), at);
  await playOut(page);
  failOn(page.errors, 'while playing a run joined partway');
  finished(page);
  // Payment 1 had started: its moments are past, and those of Discover and Audit play.
  assert.deepStrictEqual(shown, ideas(['Tag channel', ...FIVE_MOMENTS]).slice(4), 'the concept moments a page joining at payment 1 plays');
});

test('a page that opens after a run shows it finished at once, never running', async () => {
  const page = await open(DEFAULT_RUN, { pausing: true, joining: true });
  join(page, DEFAULT_RUN, DEFAULT_RUN.events.length);
  failOn(page.errors, 'on the replay');
  finished(page);
  assert.ok(page.doc.getElementById('nextBtn').disabled, 'a gate held after a finished run’s replay');
  assert.ok(page.doc.getElementById('moment').hidden, 'a concept moment showed after a finished run’s replay');
});

test('a page that joins a walkthrough at a gate just watches: it shows no step or action gate and sends no /release', async () => {
  const at = WALKTHROUGH.events.findIndex(e => e.kind === 'action' && e.step === 'fanout_1') + 1;
  assert.ok(at > 0, 'the walkthrough has no gate in payment 1');
  const page = await open(WALKTHROUGH, { walk: true, pausing: true, status: 'walkthrough', joining: true });
  const card = page.doc.getElementById('moment');
  join(page, WALKTHROUGH, at);
  await tick();
  failOn(page.errors, 'on the replay');
  joined(page, WALKTHROUGH, at);
  // With pausing on, only its concept moments hold; their own NEXT releases each.
  feed(page, WALKTHROUGH.events.slice(at), at);
  const kickers = [];
  for (let i = 0; i < 20; i++) {
    await playOut(page);
    if (card.hidden) break;
    kickers.push(card.querySelector('.kicker').textContent);
    card.querySelector('#momentNext').click();
  }
  failOn(page.errors, 'while watching the walkthrough');
  finished(page);
  assert.strictEqual(page.requests.release, 0, 'a joined page sent /release');
  assert.deepStrictEqual(kickers, ideas(FIVE_MOMENTS).slice(3), 'the concept moments a page joining at payment 1’s gate plays');
});

test('a page that started a walkthrough still drives it after /events reconnects, skipping the replay of the run it shows', async () => {
  const page = await open(WALKTHROUGH, { walk: true });
  const $ = id => page.doc.getElementById(id);
  await tick();
  $('walkBtn').click();
  await tick();
  const at = WALKTHROUGH.events.findIndex(e => e.kind === 'action') + 1;
  feed(page, WALKTHROUGH.events.slice(0, at));
  await playOut(page);
  assert.ok(!$('nextBtn').disabled, 'no gate at the walkthrough’s first action');
  const shown = $('steps').innerHTML;
  // A reconnect: the service lines are cleared and replayed, then the run so far.
  page.source.onopen();
  join(page, WALKTHROUGH, at);
  await playOut(page);
  failOn(page.errors, 'on the reconnect');
  assert.strictEqual($('steps').innerHTML, shown, 'the reconnect’s replay redrew the stepper');
  assert.ok(!$('nextBtn').disabled, 'the gate went with the reconnect');
  $('nextBtn').click();
  await tick();
  assert.strictEqual(page.requests.release, 1, 'Next sent no /release after the reconnect');
});

// No run fills a depth-16 tree, so the fixtures never show one past its
// first tree, nor a tree past STRIP_SLOTS leaves. This feeds the hop detail
// panel a snapshot of such a vault, then two batches as a run's hops would.
test('the hop detail panel shows a vault past its first tree: its full trees, the tree a batch started, and the leaf strip up to its last leaf', async () => {
  const page = await open(DEFAULT_RUN);
  const { win, doc, errors } = page;
  const word = n => '0x' + n.toString(16).padStart(64, '0');
  const leaves = n => Array.from({ length: n }, (_, i) => ({ index: i, commitment: word(0x1000 + i) }));
  // The page's own hopPanel (a const of its script), as /events would drive it.
  const panel = (method, arg) => win.eval(`hopPanel.${method}(${JSON.stringify(arg)})`);
  const lands = d => ({ step: 'fanout_1', label: 'payment', from: 'relayer', to: d.vault, hopDetail: [{ kind: 'leavesIn', tx: word(d.tree), ...d }] });
  const html = () => doc.getElementById('hopPanel').innerHTML;
  const front = () => doc.querySelector('#hopPanel .vcard.front');
  const cells = () => [...front().querySelectorAll('.strip i')];

  // Tree 0 is full; tree 1 holds 300 leaves, more than a strip draws.
  panel('snapshot', [
    { vault: 'Erc20CoinVault', tree: 1, leafCount: 300, root: word(0xa1), leaves: leaves(300), fullTrees: [{ tree: 0, leafCount: 65535, root: word(0xa0) }] },
    { vault: 'UsdrCoinVault', tree: 0, leafCount: 2, root: word(0xb0), leaves: leaves(2), fullTrees: [] },
  ]);
  panel('shown', lands({ vault: 'Erc20CoinVault', tree: 1, rootBefore: word(0xa1), rootAfter: word(0xa2), leaves: [{ index: 300, commitment: word(0x2000), owner: 'Ana' }] }));
  failOn(errors, 'landing a leaf in tree 1');
  const head = front().querySelector('.vhead').textContent;
  assert.match(head, /tree 1/, 'the vault head names its current tree');
  assert.match(head, /301 \/ 65,536/, 'the vault head counts tree 1’s leaves');
  assert.match(head, /tree 0 · full/, 'the vault head lists tree 0 as full');
  assert.doesNotMatch(html(), /started/, 'a batch that starts no tree is shown starting one');
  // 256 slots, a row of 64 at a time, ending with the row of leaf #300.
  const strip = cells();
  assert.strictEqual(strip.length, 256, 'the leaf strip’s slots');
  assert.match(strip[0].title, /^leaf #64 /, 'the strip’s first slot');
  assert.match(strip[255].title, /^leaf #319 · empty/, 'the strip’s last slot');
  assert.ok(strip[300 - 64].classList.contains('hot'), 'leaf #300, this hop’s, is not marked');
  assert.ok(strip[299 - 64].classList.contains('before'), 'leaf #299, from before this run, is not marked');

  // The next batch would fill tree 1, so it starts tree 2.
  panel('shown', lands({ vault: 'Erc20CoinVault', tree: 2, treeStarted: true, rootBefore: word(0xe0), rootAfter: word(0xa3), leaves: [{ index: 0, commitment: word(0x2001), owner: 'Ana' }] }));
  failOn(errors, 'landing a batch that starts tree 2');
  const started = front().querySelector('.vhead').textContent;
  assert.match(started, /tree 2/, 'the vault head names the tree the batch started');
  assert.match(started, /1 \/ 65,536/, 'the vault head counts tree 2’s leaves');
  assert.match(started, /tree 0 · full.*tree 1 · full/, 'the vault head lists trees 0 and 1 as full');
  assert.match(front().querySelector('.roots').textContent, /· tree 2 started/, 'the roots line does not say tree 2 started');
  assert.match(doc.querySelector('#hopValues').textContent, /tree 2 started: the batch would have filled tree 1/, 'the real values do not say why tree 2 started');
  assert.match(cells()[0].title, /^leaf #0 /, 'a new tree’s strip starts at its first slot');
});
