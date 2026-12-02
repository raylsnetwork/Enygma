# Off-chain tag channels are flagged, not blocked

A channel payment proves its tag comes from a shared secret whose channel fingerprint is in the on-chain set (paper §3, §6.1; #545). Nothing proves a channel fingerprint comes from a published tag channel setup, so two colluding users can agree a secret off chain, publish its channel fingerprint and pay over it. We accept that, as the paper does: the auditor, who opens every published setup, can match every honest channel fingerprint, so one it cannot match is an orphan. A channel payment whose tag the auditor cannot match is then provably over some orphan channel, though the auditor cannot say which, or who the parties are.

## Considered Options

- **Prove the setup**: have the channel fingerprint's publication prove, in a circuit, that its secret decapsulates from a published `c₁`. Rejected: ML-KEM in a circuit is the cost the paper's design avoids, and in a regulated deployment an orphan is already a red flag.

## Consequences

The auditor's view must list orphan channel fingerprints and the channel payments whose tags it cannot match. A channel payment hides which channel fingerprint it uses (a Merkle path, not a public input), so the auditor learns a payment's channel by matching its tag, not from the proof.
