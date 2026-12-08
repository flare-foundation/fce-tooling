package main

import (
	"encoding/json"
	"math/big"
	"slices"
	"testing"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/flare-foundation/fce-tooling/internal/record"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/machinepathmanager"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHasPath(t *testing.T) {
	t.Parallel()
	a, b, c := common.HexToAddress("0xa"), common.HexToAddress("0xb"), common.HexToAddress("0xc")
	paths := []machinepathmanager.IMachinePathManagerMachinePath{
		{SourceTeeIds: []common.Address{a, b}, DestinationTeeIds: []common.Address{c}},
		{SourceTeeIds: []common.Address{c}, DestinationTeeIds: []common.Address{a}},
	}
	assert.True(t, hasPath(paths, a, c))
	assert.True(t, hasPath(paths, b, c))
	assert.True(t, hasPath(paths, c, a))
	assert.False(t, hasPath(paths, a, b), "both ends in one path")
	assert.False(t, hasPath(paths, c, b))
	assert.False(t, hasPath(nil, a, c))
}

func TestPathsHash(t *testing.T) {
	t.Parallel()
	a, b, c := common.HexToAddress("0xa"), common.HexToAddress("0xb"), common.HexToAddress("0xc")
	// coston2's machine path list 1 of extension 67459, as finalizeMachinePathList hashed it
	coston2 := []machinePath{{
		SourceTeeIds:      []common.Address{common.HexToAddress("0xA8F029ad6D1d7370bf2890C1FA3C3Ce28D835658")},
		DestinationTeeIds: []common.Address{common.HexToAddress("0x0B36266CfE9DAb3C7A4a730d6e3632438d0698Fd")},
	}}
	// by cast abi-encode, as SignedPayload.messageHash builds it
	two := []machinePath{
		{SourceTeeIds: []common.Address{a, b}, DestinationTeeIds: []common.Address{c}},
		{SourceTeeIds: []common.Address{c}, DestinationTeeIds: []common.Address{a}},
	}
	tests := []struct {
		name    string
		chainID uint64
		id      int64
		nonce   uint64
		paths   []machinePath
		want    common.Hash
	}{
		{"coston2", 114, 67459, 1, coston2, common.HexToHash("0x63c5f521bea2dce517778d4d19daae998291b92adadba4a8a50a751bc5b371b9")},
		{"two paths", 114, 7, 3, two, common.HexToHash("0x324421256f4f1ddf257649cda773c8035ea6a8e7ae4b404685e1cf5587183b5d")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, err := pathsHash(tt.chainID, big.NewInt(tt.id), tt.nonce, tt.paths, tt.want)
			require.NoError(t, err)
			assert.Equal(t, tt.want, h)
		})
	}

	want := tests[1].want
	changed := map[string]func() (uint64, int64, uint64, []machinePath){
		"chain":     func() (uint64, int64, uint64, []machinePath) { return 14, 7, 3, two },
		"extension": func() (uint64, int64, uint64, []machinePath) { return 114, 8, 3, two },
		"nonce":     func() (uint64, int64, uint64, []machinePath) { return 114, 7, 4, two },
		"sources reversed": func() (uint64, int64, uint64, []machinePath) {
			return 114, 7, 3, []machinePath{{SourceTeeIds: []common.Address{b, a}, DestinationTeeIds: []common.Address{c}}, two[1]}
		},
		"paths reversed": func() (uint64, int64, uint64, []machinePath) { return 114, 7, 3, []machinePath{two[1], two[0]} },
		"path dropped":   func() (uint64, int64, uint64, []machinePath) { return 114, 7, 3, two[:1] },
		"path added":     func() (uint64, int64, uint64, []machinePath) { return 114, 7, 3, append(slices.Clone(two), two[0]) },
	}
	for name, f := range changed {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			chainID, id, nonce, paths := f()
			h, err := pathsHash(chainID, big.NewInt(id), nonce, paths, want)
			require.ErrorIs(t, err, errHashMismatch)
			assert.NotEqual(t, want, h)
		})
	}
}

func TestCheckPaths(t *testing.T) {
	t.Parallel()
	a, b, c := common.HexToAddress("0xa"), common.HexToAddress("0xb"), common.HexToAddress("0xc")
	want := []machinePath{
		{SourceTeeIds: []common.Address{a, b}, DestinationTeeIds: []common.Address{c}},
		{SourceTeeIds: []common.Address{c}, DestinationTeeIds: []common.Address{a}},
	}
	tests := []struct {
		name string
		got  []machinePath
		ok   bool
	}{
		{"same", slices.Clone(want), true},
		{"none", nil, false},
		{"TEEs reordered", []machinePath{{SourceTeeIds: []common.Address{b, a}, DestinationTeeIds: []common.Address{c}}, want[1]}, false},
		{"paths reordered", []machinePath{want[1], want[0]}, false},
		{"extra path", append(slices.Clone(want), want[1]), false},
		{"extra TEE", []machinePath{want[0], {SourceTeeIds: []common.Address{c}, DestinationTeeIds: []common.Address{a, b}}}, false},
		{"path missing", want[:1], false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := checkPaths(tt.got, want)
			if tt.ok {
				assert.NoError(t, err)
			} else {
				assert.ErrorIs(t, err, errPathsChanged)
			}
		})
	}
	assert.NoError(t, checkPaths(nil, nil))
}

