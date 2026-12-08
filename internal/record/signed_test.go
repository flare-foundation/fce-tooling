package record

import (
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSignedTxsSaveLoad(t *testing.T) {
	t.Parallel()
	path := Path(t.TempDir(), "template", "coston2")
	want := &Record{ChainID: 114, SignedTxs: map[common.Hash]hexutil.Bytes{common.HexToHash("0x3"): {0x02, 0xf8, 0x01}}}
	require.NoError(t, want.Save(path))
	got, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, want, got)
}
