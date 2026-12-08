package machine

import (
	"crypto/ecdsa"
	"encoding/json"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/flare-foundation/fcc-node/pkg/types"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/walletkeymanager"
	"github.com/flare-foundation/go-flare-common/pkg/signing"
	"github.com/flare-foundation/go-flare-common/pkg/tee/structs/wallet"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// keyResult is a KEY_GENERATE result's data, signed as fcc-node signs it.
func keyResult(t *testing.T, teeKey *ecdsa.PrivateKey, chainID uint64, ke wallet.IWalletKeyManagerKeyExistence) []byte {
	t.Helper()
	enc, err := abi.Arguments{wallet.KeyExistenceStructArg}.Pack(ke)
	require.NoError(t, err)
	h, err := types.KeyExistenceDataHash(&ke)
	require.NoError(t, err)
	p, err := signing.NewPayload(signing.TEEKeyExistence, chainID, h).Hash()
	require.NoError(t, err)
	sig, err := crypto.Sign(accounts.TextHash(p[:]), teeKey)
	require.NoError(t, err)
	b, err := json.Marshal(signedKeyExistence{KeyExistence: enc, Signature: sig})
	require.NoError(t, err)
	return b
}

func TestKeyProof(t *testing.T) {
	t.Parallel()
	teeKey, err := crypto.GenerateKey()
	require.NoError(t, err)
	tee := crypto.PubkeyToAddress(teeKey.PublicKey)
	walletKey, err := crypto.GenerateKey()
	require.NoError(t, err)
	admin, err := crypto.GenerateKey()
	require.NoError(t, err)
	var x, y [32]byte
	admin.X.FillBytes(x[:])
	admin.Y.FillBytes(y[:])
	ke := wallet.IWalletKeyManagerKeyExistence{
		TeeId:       tee,
		WalletId:    common.HexToHash("0x77"),
		KeyId:       0,
		KeyType:     [32]byte{'E', 'V', 'M'},
		SigningAlgo: [32]byte{'a'},
		PublicKey:   crypto.FromECDSAPub(&walletKey.PublicKey)[1:],
		Nonce:       big.NewInt(0),
		ConfigConstants: wallet.IWalletKeyManagerKeyConfigConstants{
			AdminsPublicKeys: []wallet.PublicKey{{X: x, Y: y}},
			AdminsThreshold:  1,
			Cosigners:        []common.Address{},
		},
		Settings: []byte{},
	}
	data := keyResult(t, teeKey, 114, ke)

	proof, sig, err := KeyProof(data, 114, tee)
	require.NoError(t, err)
	assert.Equal(t, tee, proof.TeeId)
	assert.Equal(t, ke.PublicKey, proof.PublicKey)
	assert.Equal(t, walletkeymanager.PublicKey{X: x, Y: y}, proof.ConfigConstants.AdminsPublicKeys[0])
	assert.Contains(t, []uint8{27, 28}, sig.V)

	// confirmKey recovers over keccak256(abi.encode(_proof)), the struct as its ABI has it
	md, err := walletkeymanager.WalletKeyManagerMetaData.GetAbi()
	require.NoError(t, err)
	enc, err := abi.Arguments{md.Methods["confirmKey"].Inputs[0]}.Pack(proof)
	require.NoError(t, err)
	h, err := types.KeyExistenceDataHash(&ke)
	require.NoError(t, err)
	assert.Equal(t, h, crypto.Keccak256Hash(enc))
	p, err := signing.NewPayload(signing.TEEKeyExistence, 114, h).Hash()
	require.NoError(t, err)
	rsv := append(append(sig.R[:], sig.S[:]...), sig.V-27)
	pub, err := crypto.SigToPub(accounts.TextHash(p[:]), rsv)
	require.NoError(t, err)
	assert.Equal(t, tee, crypto.PubkeyToAddress(*pub))

	other, err := crypto.GenerateKey()
	require.NoError(t, err)
	tests := []struct {
		name    string
		data    []byte
		chainID uint64
		tee     common.Address
	}{
		{"another TEE", data, 114, crypto.PubkeyToAddress(other.PublicKey)},
		{"another chain", data, 14, tee},
		{"signed by another key", keyResult(t, other, 114, ke), 114, tee},
		{"an unknown field", []byte(`{"keyExistence":"0x","signature":"0x","x":1}`), 114, tee},
		{"not an existence", []byte(`{"keyExistence":"0x1234","signature":"0x"}`), 114, tee},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := KeyProof(tt.data, tt.chainID, tt.tee)
			assert.Error(t, err)
		})
	}
}

