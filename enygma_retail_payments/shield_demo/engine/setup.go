package engine

import (
	"context"
	"encoding/hex"
	"fmt"
	"math/big"
	"strings"

	tags "github.com/raylsnetwork/enygma_retail_payments/private_tags/src"
	rpcore "github.com/raylsnetwork/enygma_retail_payments/src/core"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

// gasFunding is the ETH each new account gets for its public steps, in wei.
var gasFunding = new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)

// gasFundingETH is gasFunding in ETH, for display.
var gasFundingETH = new(big.Int).Div(gasFunding, big.NewInt(1e18))

func (e *Engine) checkPrereqs(ctx context.Context, s *step) error {
	if err := e.connect(ctx, s); err != nil {
		return err
	}
	s.done("Chain, gnark server and relayer are running")
	return nil
}

// connect checks the services are up, connects to the chain and the
// relayer, and reads the deployment and the vaults' trees. It only reads.
func (e *Engine) connect(ctx context.Context, s *step) error {
	if missing := Unreachable(e.cfg); len(missing) > 0 {
		return fmt.Errorf("services not reachable: %s", strings.Join(missing, ", "))
	}
	s.log("", "✓ chain · gnark server · relayer are reachable")

	c, err := dialChain(e.cfg)
	if err != nil {
		return err
	}
	e.chain = c

	info, err := e.relayer.info(ctx)
	if err != nil {
		return err
	}
	if info.RelayerAddr == "" {
		return fmt.Errorf("relayer /relay/info returned no relayer address")
	}
	c.relayerAddr = common.HexToAddress(info.RelayerAddr)
	c.channelRegistryAddr = common.HexToAddress(info.TagChannelRegistryAddr)
	if e.opts.Tags && c.channelRegistryAddr == (common.Address{}) {
		return fmt.Errorf("the relayer has no tag channel registry (set RELAYER_TAG_CHANNEL_REGISTRY_ADDR), needed with tags on")
	}
	// The relayer takes USDr fees only if it publishes a fee spend key; the
	// fan-out's USDr-fee route checks for it.
	e.relayerFeePk = nil
	if pk, ok := new(big.Int).SetString(info.FeeSpendPubKey, 10); ok {
		e.relayerFeePk = pk
	}
	if e.usdrFixedFee, err = c.usdrFixedFee(); err != nil {
		return err
	}
	if e.startBlock, err = c.client.BlockNumber(ctx); err != nil {
		return err
	}
	e.startBlock++
	e.startChannel = 0
	if c.channelRegistryAddr != (common.Address{}) {
		if e.startChannel, err = tags.GetChannelCount(c.client, c.channelRegistryAddr); err != nil {
			return err
		}
	}

	// The tree view starts from the vaults' trees as earlier runs left them.
	if err := e.publishTrees(ctx, s); err != nil {
		return err
	}
	s.proto("relayerAddr", c.relayerAddr.Hex())
	s.proto("dvpAddr", c.dvpAddr.Hex())
	s.proto("vaultAddr", c.vaultAddr.Hex())
	s.proto("erc20Addr", c.erc20Addr.Hex())
	s.proto("registryAddr", c.registryAddr.Hex())
	s.proto("usdrVaultAddr", c.usdrVaultAddr.Hex())
	s.proto("usdrFixedFee", e.usdrFixedFee.String()+" USDr")
	s.log("chain", "EnygmaDvp:      %s", c.dvpAddr.Hex())
	s.log("chain", "Erc20CoinVault: %s", c.vaultAddr.Hex())
	s.log("chain", "UserRegistry:   %s", c.registryAddr.Hex())
	s.log("chain", "UsdrCoinVault:  %s  (fixed fee %s USDr)", c.usdrVaultAddr.Hex(), e.usdrFixedFee)
	s.log("chain", "relayer:        %s", c.relayerAddr.Hex())
	if e.opts.Tags {
		s.proto("tagChannelAddr", c.channelRegistryAddr.Hex())
		s.log("chain", "TagChannelReg.: %s", c.channelRegistryAddr.Hex())
	}
	return nil
}

