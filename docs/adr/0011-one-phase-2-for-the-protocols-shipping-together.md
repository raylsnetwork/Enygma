# One Phase 2 sets up the keys of every protocol shipping together

Amends ADR 0004 where it runs Phase 2 once per protocol, one ceremony after another.

With the SRS imported ([ADR 0010](0010-the-srs-is-imported-from-hermezs-powers-of-tau.md)), Phase 2 is all the ceremony runs. Run once per protocol, it would ask a participant to come back for each, and a participant who came for one protocol would add nothing to another's keys. The organizers want a participant to run the program once.

- **One Phase 2, `enygma`, covers the circuits of retail and institutional payments**, `enygma_retail_payments` and `enygma_payments`, the protocols shipping first. A contribution updates every circuit's state at once, so one contribution counts for both protocols' keys. DvP and DvP Auctions ship later: each gets a Phase 2 then, under a name of its own, from the same SRS (2^18 holds their largest circuit, AuctionBatch, at 159,468 constraints). DvP's server loads retail's `PrivateMint` and Payment-family keys, which this Phase 2 makes; its own circuits wait for it.
- **`-r1cs` takes a directory of protocols' directories**, each named for its protocol and as its `export_r1cs` writes it, `keys.json` included: the layout is the manifest. Circuits are named `<protocol>.<Circuit>` and sorted together (a `-circuits` list names them so); a protocol's name holds no `.`, so no two circuits share one. The seal writes each protocol's keys in `<keys>/<protocol>/`, at the paths its `keys.json` gives, and `ceremony-seal.json`, naming each circuit's protocol, at the root and in each protocol's folder: the same bytes, so the folder is what its server installs. A directory of one protocol's circuits is taken as before.
- **A constraint system two protocols export is refused**: it would be sealed twice, with keys of its own each time. DvP's export leaves out retail's circuits, whose keys its server loads from retail's.
- **A directory of circuits inside one of circuits is refused**, beside protocols' directories or within one: listed as one protocol's, it would leave the other out. A link to a directory counts as one, so no protocol is left out as a file.
- **`verify-keys -protocol P`** checks P's installed keys, with the seal's record beside them, against P's fresh export, and no other protocol's. A seal of one protocol's circuits takes no `-protocol`, as before. `enygma_payments/run_scripts/verify_production_keys.sh` passes `-ceremony enygma -protocol enygma_payments`.
- **The coordinator's status names the protocols** (`protocols`), and its page tells participants their one contribution makes the keys of each.

## Considered Options

- **A Phase 2 per protocol** (ADR 0004). Rejected: participants would run the program once per protocol.
- **One Phase 2 for all four protocols.** Rejected for now: DvP and DvP Auctions ship later, and a change to their circuits before then would rerun the Phase 2 of the two that ship first; AuctionBatch alone would also double a contribution's work, at 2^18.
- **A manifest file naming each protocol's directory.** Rejected: one more file to keep in step with the directories, which say the same.
- **Taking a circuit two protocols export, once.** Rejected: which protocol's key paths it gets would be a guess; each circuit is one protocol's, whose export alone gives it.

## Consequences

- **A circuit change in either protocol after the Phase 2 opens reruns it for both**: their keys come from one chain, sealed together.
- **A contribution covers every circuit of both**, so it takes longer and its state is larger than one protocol's: `enygma_payments` alone is a 37 MB state, retail's a few, and both 40 MB. Measured on the real exports and Hermez's import, on a 10-core laptop: a contribution takes 11 s (55 s on one core), a check 3.6 s, and `phase2-new` 19 minutes; the coordinator's turn length must fit the download, the contribution and the upload.
- **Participants in DvP's and DvP Auctions' Phase 2 run the program again**, when those ship.
- **The state format is unchanged**: a circuit's name, `<protocol>.<Circuit>`, fits the names it already took.
