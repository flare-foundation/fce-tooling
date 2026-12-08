package main

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/flare-foundation/fce-tooling/internal/chain"
	"github.com/flare-foundation/fce-tooling/internal/fork"
	"github.com/flare-foundation/fce-tooling/internal/machine"
	"github.com/flare-foundation/fce-tooling/internal/record"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeChain is a chain of one block at a time: Mine takes the pool's
// transactions whose nonces come next.
type fakeChain struct {
	mu       sync.Mutex
	signer   types.Signer
	nonces   map[common.Address]uint64
	pool     map[common.Hash]*types.Transaction
	mined    map[common.Hash]*types.Receipt
	reverts  map[common.Hash]bool
	refuse   map[common.Hash]error
	sent     []common.Hash
	onSend   func(*types.Transaction)
	lookupOK bool // TransactionByHash fails unless set, as an unreachable RPC
}

func newFakeChain(signer types.Signer) *fakeChain {
	return &fakeChain{
		signer: signer, nonces: map[common.Address]uint64{}, pool: map[common.Hash]*types.Transaction{},
		mined: map[common.Hash]*types.Receipt{}, reverts: map[common.Hash]bool{}, refuse: map[common.Hash]error{}, lookupOK: true,
	}
}

func (c *fakeChain) TransactionByHash(_ context.Context, h common.Hash) (*types.Transaction, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.lookupOK {
		return nil, false, errors.New("unreachable")
	}
	if t, ok := c.pool[h]; ok {
		return t, true, nil
	}
	if _, ok := c.mined[h]; ok {
		return &types.Transaction{}, false, nil
	}
	return nil, false, ethereum.NotFound
}

func (c *fakeChain) TransactionReceipt(_ context.Context, h common.Hash) (*types.Receipt, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r, ok := c.mined[h]; ok {
		return r, nil
	}
	return nil, ethereum.NotFound
}

func (c *fakeChain) NonceAt(_ context.Context, a common.Address, _ *big.Int) (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nonces[a], nil
}

func (c *fakeChain) SendTransaction(_ context.Context, t *types.Transaction) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.onSend != nil {
		c.onSend(t)
	}
	if err := c.refuse[t.Hash()]; err != nil {
		return err
	}
	from, err := types.Sender(c.signer, t)
	if err != nil {
		return err
	}
	if t.Nonce() < c.nonces[from] {
		return errors.New("nonce too low")
	}
	c.sent = append(c.sent, t.Hash())
	c.pool[t.Hash()] = t
	return nil
}

// pending is from's next nonce, counting the pool.
func (c *fakeChain) pending(from common.Address) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.nonces[from]
	for {
		found := false
		for _, t := range c.pool {
			if s, _ := types.Sender(c.signer, t); s == from && t.Nonce() == n {
				n++
				found = true
			}
		}
		if !found {
			return n
		}
	}
}

func (c *fakeChain) mine() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for again := true; again; {
		again = false
		for h, t := range c.pool {
			from, _ := types.Sender(c.signer, t)
			if t.Nonce() != c.nonces[from] {
				continue
			}
			status := types.ReceiptStatusSuccessful
			if c.reverts[h] {
				status = types.ReceiptStatusFailed
			}
			c.mined[h] = &types.Receipt{Status: status, TxHash: h}
			c.nonces[from]++
			delete(c.pool, h)
			again = true
		}
		// a pooled transaction whose nonce is used can't be mined
		for h, t := range c.pool {
			if from, _ := types.Sender(c.signer, t); t.Nonce() < c.nonces[from] {
				delete(c.pool, h)
			}
		}
	}
}

// wait mines, then fails as a session's wait does: ErrReverted, or errNotMined.
func (c *fakeChain) wait(ctx context.Context, h common.Hash) (*types.Receipt, error) {
	c.mine()
	r, err := c.TransactionReceipt(ctx, h)
	if err != nil {
		return nil, fmt.Errorf("transaction %s %w after 0s", h, errNotMined)
	}
	if r.Status != types.ReceiptStatusSuccessful {
		return nil, fmt.Errorf("transaction %s %w", h, chain.ErrReverted)
	}
	return r, nil
}