func (e *Engine) generateKeys(ctx context.Context, s *step) error {
	if err := s.await(ctx, "auditor", "Auditor"); err != nil {
		return err
	}
	auditor, err := rpcore.NewAuditorKeyPair()
	if err != nil {
		return err
	}
	e.auditor = auditor
	s.proto("auditorPk", "0x"+hex.EncodeToString(auditor.EncapsKey))
	s.log("key", "auditor ML-KEM-768 ek: 0x%s…", hex.EncodeToString(auditor.EncapsKey)[:16])
	if s.gated {
		// A walkthrough's click shows the key it made.
		s.hop(NodeAuditor, NodeAuditor, "auditor key", fmt.Sprintf("ML-KEM-768 key pair; users seal their view keys to its %d-byte public key", len(auditor.EncapsKey)),
			mlKemKeyDetail("Auditor", "auditor key", auditor.EncapsKey, auditor.DecapsKey.Bytes()))
	}

	funder, err := crypto.HexToECDSA(e.cfg.FunderKeyHex)
	if err != nil {
		return fmt.Errorf("parse funder key: %w", err)
	}
	e.actors = nil
	fund := func(a *Actor) error {
		receipt, err := e.chain.fund(ctx, e.cfg.FunderKeyHex, gasFunding, a.Address)
		if err != nil {
			return err
		}
		s.hop(NodeFunder, ActorNode(a.ID), "fund gas", fmt.Sprintf("%s ETH to %s's fresh signing account", gasFundingETH, a.Name), e.chain.receipt(receipt))
		return nil
	}
	newActor := func(name string, role Role, keyHex string, addr common.Address) error {
		if err := s.await(ctx, "keys", name); err != nil {
			return err
		}
		spend, err := rpcore.NewSpendKeyPair()
		if err != nil {
			return err
		}
		view, err := rpcore.NewViewKeyPair()
		if err != nil {
			return err
		}
		a := &Actor{ID: len(e.actors), Name: name, Role: role, Address: addr, Spend: spend, View: view, keyHex: keyHex}
		e.actors = append(e.actors, a)
		node := ActorNode(a.ID)
		s.hop(node, node, "spend key", "Poseidon key pair; pk_spend goes into every note paid to "+name,
			HopDetail{Kind: DetailKey, Key: &KeyPair{Owner: name, Name: "spend key", Scheme: "Poseidon",
				Public: fieldHex(spend.PublicKey), Private: shortSecret(fieldHex(spend.PrivateKey))}})
		s.hop(node, node, "view key", fmt.Sprintf("ML-KEM-768 key pair; %d-byte pk_view, senders encrypt notes to it", len(view.EncapsKey)),
			mlKemKeyDetail(name, "view key", view.EncapsKey, view.DecapsKey.Bytes()))
		s.actor(a, "name", name)
		s.actor(a, "role", string(role))
		s.actor(a, "ethAddr", addr.Hex())
		s.actor(a, "pkSpend", "0x"+spend.PublicKey.Text(16))
		s.actor(a, "pkView", "0x"+hex.EncodeToString(view.EncapsKey))
		s.log("key", "%-7s pk_spend 0x%s…  ML-KEM ek 0x%s…", name,
			spend.PublicKey.Text(16)[:12], hex.EncodeToString(view.EncapsKey)[:12])
		return nil
	}
	if err := newActor("Issuer", Issuer, e.cfg.FunderKeyHex, crypto.PubkeyToAddress(funder.PublicKey)); err != nil {
		return err
	}
	names := append([]string{"Sender"}, participantNames[:]...)
	for i, name := range names {
		role := Participant
		if i == 0 {
			role = Sender
		}
		keyHex, addr, err := newAccount()
		if err != nil {
			return err
		}
		if err := newActor(name, role, keyHex, addr); err != nil {
			return err
		}
		// A walkthrough funds each account with its keys, in the same click.
		if s.gated {
			if err := fund(e.actors[len(e.actors)-1]); err != nil {
				return err
			}
		}
	}

	// Each run's accounts are fresh, so the funder pays for their gas; that
	// is what lets the demo run again on the same node.
	if !s.gated {
		for _, a := range e.registrable() {
			if err := fund(a); err != nil {
				return err
			}
		}
	}
	s.log("chain", "funded %d new accounts with %s ETH of gas each", len(e.registrable()), gasFundingETH)
	s.done("BabyJubJub spend keys and ML-KEM-768 view keys for the issuer, the sender and %d participants", K)
	return nil
}

