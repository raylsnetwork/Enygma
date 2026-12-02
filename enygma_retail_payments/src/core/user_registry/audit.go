package userregistry

import (
	"crypto/mlkem"

	"github.com/raylsnetwork/enygma_retail_payments/src/core/auditor"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"
)

// AuditedRegistration is one registration in the UserRegistry and what the
// auditor finds in its audit ciphertexts.
type AuditedRegistration struct {
	User common.Address
	// Keys are the spend and view keys the user registered.
	Keys           *UserKeys
	MlKemCt, AesCt []byte
	// Attester is the auditor signer whose attestation the registry holds
	// for the registration, zero for one the owner imported that no auditor
	// has attested.
	Attester common.Address
	auditor.AuditCheck
}

// AuditRegistrations has the auditor check every registration in the
// UserRegistry, in registration order: whether its audit ciphertexts open
// with auditorDK, and whether they open to the view key the user registered.
// The registry took each on an attestation or as an import, and cannot open
// the ciphertexts itself, so every registration is checked and comes with
// its attester: a registration the auditor cannot read was imported and
// never attested, or attested by another auditor signer, or by this
// auditor's own, wrongly.
func AuditRegistrations(
	client *ethclient.Client,
	registryAddr common.Address,
	auditorDK *mlkem.DecapsulationKey768,
) ([]AuditedRegistration, error) {
	count, err := GetUserCount(client, registryAddr)
	if err != nil {
		return nil, err
	}
	regs := make([]AuditedRegistration, 0, count)
	for i := range count {
		user, err := GetUserAt(client, registryAddr, i)
		if err != nil {
			return nil, err
		}
		keys, err := LookupKeys(client, registryAddr, user)
		if err != nil {
			return nil, err
		}
		mlKemCt, aesCt, err := LookupAuditCiphertexts(client, registryAddr, user)
		if err != nil {
			return nil, err
		}
		attester, err := AttesterOf(client, registryAddr, user)
		if err != nil {
			return nil, err
		}
		regs = append(regs, AuditedRegistration{User: user, Keys: keys, MlKemCt: mlKemCt, AesCt: aesCt, Attester: attester,
			AuditCheck: auditor.CheckAuditCiphertexts(auditorDK, mlKemCt, aesCt, keys.ViewKey)})
	}
	return regs, nil
}