func TestPathTees(t *testing.T) {
	t.Parallel()
	a, b, c := common.HexToAddress("0xa"), common.HexToAddress("0xb"), common.HexToAddress("0xc")
	paths := []machinePath{
		{SourceTeeIds: []common.Address{b, a}, DestinationTeeIds: []common.Address{c}},
		{SourceTeeIds: []common.Address{c}, DestinationTeeIds: []common.Address{a}},
	}
	assert.Equal(t, []common.Address{b, a, c}, pathTees(paths))
	assert.Empty(t, pathTees(nil))
}

func TestRecordedPaths(t *testing.T) {
	t.Parallel()
	a, b := common.HexToAddress("0xa"), common.HexToAddress("0xb")
	p := machinePath{SourceTeeIds: []common.Address{a}, DestinationTeeIds: []common.Address{b}}
	pp := &record.PendingPaths{}
	pp.Paths = append(pp.Paths, recordPath(p))
	j, err := json.Marshal(pp)
	require.NoError(t, err)
	assert.JSONEq(t, `{"paths":[{"sourceTeeIds":["0x000000000000000000000000000000000000000a"],"destinationTeeIds":["0x000000000000000000000000000000000000000b"]}]}`, string(j))
	var back record.PendingPaths
	require.NoError(t, json.Unmarshal(j, &back))
	assert.Equal(t, []machinePath{p}, recordedPaths(&back))
}

func TestSignedBy(t *testing.T) {
	t.Parallel()
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	other, err := crypto.GenerateKey()
	require.NoError(t, err)
	h := accounts.TextHash(common.HexToHash("0x63c5f521bea2dce517778d4d19daae998291b92adadba4a8a50a751bc5b371b9").Bytes())
	sig, err := crypto.Sign(h, key)
	require.NoError(t, err)
	s := machinepathmanager.Signature{V: sig[64] + 27, R: [32]byte(sig[:32]), S: [32]byte(sig[32:64])}
	signer := crypto.PubkeyToAddress(key.PublicKey)

	assert.True(t, signedBy([]machinepathmanager.Signature{s}, h, signer))
	assert.False(t, signedBy([]machinepathmanager.Signature{s}, h, crypto.PubkeyToAddress(other.PublicKey)))
	assert.False(t, signedBy([]machinepathmanager.Signature{s}, accounts.TextHash([]byte("other")), signer), "another hash")
	raw := s
	raw.V -= 27
	assert.False(t, signedBy([]machinepathmanager.Signature{raw}, h, signer), "V not 27 or 28")
	assert.False(t, signedBy(nil, h, signer))
}

func TestTeeStateSlot(t *testing.T) {
	t.Parallel()
	// by cast index-erc7201, and a TEE's slot read on coston2
	assert.Equal(t, common.HexToHash("0x946e20edca784a062b3c7ff67b56c1417a9cf0f0bbe7f2b467b52ca6462e7100"), common.BigToHash(erc7201Slot("tee.MachineManager.State")))
	assert.Equal(t, common.HexToHash("0xf10f5feefc6c761e0b0494f8e95b2c3753cc981c68b69b7b50c18e625604616f"), common.BigToHash(teeStateSlot(common.HexToAddress("0xa843f995Ca7282aebd5798797421Fd2B2EdA7055"))))
}

func TestUnsignedError(t *testing.T) {
	t.Parallel()
	account := common.HexToAddress("0xa")
	g1, g2, g3 := common.HexToHash("0x1"), common.HexToHash("0x2"), common.HexToHash("0x3")
	err := unsignedError(4, common.HexToHash("0xff"), account, []governanceSignatures{
		{hash: g1, threshold: 2, count: 1, counted: true},
		{hash: g2, threshold: 1, count: 0},
		{hash: g3, threshold: 3, count: 0, safeApproved: true},
	})
	require.Error(t, err)
	msg := err.Error()
	assert.Contains(t, msg, "machine path list 4 waits")
	assert.Contains(t, msg, "signMachinePathList")
	assert.Contains(t, msg, g1.Hex()+": 1 of 2 signatures, "+account.Hex()+"'s counted")
	assert.Contains(t, msg, g2.Hex()+": 0 of 1 signatures, "+account.Hex()+" isn't its signer")
	assert.Contains(t, msg, g3.Hex()+": 0 of 3 signatures, approved by its Safe")
}

func TestCheckBase(t *testing.T) {
	t.Parallel()
	u := func(n uint64) *uint64 { return &n }
	tests := []struct {
		name   string
		pp     record.PendingPaths
		active uint64
		ok     bool
	}{
		{"its base active", record.PendingPaths{Base: u(5), Nonce: u(7)}, 5, true},
		{"none active, none was", record.PendingPaths{Base: u(0), Nonce: u(1)}, 0, true},
		{"itself active", record.PendingPaths{Base: u(5), Nonce: u(7)}, 7, true},
		{"a newer one active", record.PendingPaths{Base: u(5), Nonce: u(7)}, 6, false},
		{"one newer than itself active", record.PendingPaths{Base: u(5), Nonce: u(7)}, 8, false},
		{"no base, by an older fce", record.PendingPaths{Nonce: u(7)}, 5, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := checkBase(&tt.pp, tt.active)
			if tt.ok {
				assert.NoError(t, err)
			} else {
				assert.ErrorIs(t, err, errBaseMoved)
			}
		})
	}
}