func TestRecorder(t *testing.T) {
	t.Parallel()
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	from := crypto.PubkeyToAddress(key.PublicKey)
	signer := types.LatestSignerForChainID(big.NewInt(114))

	setup := func() (*fakeChain, *recorder, *int, *int) {
		c := newFakeChain(signer)
		saves, signs := 0, 0
		r := &recorder{
			b: c, signer: signer, from: from, rec: &record.Record{},
			save: func() error { saves++; return nil }, wait: c.wait, path: "deployments/coston2.json",
		}
		return c, r, &saves, &signs
	}
	value := int64(0)
	var mu sync.Mutex
	signWith := func(c *fakeChain, signs *int) func(*uint64) (*types.Transaction, error) {
		return func(nonce *uint64) (*types.Transaction, error) {
			*signs++
			n := c.pending(from)
			if nonce != nil {
				n = *nonce
			}
			mu.Lock()
			value++
			v := value
			mu.Unlock()
			return types.SignNewTx(key, signer, &types.DynamicFeeTx{
				ChainID: big.NewInt(114), Nonce: n, Gas: 21000, GasFeeCap: big.NewInt(1), To: &common.Address{1}, Value: big.NewInt(v),
			})
		}
	}
	ctx := context.Background()

	t.Run("recorded before it is sent, its bytes until mined", func(t *testing.T) {
		t.Parallel()
		c, r, saves, signs := setup()
		var tx *common.Hash
		c.onSend = func(t2 *types.Transaction) {
			assert.Equal(t, 1, *saves, "saved before sending")
			assert.Contains(t, r.rec.SignedTxs, t2.Hash())
		}
		rc, err := r.send(ctx, "x", &tx, signWith(c, signs))
		require.NoError(t, err)
		require.NotNil(t, tx)
		assert.Equal(t, *tx, rc.TxHash)
		assert.Nil(t, r.rec.SignedTxs, "dropped once mined")
		assert.Equal(t, 2, *saves)
	})

	t.Run("a mined one is waited for, not sent", func(t *testing.T) {
		t.Parallel()
		c, r, _, signs := setup()
		var tx *common.Hash
		_, err := r.send(ctx, "x", &tx, signWith(c, signs))
		require.NoError(t, err)
		rc, err := r.send(ctx, "x", &tx, signWith(c, signs))
		require.NoError(t, err)
		assert.Equal(t, *tx, rc.TxHash)
		assert.Equal(t, 1, *signs)
		assert.Len(t, c.sent, 1)
	})

	// crash: signed and recorded, never sent
	recorded := func(c *fakeChain, r *recorder, signs *int) *common.Hash {
		t2, err := signWith(c, signs)(nil)
		require.NoError(t, err)
		var tx *common.Hash
		require.NoError(t, r.keep(&tx, t2))
		return tx
	}

	t.Run("one never sent is sent again, the same", func(t *testing.T) {
		t.Parallel()
		c, r, _, signs := setup()
		tx := recorded(c, r, signs)
		h := *tx
		rc, err := r.send(ctx, "x", &tx, signWith(c, signs))
		require.NoError(t, err)
		assert.Equal(t, h, rc.TxHash)
		assert.Equal(t, 1, *signs, "not signed again")
		assert.Equal(t, []common.Hash{h}, c.sent)
	})

	t.Run("one whose nonce another used fails, sending nothing", func(t *testing.T) {
		t.Parallel()
		c, r, saves, signs := setup()
		tx := recorded(c, r, signs)
		h := *tx
		other, err := signWith(c, signs)(nil)
		require.NoError(t, err)
		require.NoError(t, c.SendTransaction(ctx, other))
		c.mine()
		before := *saves
		_, err = r.send(ctx, "x", &tx, signWith(c, signs))
		require.ErrorContains(t, err, "its nonce 0 is used, so fce won't send another")
		require.ErrorContains(t, err, "deployments/coston2.json")
		assert.Equal(t, h, *tx, "kept")
		assert.Equal(t, before, *saves)
		assert.Equal(t, []common.Hash{other.Hash()}, c.sent)
	})

	t.Run("one refused again is signed anew with its nonce", func(t *testing.T) {
		t.Parallel()
		c, r, _, signs := setup()
		tx := recorded(c, r, signs)
		h := *tx
		c.refuse[h] = errors.New("max fee per gas less than block base fee")
		rc, err := r.send(ctx, "x", &tx, signWith(c, signs))
		require.NoError(t, err)
		assert.NotEqual(t, h, *tx)
		assert.Equal(t, *tx, rc.TxHash)
		assert.Equal(t, 2, *signs)
		assert.NotContains(t, r.rec.SignedTxs, h)
		assert.Equal(t, uint64(1), c.nonces[from], "one mined")
	})

	t.Run("one recorded by an older fce, and dropped, is sent anew", func(t *testing.T) {
		t.Parallel()
		c, r, _, signs := setup()
		old := common.Hash{9}
		tx := &old
		_, err := r.send(ctx, "x", &tx, signWith(c, signs))
		require.NoError(t, err)
		assert.NotEqual(t, old, *tx)
		assert.Equal(t, 1, *signs)
	})

	t.Run("a refused one is kept while its nonce is free", func(t *testing.T) {
		t.Parallel()
		c, r, _, signs := setup()
		c.onSend = func(t2 *types.Transaction) { c.refuse[t2.Hash()] = errors.New("insufficient funds") }
		var tx *common.Hash
		_, err := r.send(ctx, "x", &tx, signWith(c, signs))
		require.ErrorContains(t, err, "insufficient funds; run this again to send it again")
		require.NotNil(t, tx)
		assert.Contains(t, r.rec.SignedTxs, *tx)
	})

	t.Run("a refused one whose nonce is used and has no receipt is kept", func(t *testing.T) {
		t.Parallel()
		c, r, saves, signs := setup()
		sign := signWith(c, signs)
		c.onSend = func(t2 *types.Transaction) {
			// its nonce used just now, by it or another: a lagging node can't tell
			c.nonces[from] = t2.Nonce() + 1
		}
		var tx *common.Hash
		_, err := r.send(ctx, "x", &tx, sign)
		require.ErrorContains(t, err, "nonce too low")
		require.ErrorContains(t, err, "on an explorer")
		require.NotNil(t, tx)
		assert.Contains(t, r.rec.SignedTxs, *tx)
		assert.Equal(t, 1, *saves, "only the save before sending")
	})

	t.Run("a refused one the chain can't be asked about is kept", func(t *testing.T) {
		t.Parallel()
		c, r, _, signs := setup()
		c.onSend = func(t2 *types.Transaction) {
			c.refuse[t2.Hash()] = errors.New("timeout")
			c.lookupOK = false
		}
		var tx *common.Hash
		_, err := r.send(ctx, "x", &tx, signWith(c, signs))
		require.ErrorContains(t, err, "unreachable")
		require.NotNil(t, tx)
		assert.Contains(t, r.rec.SignedTxs, *tx)
	})

	t.Run("one refused again the chain can't be asked about is kept", func(t *testing.T) {
		t.Parallel()
		c, r, saves, signs := setup()
		tx := recorded(c, r, signs)
		h := *tx
		c.onSend = func(t2 *types.Transaction) {
			// accepted, maybe, but the answer and the lookup after it fail
			c.refuse[t2.Hash()] = errors.New("timeout")
			c.lookupOK = false
		}
		before := *saves
		_, err := r.send(ctx, "x", &tx, signWith(c, signs))
		require.ErrorContains(t, err, "unreachable")
		require.ErrorContains(t, err, "run this again")
		assert.Equal(t, h, *tx, "kept")
		assert.Contains(t, r.rec.SignedTxs, h)
		assert.Equal(t, before, *saves)
		assert.Equal(t, 1, *signs, "not signed anew")
	})

	t.Run("a reverted one is forgotten", func(t *testing.T) {
		t.Parallel()
		c, r, _, signs := setup()
		c.onSend = func(t2 *types.Transaction) { c.reverts[t2.Hash()] = true }
		var tx *common.Hash
		_, err := r.send(ctx, "x", &tx, signWith(c, signs))
		require.ErrorIs(t, err, chain.ErrReverted)
		assert.Nil(t, tx)
		assert.Nil(t, r.rec.SignedTxs)
	})

	t.Run("one not mined in time is kept, to wait again", func(t *testing.T) {
		t.Parallel()
		c, r, _, signs := setup()
		r.wait = func(_ context.Context, h common.Hash) (*types.Receipt, error) {
			return nil, fmt.Errorf("transaction %s %w after 0s", h, errNotMined)
		}
		var tx *common.Hash
		_, err := r.send(ctx, "x", &tx, signWith(c, signs))
		require.ErrorContains(t, err, "run this again to keep waiting")
		require.NotNil(t, tx)
		assert.Contains(t, r.rec.SignedTxs, *tx)
	})

	t.Run("an unreachable chain changes nothing", func(t *testing.T) {
		t.Parallel()
		c, r, saves, signs := setup()
		tx := recorded(c, r, signs)
		h := *tx
		c.lookupOK = false
		before := *saves
		_, err := r.send(ctx, "x", &tx, signWith(c, signs))
		require.ErrorContains(t, err, "unreachable")
		assert.Equal(t, h, *tx)
		assert.Equal(t, before, *saves)
		assert.Empty(t, c.sent)
	})
}

