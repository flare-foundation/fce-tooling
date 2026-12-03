package main

import (
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/machinepathmanager"
	"github.com/stretchr/testify/assert"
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