func TestBackupID(t *testing.T) {
	t.Parallel()
	teeKey, err := crypto.GenerateKey()
	require.NoError(t, err)
	tee := crypto.PubkeyToAddress(teeKey.PublicKey)
	const chainID = 114
	result := func(key *ecdsa.PrivateKey, teeID common.Address) []byte {
		// as fcc-node's backup.KeyDirectBackupPayload marshals
		payload := []byte(`{"backupId":{"teeId":"` + teeID.Hex() + `","walletId":"0x` + common.Bytes2Hex(common.LeftPadBytes([]byte{7}, 32)) +
			`","keyId":2,"publicKey":"0x0102","keyType":"0x` + common.Bytes2Hex(common.RightPadBytes([]byte("EVM"), 32)) +
			`","signingAlgo":"0x` + common.Bytes2Hex(common.RightPadBytes([]byte("algo"), 32)) +
			`","rewardEpochId":9,"randomNonce":"0x` + common.Bytes2Hex(common.LeftPadBytes([]byte{5}, 32)) +
			`"},"encryptedPrivateKey":"0xaa","adminPublicKeys":[],"adminsThreshold":1,"cosigners":[],"cosignersThreshold":0,` +
			`"settingsVersion":"0x0000000000000000000000000000000000000000000000000000000000000000","settings":"0x","status":{}}`)
		p, err := signing.NewPayload(signing.TEEKeyDirectBackup, chainID, crypto.Keccak256Hash(payload)).Hash()
		require.NoError(t, err)
		sig, err := crypto.Sign(accounts.TextHash(p[:]), key)
		require.NoError(t, err)
		b, err := json.Marshal(signedDirectBackup{Payload: payload, TEESignature: sig})
		require.NoError(t, err)
		return b
	}

	id, err := BackupID(result(teeKey, tee), chainID, tee)
	require.NoError(t, err)
	assert.Equal(t, tee, id.TeeId)
	assert.Equal(t, [32]byte(common.LeftPadBytes([]byte{7}, 32)), id.WalletId)
	assert.Equal(t, uint64(2), id.KeyId)
	assert.Equal(t, []byte{1, 2}, id.PublicKey)
	assert.Equal(t, [32]byte(common.RightPadBytes([]byte("EVM"), 32)), id.KeyType)
	assert.Equal(t, uint32(9), id.RewardEpochId)
	assert.Equal(t, [32]byte(common.LeftPadBytes([]byte{5}, 32)), id.RandomNonce)

	_, err = BackupID(result(teeKey, tee), chainID+1, tee)
	require.ErrorContains(t, err, "not signed by TEE")
	other, err := crypto.GenerateKey()
	require.NoError(t, err)
	_, err = BackupID(result(other, tee), chainID, tee)
	require.ErrorContains(t, err, "not signed by TEE")
	_, err = BackupID(result(teeKey, common.HexToAddress("0x1")), chainID, tee)
	require.ErrorContains(t, err, "TEE 0x0000000000000000000000000000000000000001's")
	_, err = BackupID([]byte(`{"payload":"0x","teeSignature":"0x","extra":1}`), chainID, tee)
	require.ErrorContains(t, err, "decoding the backup")
}