func TestPollUntilTransient(t *testing.T) {
	t.Parallel()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls < 3 {
			http.Error(w, "bad gateway", http.StatusBadGateway)
			return
		}
		http.Error(w, "bad request", http.StatusBadRequest)
	}))
	defer srv.Close()
	p := machine.New(srv.URL, 5*time.Second)
	ok := func() error { return nil }
	ctx := context.Background()
	err := pollUntil(ctx, ok, time.Now().Add(time.Minute), time.Millisecond, func() (bool, error) {
		_, err := p.Info(ctx)
		return err == nil, err
	})
	require.ErrorContains(t, err, "400 Bad Request", "polled through two 502s, stopped on the 400")
	assert.Equal(t, 3, calls)

	err = pollUntil(ctx, ok, time.Now(), time.Millisecond, func() (bool, error) {
		return false, &machine.StatusError{Code: http.StatusBadGateway}
	})
	require.ErrorIs(t, err, errTimeout, "transient errors poll until the deadline")
}

//nolint:paralleltest // sets XDG_CACHE_HOME, where the locks live
func TestLocked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no flock")
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir()) // macOS's cache dir
	root := t.TempDir()
	manager := common.HexToAddress("0x1")
	path := record.Path(root, "template", "coston2")
	newSession := func() *session {
		return &session{
			ext:  fork.Extension{Root: root, Dir: "template"},
			c:    &chain.Chain{ID: big.NewInt(114), Name: "coston2", Manager: manager},
			path: path,
		}
	}

	outer := newSession()
	inner := newSession()
	ran := false
	require.NoError(t, locked(func(s *session) error {
		assert.Nil(t, s.rec, "no record yet")
		s.rec = &record.Record{ChainID: 114, FlareTeeManager: manager}
		require.NoError(t, s.save())

		err := locked(func(*session) error { ran = true; return nil })(inner)
		require.ErrorIs(t, err, record.ErrLocked)
		assert.ErrorContains(t, err, "another fce is working on template/deployments/coston2.json")
		return nil
	})(outer))
	assert.False(t, ran, "refused while locked")

	require.NoError(t, locked(func(s *session) error {
		require.NotNil(t, s.rec, "read again once locked")
		ran = true
		return nil
	})(inner))
	assert.True(t, ran, "released")

	other := newSession()
	other.c.Manager = common.HexToAddress("0x2")
	err := locked(func(*session) error { return nil })(other)
	assert.ErrorContains(t, err, "FlareTeeManager redeployed")
}
