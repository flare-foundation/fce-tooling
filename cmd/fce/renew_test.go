package main

import (
	"errors"
	"fmt"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/flare-foundation/fce-tooling/internal/chain"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/verification"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTeeStatus(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "production", teeStatus(2))
	assert.Equal(t, "suspended", teeStatus(3))
	assert.Equal(t, "8", teeStatus(8))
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
