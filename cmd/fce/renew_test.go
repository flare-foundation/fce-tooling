package main

import (
	"errors"
	"fmt"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/flare-foundation/fce-tooling/internal/chain"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/verification"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRenewArgs(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		nil,
		{"0x1111111111111111111111111111111111111111", "0x2222222222222222222222222222222222222222"},
		{"not-an-address"},
	} {
		// refused before connecting
		assert.Equal(t, 2, renewCmd(t.Context(), append([]string{"-chain", "coston2"}, args...)), args)
	}
}

func TestUnixTime(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "none", unixTime(0))
	assert.Equal(t, "2026-12-08T17:51:16Z", unixTime(uint64(time.Date(2026, 12, 8, 17, 51, 16, 0, time.UTC).Unix())))
}

func TestExpiredAt(t *testing.T) {
	t.Parallel()
	p := &production{validity: 10 * time.Minute}
	expired := &chain.RevertError{Name: "ChallengeExpired", Args: []any{big.NewInt(1700000000)}}
	want := time.Unix(1700000000, 0).Add(10 * time.Minute)

	for _, tc := range []struct {
		name string
		err  error
		ok   bool
	}{
		{"revert", expired, true},
		{"wrapped twice", fmt.Errorf("%w: %w", errChallengeExpired, fmt.Errorf("toProduction: %w", expired)), true},
		{"another revert", &chain.RevertError{Name: "InvalidRequestBody"}, false},
		{"bad argument", &chain.RevertError{Name: "ChallengeExpired", Args: []any{"x"}}, false},
		{"no proof", fmt.Errorf("%w: gave no proof", errChallengeExpired), false},
		{"plain", errors.New("ChallengeExpired"), false},
		{"nil", nil, false},
	} {
		at, ok := p.expiredAt(tc.err)
		assert.Equal(t, tc.ok, ok, tc.name)
		if tc.ok {
			assert.Equal(t, want, at, tc.name)
		}
	}
}

func TestProbeData(t *testing.T) {
	t.Parallel()
	tee := common.HexToAddress("0x1111111111111111111111111111111111111111")
	from := common.HexToAddress("0x2222222222222222222222222222222222222222")
	att := common.HexToHash("0x33")
	data, err := probeData(tee, att, from)
	require.NoError(t, err)

	a, err := verification.VerificationMetaData.GetAbi()
	require.NoError(t, err)
	m := a.Methods["requestAvailabilityCheckAttestation"]
	assert.Equal(t, m.ID, data[:4])
	args, err := m.Inputs.Unpack(data[4:])
	require.NoError(t, err)
	assert.Equal(t, []any{tee, [32]byte(att), common.Address{}, from, from}, args)
}

func TestPickAttester(t *testing.T) {
	t.Parallel()
	tee := common.HexToAddress("0x1111111111111111111111111111111111111111")
	other := common.HexToAddress("0x2222222222222222222222222222222222222222")

	_, err := pickAttester([]common.Address{tee}, tee)
	require.Error(t, err)
	_, err = pickAttester(nil, tee)
	require.Error(t, err)
	for range 20 {
		a, err := pickAttester([]common.Address{tee, other, tee}, tee)
		require.NoError(t, err)
		assert.Equal(t, other, a)
	}
	a, err := pickAttester([]common.Address{other}, tee)
	require.NoError(t, err)
	assert.Equal(t, other, a)
}

func TestExtended(t *testing.T) {
	t.Parallel()
	manager := common.HexToAddress("0x9999999999999999999999999999999999999999")
	tee := common.HexToAddress("0x1111111111111111111111111111111111111111")
	other := common.HexToAddress("0x2222222222222222222222222222222222222222")
	v, err := verification.NewVerification(manager, nil)
	require.NoError(t, err)
	p := &production{s: &session{c: &chain.Chain{Manager: manager}}, v: v}

	a, err := verification.VerificationMetaData.GetAbi()
	require.NoError(t, err)
	ev := a.Events["AvailabilityCheckValidityExtended"]
	logOf := func(from, id common.Address, end int64) *types.Log {
		t.Helper()
		vals := map[string]any{"teeId": id, "owner": other, "endTs": big.NewInt(end)}
		l := &types.Log{Address: from, Topics: []common.Hash{ev.ID}}
		var data []any
		for _, in := range ev.Inputs {
			if !in.Indexed {
				data = append(data, vals[in.Name])
				continue
			}
			ts, err := abi.MakeTopics([]any{vals[in.Name]})
			require.NoError(t, err)
			l.Topics = append(l.Topics, ts[0][0])
		}
		var err error
		l.Data, err = ev.Inputs.NonIndexed().Pack(data...)
		require.NoError(t, err)
		return l
	}

	end, ok := p.extended(&types.Receipt{Logs: []*types.Log{logOf(manager, other, 5), logOf(manager, tee, 1700000000)}}, tee)
	assert.True(t, ok)
	assert.Equal(t, uint64(1700000000), end)

	for name, logs := range map[string][]*types.Log{
		"none":            nil,
		"another tee":     {logOf(manager, other, 1700000000)},
		"another emitter": {logOf(other, tee, 1700000000)},
	} {
		_, ok := p.extended(&types.Receipt{Logs: logs}, tee)
		assert.False(t, ok, name)
	}
}
