package localchain

import "encoding/hex"

// devAccounts are the development accounts the committed deploy configs
// hold, with their private keys:
//   - accounts #0 to #9 of this repository's own development mnemonic
//     (enygma_dvp/hardhat.config.js), in enygma_dvp/enygmadvp.config.json;
//     enygma_dvp/enygmadvp_payment.config.json and
//     enygma_retail_payments/enygmapayment.config.json hold #0 to #2;
//   - accounts #0 to #2 of Hardhat's default mnemonic, in
//     enygma_dvp_auctions/enygma_auction.config.json.
//
// TestDevAccountsAreTheCommittedConfigsAccounts checks that this list and
// the configs' accounts are the same set.
var devAccounts = map[string]bool{
	// This repository's development mnemonic.
	"0x0f1013e0e46b97144b25b3131668ef99858bd8d0": true,
	"0xd2c3b34abae5664986c8cf0f14d1d434ac894768": true,
	"0x9e0b331577bb37420231dac6d199fcb4c7092b87": true,
	"0x7b5e6fcfcf5550f1b78bf5a7f32b7ee88137d156": true,
	"0xe769049a909039c5c53edcbf07da1b58f3960bbe": true,
	"0x4a1ab905d8b8c500aa796dc96a02169a06cb7cde": true,
	"0x428969a6b4b7ad751d54d0d75bea8f66977cfa75": true,
	"0x55f6cd76b02e4236f277ca0a88e831f407a81cdf": true,
	"0xa39c23f48848ebf3b97d49f132f229fe5db95c53": true,
	"0xb7d00005bc4e8a782fc552f1469b4dc355e3cd68": true,
	// Hardhat's default mnemonic.
	"0xf39fd6e51aad88f6f4ce6ab8827279cfffb92266": true,
	"0x70997970c51812dc3a010c7d01b50e0d17dc79c8": true,
	"0x3c44cdddb6a900fa2b585dd299e03d12fa4293bc": true,
}

// IsDevAccount reports whether addr is one of the development accounts the
// committed configs hold, whose private keys this repository publishes.
// go-ethereum's common.Address converts to [20]byte.
func IsDevAccount(addr [20]byte) bool {
	return devAccounts[hexAddress(addr)]
}

// hexAddress is addr as lower-case hex with a 0x prefix.
func hexAddress(addr [20]byte) string {
	return "0x" + hex.EncodeToString(addr[:])
}
