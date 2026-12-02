// Package core re-exports Phase 1 (user registration) symbols from
// src/core/user_registry for backward compatibility with existing callers.
package core

import (
	"github.com/raylsnetwork/enygma_retail_payments/src/core/auditor"
	ur "github.com/raylsnetwork/enygma_retail_payments/src/core/user_registry"
)

// UserKeys holds the two public keys a sender needs to pay a recipient.
type UserKeys = ur.UserKeys

// AuditorKeyPair holds the auditor's ML-KEM-768 keypair and signing key.
type AuditorKeyPair = auditor.AuditorKeyPair

// AuditCheck is what the auditor finds in one registration's audit ciphertexts.
type AuditCheck = auditor.AuditCheck

// AuditedRegistration is one registration and what the auditor finds in its
// audit ciphertexts.
type AuditedRegistration = ur.AuditedRegistration

var (
	// User registry
	Register               = ur.Register
	LookupKeys             = ur.LookupKeys
	LookupAuditCiphertexts = ur.LookupAuditCiphertexts
	GetUserCount           = ur.GetUserCount
	GetUserIndex           = ur.GetUserIndex
	GetUserAt              = ur.GetUserAt
	GetRegistrationFee     = ur.GetRegistrationFee
	SetRegistrationFee     = ur.SetRegistrationFee
	WithdrawFees           = ur.WithdrawFees
	AuditRegistrations     = ur.AuditRegistrations
	Attest                 = ur.Attest
	ImportUser             = ur.ImportUser
	CloseImport            = ur.CloseImport
	SetAuditorSigner       = ur.SetAuditorSigner
	AuditorSigner          = ur.AuditorSigner
	AttesterOf             = ur.AttesterOf

	// Auditor
	NewAuditorKeyPair        = auditor.NewAuditorKeyPair
	EncryptViewKeyForAuditor = auditor.EncryptViewKeyForAuditor
	AuditorDecryptViewKey    = auditor.AuditorDecryptViewKey
	CheckAuditCiphertexts    = auditor.CheckAuditCiphertexts
	AttestEscrow             = auditor.AttestEscrow
	AttestationDigest        = auditor.AttestationDigest
	ErrEscrowUnreadable      = auditor.ErrEscrowUnreadable
	ErrEscrowMismatch        = auditor.ErrEscrowMismatch
)
