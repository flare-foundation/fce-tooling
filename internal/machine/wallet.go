package machine

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/flare-foundation/fcc-node/pkg/types"
	"github.com/flare-foundation/go-flare-common/pkg/abicoder"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/walletkeymanager"
	"github.com/flare-foundation/go-flare-common/pkg/signing"
	"github.com/flare-foundation/go-flare-common/pkg/tee/structs/wallet"
)

// signedKeyExistence is the data of a KEY_GENERATE result: fcc-node's wallets.SignedKeyExistenceProof,
// whose package fce can't import (its settings panic at init on fce's environment).
type signedKeyExistence struct {
	KeyExistence hexutil.Bytes `json:"keyExistence"`
	Signature    hexutil.Bytes `json:"signature"`
}

// KeyProof is what WalletKeyManager.confirmKey takes from a KEY_GENERATE result's data,
// once the TEE tee's signature over it, for chain chainID, checks.
func KeyProof(data []byte, chainID uint64, tee common.Address) (walletkeymanager.IWalletKeyManagerKeyExistence, walletkeymanager.Signature, error) {
	var out walletkeymanager.IWalletKeyManagerKeyExistence
	var signed signedKeyExistence
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&signed); err != nil {
		return out, walletkeymanager.Signature{}, fmt.Errorf("decoding the key's proof: %w", err)
	}
	var ke wallet.IWalletKeyManagerKeyExistence
	if err := abicoder.DecodeTo(wallet.KeyExistenceStructArg, signed.KeyExistence, &ke); err != nil {
		return out, walletkeymanager.Signature{}, fmt.Errorf("decoding the key's existence: %w", err)
	}
	h, err := types.KeyExistenceDataHash(&ke)
	if err != nil {
		return out, walletkeymanager.Signature{}, err
	}
	if a, err := signer(signing.TEEKeyExistence, chainID, h, signed.Signature); err != nil || a != tee {
		return out, walletkeymanager.Signature{}, fmt.Errorf("the key's proof is not signed by TEE %s (recovered %s, %v)", tee, a, err)
	}
	s := signed.Signature
	if len(s) != 65 || s[64] > 1 {
		return out, walletkeymanager.Signature{}, fmt.Errorf("the key's proof's signature is not 65 bytes ending in 0 or 1: %s", s)
	}
	cc := ke.ConfigConstants
	admins := make([]walletkeymanager.PublicKey, len(cc.AdminsPublicKeys))
	for i, k := range cc.AdminsPublicKeys {
		admins[i] = walletkeymanager.PublicKey(k)
	}
	out = walletkeymanager.IWalletKeyManagerKeyExistence{
		TeeId:       ke.TeeId,
		WalletId:    ke.WalletId,
		KeyId:       ke.KeyId,
		KeyType:     ke.KeyType,
		SigningAlgo: ke.SigningAlgo,
		PublicKey:   ke.PublicKey,
		Nonce:       ke.Nonce,
		Restored:    ke.Restored,
		ConfigConstants: walletkeymanager.IWalletKeyManagerKeyConfigConstants{
			AdminsPublicKeys:   admins,
			AdminsThreshold:    cc.AdminsThreshold,
			Cosigners:          cc.Cosigners,
			CosignersThreshold: cc.CosignersThreshold,
		},
		SettingsVersion: ke.SettingsVersion,
		Settings:        ke.Settings,
	}
	// fcc-node signs R ‖ S ‖ V with V 0 or 1; the contract takes V 27 or 28
	return out, walletkeymanager.Signature{V: s[64] + 27, R: [32]byte(s[:32]), S: [32]byte(s[32:64])}, nil
}