// register publishes the sender's and each participant's keys in the
// UserRegistry, with their view key encrypted to the auditor and the
// auditor's attestation of the registration.
func (e *Engine) register(ctx context.Context, s *step) error {
	for i, a := range e.registrable() {
		if err := s.await(ctx, "register", a.Name); err != nil {
			return err
		}
		// The UserRegistry takes a registration only with its auditor
		// signer's attestation, and each run makes an auditor of its own. So
		// before the run's first registration the registry's owner (the
		// funder, on the demo's stack) makes this auditor's signing address
		// the registry's auditor signer.
		if i == 0 {
			sent, err := e.chain.useAuditorSigner(e.auditor.Signer, e.cfg.FunderKeyHex)
			if err != nil {
				return err
			}
			if sent {
				s.log("chain", "UserRegistry.setAuditorSigner(%s) — the registry now takes the registrations this run's auditor attests", e.auditor.Signer.Hex())
			}
		}
		mlKemCt, aesCt, err := rpcore.EncryptViewKeyForAuditor(e.auditor.EncapsKey, a.View.DecapsKey)
		if err != nil {
			return fmt.Errorf("%s: encrypt view key for auditor: %w", a.Name, err)
		}
		node := ActorNode(a.ID)
		s.hop(node, node, "audit ciphertexts", fmt.Sprintf("%d-byte ML-KEM capsule to the auditor + %d-byte AES-GCM encryption of the view key's seed", len(mlKemCt), len(aesCt)))
		// The auditor signs once it has opened the audit ciphertexts to the
		// view key a.Name registers.
		attestation, err := rpcore.AttestEscrow(e.auditor, e.chain.chainID, e.chain.registryAddr,
			a.Address, a.Spend.PublicKey, a.View.EncapsKey, mlKemCt, aesCt)
		if err != nil {
			return fmt.Errorf("%s: %w", a.Name, err)
		}
		auth, err := e.chain.auth(a.keyHex)
		if err != nil {
			return err
		}
		if err := rpcore.Register(e.chain.client, auth, e.chain.registryAddr,
			a.Spend.PublicKey, a.View.EncapsKey, mlKemCt, aesCt, attestation); err != nil {
			s.hopFailed(node, NodeUserRegistry, "register", err)
			return fmt.Errorf("%s: %w", a.Name, err)
		}
		receipt, err := e.chain.registration(ctx, a.Address)
		if err != nil {
			return fmt.Errorf("%s: %w", a.Name, err)
		}
		details := []HopDetail{{Kind: DetailRegistration, Registration: &Registration{Owner: a.Name, SpendPk: fieldHex(a.Spend.PublicKey),
			ViewPk: bytesHex(a.View.EncapsKey), Audit: auditCiphertexts(mlKemCt, aesCt), Attestation: bytesHex(attestation)}}}
		// The Sender's registration carries the spend key card: a
		// walkthrough's checked against the pk_spend the UserRegistry now
		// holds, a full run's by name only. Its keygen hop comes before
		// the registry holds the key, and a hop's details are fixed when it
		// plays.
		if a.Role == Sender {
			d := formulaNamed(FormulaSpendKey, NodeUserRegistry, 0)
			if s.gated {
				if d, err = e.chain.spendKeyFormula(a); err != nil {
					return err
				}
			}
			details = append(details, d)
		}
		s.hop(node, NodeUserRegistry, "register", fmt.Sprintf("mined, %d gas: most of it stores the %d-byte view key on chain", receipt.GasUsed, len(a.View.EncapsKey)),
			append(details, e.chain.receipt(receipt))...)
		s.actor(a, "status", "Registered")
		s.log("chain", "UserRegistry.register(%s) — view key encrypted to the auditor (%d + %d bytes), attested by the auditor", a.Name, len(mlKemCt), len(aesCt))
	}
	s.done("Sender and %d participants registered, view keys encrypted to the auditor", K)
	return nil
}

// mlKemKeyDetail is a key hop detail for an ML-KEM-768 key pair: its
// encapsulation key in full and its decapsulation key's seed shortened.
func mlKemKeyDetail(owner, name string, public, private []byte) HopDetail {
	return HopDetail{Kind: DetailKey, Key: &KeyPair{Owner: owner, Name: name, Scheme: "ML-KEM-768", Public: bytesHex(public), Private: shortSecret(bytesHex(private))}}
}

// auditCiphertexts are a registration's audit ciphertexts as hop details show them.
func auditCiphertexts(mlKemCt, aesCt []byte) AuditCiphertexts {
	return AuditCiphertexts{Capsule: bytesHex(mlKemCt), Sealed: bytesHex(aesCt)}
}
