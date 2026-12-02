// SPDX-License-Identifier: SSPL-1.0
pragma solidity ^0.8.24;

// UserRegistry stores each user's spend public key and ML-KEM view public key
// fully on-chain so any sender can retrieve them without scanning event logs.
//
// Sybil Attack Protection (paper §6.2):
// The owner sets registrationFee > 0 to require a stake per account.
// This makes flooding the system economically costly — an attacker must pay
// registrationFee per fake identity. The default is 0 (free registration).
//
// Attestation of the audit ciphertexts:
// The payment circuits have no auditor output, so the audit ciphertexts a user
// publishes here (the escrow of their view key) are the auditor's only way to
// read their notes. The registry cannot check them itself: it would have to
// open them. So register takes a registration only with the auditor's EIP-712
// signature over it (see ESCROW_ATTESTATION_TYPEHASH), which the auditor gives
// after it has opened the audit ciphertexts and found the seed of the view key
// being registered. The registry checks the signature, not the ciphertexts: it
// trusts whoever holds auditorSigner to have opened them.
//
// Gas note: pkView is 1184 bytes (ML-KEM-768 encapsulation key).
// Storing it on-chain costs ~900k gas on first write. This is intentional —
// registration is a one-time operation per user.
contract UserRegistry {

    struct UserKeys {
        bool    registered;    // VULN-8 fix: explicit flag instead of pkSpend != 0 sentinel
        address attester;      // auditor signer whose attestation the registry holds for this user; zero if none
        uint256 pkSpend;       // Poseidon(sk_spend) — used to build output commitments
        bytes   pkView;        // ML-KEM-768 encapsulation key (exactly 1184 bytes)
        bytes   mlKemAuditCt;  // ML-KEM-768 capsule encrypting ss for the auditor (exactly 1088 bytes)
        bytes   aesAuditCt;    // AES-256-GCM ciphertext of sk_view seed, keyed by HKDF(ss) (exactly 92 bytes)
    }

    mapping(address => UserKeys) private _keys;
    mapping(address => uint32)   private _userIndex; // 0-based index in _userList
    address[]                    private _userList;  // ordered by registration

    // _pkSpendOwner maps each registered pkSpend to the address that holds it.
    // Senders look recipients up by pkSpend, so a second address registering
    // the same one could be found in the first's place.
    mapping(uint256 => address)  private _pkSpendOwner;

    // SNARK_SCALAR_FIELD is the BN254 scalar field modulus. pkSpend is a
    // Poseidon output, so a value at or above it is a key no circuit can use.
    uint256 private constant SNARK_SCALAR_FIELD =
        21888242871839275222246405745257275088548364400416034343698204186575808495617;

    // ── Attestation (EIP-712) ──────────────────────────────────────────────────

    // The auditor signs this struct for one registration. Each bytes field
    // enters the struct hash as its keccak256, as EIP-712 encodes bytes, so a
    // standard typed-data signer produces the same digest. The domain carries
    // the chain id and this registry's address, so an attestation is valid on
    // one deployment only.
    bytes32 public constant ESCROW_ATTESTATION_TYPEHASH = keccak256(
        "EscrowAttestation(address user,uint256 pkSpend,bytes pkView,bytes mlKemAuditCt,bytes aesAuditCt)"
    );
    bytes32 private constant DOMAIN_TYPEHASH = keccak256(
        "EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)"
    );
    bytes32 private constant NAME_HASH    = keccak256("Enygma UserRegistry");
    bytes32 private constant VERSION_HASH = keccak256("1");

    // secp256k1n / 2: a signature with a larger s is the malleable twin of one
    // at or below it.
    uint256 private constant SECP256K1_HALF_N =
        0x7FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF5D576E7357A4501DDFE92F46681B20A0;

    // auditorSigner is the key the auditor signs attestations with.
    address public auditorSigner;

    // importOpen lets the owner copy registrations from an earlier registry
    // (see importUser) until closeImport ends it for good.
    bool public importOpen = true;

    // ── Sybil protection ───────────────────────────────────────────────────────
    address private _owner;

    // registrationFee is the ETH amount required per registration.
    // Default: 0 (free). Owner sets this to deter Sybil attacks.
    uint256 public registrationFee;

    // ── Events ─────────────────────────────────────────────────────────────────
    event UserRegistered(address indexed user, uint256 pkSpend, bytes pkView, bytes mlKemAuditCt, bytes aesAuditCt);
    event UserAttested(address indexed user, address indexed attester);
    event AuditorSignerUpdated(address indexed oldSigner, address indexed newSigner);
    event ImportClosed();
    event RegistrationFeeUpdated(uint256 oldFee, uint256 newFee);
    event FeesWithdrawn(address indexed to, uint256 amount);

    // ── Errors ─────────────────────────────────────────────────────────────────
    error AlreadyRegistered(address user);
    error NotRegistered(address user);
    error IndexOutOfRange(uint256 index, uint256 length);
    error InvalidPkViewLength(uint256 got);             // pkView must be 1184 bytes
    error InvalidMlKemAuditCtLength(uint256 got);       // mlKemAuditCt must be 1088 bytes
    error InvalidAesAuditCtLength(uint256 got);         // aesAuditCt must be 92 bytes
    error PkSpendOutOfField(uint256 pkSpend);           // pkSpend must be below SNARK_SCALAR_FIELD
    error PkSpendTaken(uint256 pkSpend, address holder);
    error InvalidAttestation();
    error ZeroAuditorSigner();
    error ImportIsClosed();
    error InsufficientFee(uint256 required, uint256 provided);
    error NotOwner();
    error WithdrawFailed();

    modifier onlyOwner() {
        if (msg.sender != _owner) revert NotOwner();
        _;
    }

    // The registry always has an auditor signer: register can never take a
    // registration nobody attested.
    constructor(address auditorSigner_) {
        if (auditorSigner_ == address(0)) revert ZeroAuditorSigner();
        _owner = msg.sender;
        auditorSigner = auditorSigner_;
        emit AuditorSignerUpdated(address(0), auditorSigner_);
    }

    // ── Registration ───────────────────────────────────────────────────────────

    // register publishes the caller's spend key, view key, and audit ciphertexts on-chain.
    // mlKemAuditCt is the ML-KEM-768 capsule produced by encapsulate(pk_auditor).
    // aesAuditCt   is the AES-256-GCM encryption of sk_view, keyed by HKDF(ss), with
    //              mlKemAuditCt as AEAD associated data — binding the two ciphertexts.
    // attestation  is auditorSigner's 65-byte signature (r, s, v) over the
    //              EscrowAttestation of (msg.sender, pkSpend, pkView, mlKemAuditCt,
    //              aesAuditCt): the auditor's word that the audit ciphertexts open
    //              to the seed of this pkView. It names the caller, so no other
    //              address can register with it.
    // Requires msg.value >= registrationFee (Sybil protection when fee > 0).
    // Each address can only register once, and each pkSpend belongs to one address.
    function register(
        uint256        pkSpend,
        bytes calldata pkView,
        bytes calldata mlKemAuditCt,
        bytes calldata aesAuditCt,
        bytes calldata attestation
    ) external payable {
        if (msg.value < registrationFee)
            revert InsufficientFee(registrationFee, msg.value);
        if (_keys[msg.sender].registered)
            revert AlreadyRegistered(msg.sender);
        _checkShape(pkSpend, pkView, mlKemAuditCt, aesAuditCt);
        bytes32 digest = attestationDigest(msg.sender, pkSpend, pkView, mlKemAuditCt, aesAuditCt);
        if (_recover(digest, attestation) != auditorSigner)
            revert InvalidAttestation();
        _store(msg.sender, auditorSigner, pkSpend, pkView, mlKemAuditCt, aesAuditCt);
    }

    // attest records auditorSigner's attestation of a registered user: of a
    // registration the owner imported, or of one attested by an auditor signer
    // since replaced. Anyone may submit it: the signature is the auditor's,
    // over the registration as stored.
    function attest(address user, bytes calldata attestation) external {
        UserKeys storage k = _keys[user];
        if (!k.registered) revert NotRegistered(user);
        bytes32 digest = attestationDigest(user, k.pkSpend, k.pkView, k.mlKemAuditCt, k.aesAuditCt);
        if (_recover(digest, attestation) != auditorSigner)
            revert InvalidAttestation();
        k.attester = auditorSigner;
        emit UserAttested(user, auditorSigner);
    }

    // importUser copies one registration from an earlier registry, so that
    // moving to this one does not make its users register again. The
    // registration is stored with no attester (attesterOf returns zero) until
    // the auditor attests it through attest. Only the owner, only while
    // importOpen, and under register's checks of sizes and pkSpend.
    function importUser(
        address        user,
        uint256        pkSpend,
        bytes calldata pkView,
        bytes calldata mlKemAuditCt,
        bytes calldata aesAuditCt
    ) external onlyOwner {
        if (!importOpen) revert ImportIsClosed();
        if (_keys[user].registered)
            revert AlreadyRegistered(user);
        _checkShape(pkSpend, pkView, mlKemAuditCt, aesAuditCt);
        _store(user, address(0), pkSpend, pkView, mlKemAuditCt, aesAuditCt);
    }

    // attestationDigest is the EIP-712 digest auditorSigner signs for a registration.
    function attestationDigest(
        address      user,
        uint256      pkSpend,
        bytes memory pkView,
        bytes memory mlKemAuditCt,
        bytes memory aesAuditCt
    ) public view returns (bytes32) {
        bytes32 structHash = keccak256(abi.encode(
            ESCROW_ATTESTATION_TYPEHASH,
            user,
            pkSpend,
            keccak256(pkView),
            keccak256(mlKemAuditCt),
            keccak256(aesAuditCt)
        ));
        return keccak256(abi.encodePacked("\x19\x01", domainSeparator(), structHash));
    }

    // domainSeparator is the attestations' EIP-712 domain: this registry on
    // this chain. It is computed on every call, so it follows block.chainid
    // through a fork.
    function domainSeparator() public view returns (bytes32) {
        return keccak256(abi.encode(DOMAIN_TYPEHASH, NAME_HASH, VERSION_HASH, block.chainid, address(this)));
    }

    // _checkShape checks the sizes of the view key and the audit ciphertexts,
    // and that pkSpend is a field element no address has registered.
    function _checkShape(
        uint256        pkSpend,
        bytes calldata pkView,
        bytes calldata mlKemAuditCt,
        bytes calldata aesAuditCt
    ) private view {
        if (pkView.length != 1184)
            revert InvalidPkViewLength(pkView.length);
        if (mlKemAuditCt.length != 1088)
            revert InvalidMlKemAuditCtLength(mlKemAuditCt.length);
        if (aesAuditCt.length != 92)
            revert InvalidAesAuditCtLength(aesAuditCt.length);
        if (pkSpend >= SNARK_SCALAR_FIELD)
            revert PkSpendOutOfField(pkSpend);
        address holder = _pkSpendOwner[pkSpend];
        if (holder != address(0))
            revert PkSpendTaken(pkSpend, holder);
    }

    // _store adds user's registration, attested by attester (zero for none).
    function _store(
        address        user,
        address        attester,
        uint256        pkSpend,
        bytes calldata pkView,
        bytes calldata mlKemAuditCt,
        bytes calldata aesAuditCt
    ) private {
        _userIndex[user] = uint32(_userList.length);
        _userList.push(user);
        _pkSpendOwner[pkSpend] = user;
        _keys[user] = UserKeys({
            registered:   true,
            attester:     attester,
            pkSpend:      pkSpend,
            pkView:       pkView,
            mlKemAuditCt: mlKemAuditCt,
            aesAuditCt:   aesAuditCt
        });
        emit UserRegistered(user, pkSpend, pkView, mlKemAuditCt, aesAuditCt);
        if (attester != address(0)) emit UserAttested(user, attester);
    }

    // _recover returns the signer of digest by sig, 65 bytes of r, s and v,
    // with v 27 or 28, or the bare recovery id 0 or 1. It returns address(0)
    // for a signature of another length or with a high s, as ecrecover does
    // for any other v and for an r or s that is no signature's.
    // auditorSigner is never zero, so such a signature matches nobody.
    function _recover(bytes32 digest, bytes calldata sig) private pure returns (address) {
        if (sig.length != 65) return address(0);
        bytes32 r = bytes32(sig[0:32]);
        bytes32 s = bytes32(sig[32:64]);
        uint8   v = uint8(sig[64]);
        if (v < 27) v += 27;
        if (uint256(s) > SECP256K1_HALF_N) return address(0);
        return ecrecover(digest, v, r, s);
    }

    // ── Key lookups ────────────────────────────────────────────────────────────

    // getKeys returns the spend and view public keys for a registered address.
    function getKeys(address user) external view returns (uint256 pkSpend, bytes memory pkView) {
        UserKeys storage k = _keys[user];
        if (!k.registered) revert NotRegistered(user);
        return (k.pkSpend, k.pkView);
    }

    // getAuditCiphertexts returns the audit ciphertext pair for a registered address.
    // The auditor calls this to recover the user's sk_view:
    //   ss      = decapsulate(sk_auditor, mlKemAuditCt)
    //   enc_key = HKDF(ss, "enygma-audit-view-key-v1")
    //   sk_view = AES-256-GCM-decrypt(enc_key, aesAuditCt, AAD=mlKemAuditCt)
    function getAuditCiphertexts(address user)
        external
        view
        returns (bytes memory mlKemAuditCt, bytes memory aesAuditCt)
    {
        UserKeys storage k = _keys[user];
        if (!k.registered) revert NotRegistered(user);
        return (k.mlKemAuditCt, k.aesAuditCt);
    }

    // attesterOf returns the auditor signer whose attestation the registry
    // holds for a user: auditorSigner as it was when the user registered or
    // was last attested, or address(0) for an imported registration no auditor
    // has attested. It equals auditorSigner only if today's signer attested.
    function attesterOf(address user) external view returns (address) {
        UserKeys storage k = _keys[user];
        if (!k.registered) revert NotRegistered(user);
        return k.attester;
    }

    // userOfPkSpend returns the address that registered pkSpend, or address(0).
    function userOfPkSpend(uint256 pkSpend) external view returns (address) {
        return _pkSpendOwner[pkSpend];
    }

    // isRegistered returns true if the registry holds a registration for the address.
    function isRegistered(address user) external view returns (bool) {
        return _keys[user].registered;
    }

    // getUserCount returns the total number of registered users.
    function getUserCount() external view returns (uint256) {
        return _userList.length;
    }

    // getUserAt returns the address at position index in registration order.
    function getUserAt(uint256 index) external view returns (address) {
        if (index >= _userList.length) revert IndexOutOfRange(index, _userList.length);
        return _userList[index];
    }

    // getUserIndex returns the 0-based registration index for a registered user.
    function getUserIndex(address user) external view returns (uint32) {
        if (!_keys[user].registered) revert NotRegistered(user);
        return _userIndex[user];
    }

    // getAllUsers returns all registered addresses in registration order.
    // Use only off-chain — gas cost grows with the number of registered users.
    function getAllUsers() external view returns (address[] memory) {
        return _userList;
    }

    // ── Auditor and import admin ───────────────────────────────────────────────

    // setAuditorSigner replaces the key attestations must come from. A user
    // attested by an earlier key keeps that attester (see attesterOf).
    function setAuditorSigner(address signer) external onlyOwner {
        if (signer == address(0)) revert ZeroAuditorSigner();
        emit AuditorSignerUpdated(auditorSigner, signer);
        auditorSigner = signer;
    }

    // closeImport ends importUser for good: from then on the registry holds a
    // new user only through register, from the user's own address.
    function closeImport() external onlyOwner {
        importOpen = false;
        emit ImportClosed();
    }

    // ── Sybil protection admin ─────────────────────────────────────────────────

    // setRegistrationFee sets the ETH fee required per registration.
    // Set to 0 to allow free registration (default).
    // Set to > 0 to make Sybil attacks economically costly.
    function setRegistrationFee(uint256 fee) external onlyOwner {
        uint256 old = registrationFee;
        registrationFee = fee;
        emit RegistrationFeeUpdated(old, fee);
    }

    // withdrawFees transfers all collected registration fees to the owner.
    function withdrawFees() external onlyOwner {
        uint256 balance = address(this).balance;
        (bool ok,) = _owner.call{value: balance}("");
        if (!ok) revert WithdrawFailed();
        emit FeesWithdrawn(_owner, balance);
    }

    // owner returns the contract owner address.
    function owner() external view returns (address) {
        return _owner;
    }
}
