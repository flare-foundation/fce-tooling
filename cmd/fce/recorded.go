package main

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/flare-foundation/fce-tooling/internal/chain"
	"github.com/flare-foundation/fce-tooling/internal/record"
)

// txBackend is the chain as recorder uses it.
type txBackend interface {
	TransactionByHash(ctx context.Context, hash common.Hash) (*types.Transaction, bool, error)
	TransactionReceipt(ctx context.Context, hash common.Hash) (*types.Receipt, error)
	NonceAt(ctx context.Context, account common.Address, block *big.Int) (uint64, error)
	SendTransaction(ctx context.Context, tx *types.Transaction) error
}

// errNotMined means a transaction isn't mined in the time fce waits for it.
var errNotMined = errors.New("isn't mined")

// sendRecorded sends f's transaction through a recorder on the session's record:
// wait waits for it, and abis decode its revert.
func (s *session) sendRecorded(ctx context.Context, what string, tx **common.Hash, save func() error, wait func(context.Context, common.Hash) (*types.Receipt, error), abis []*abi.ABI, f func(*bind.TransactOpts) (*types.Transaction, error)) (*types.Receipt, error) {
	r := recorder{
		b: s.c.Client, signer: types.LatestSignerForChainID(s.c.ID), from: s.w.Address,
		rec: s.rec, save: save, wait: wait, path: s.relPath(),
	}
	return r.send(ctx, what, tx, func(nonce *uint64) (*types.Transaction, error) {
		opts, err := s.w.Opts(ctx, s.c)
		if err != nil {
			return nil, err
		}
		opts.NoSend = true
		if nonce != nil {
			opts.Nonce = new(big.Int).SetUint64(*nonce)
		}
		t, err := f(opts)
		if err != nil {
			return nil, chain.Explain(err, abis...)
		}
		return t, nil
	})
}

// recorder sends transactions whose hash and signed bytes a record keeps before they go out.
type recorder struct {
	b      txBackend
	signer types.Signer
	from   common.Address
	rec    *record.Record
	save   func() error
	wait   func(context.Context, common.Hash) (*types.Receipt, error)
	path   string // the record's, for messages
}

// send sends the transaction sign signs, unless *tx records one, and waits for
// it. sign takes the nonce to sign with, nil for the next. A reverted one is
// forgotten, so a rerun sends a new one.
func (r recorder) send(ctx context.Context, what string, tx **common.Hash, sign func(nonce *uint64) (*types.Transaction, error)) (*types.Receipt, error) {
	var nonce *uint64
	if *tx != nil {
		var err error
		if nonce, err = r.resume(ctx, what, tx); err != nil {
			return nil, err
		}
	}
	if *tx == nil {
		t, err := sign(nonce)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		if err := r.keep(tx, t); err != nil {
			return nil, err
		}
		if err := r.b.SendTransaction(ctx, t); err != nil {
			known, kerr := r.known(ctx, t.Hash())
			if kerr != nil {
				return nil, fmt.Errorf("%s: sending transaction %s: %w; looking it up: %w; run this again", what, t.Hash(), err, kerr)
			}
			if !known {
				return nil, r.unsent(ctx, what, t, err)
			}
		}
	}
	rc, err := r.wait(ctx, **tx)
	switch {
	case err == nil:
		return rc, r.forget(tx, false)
	case errors.Is(err, chain.ErrReverted):
		if ferr := r.forget(tx, true); ferr != nil {
			return nil, ferr
		}
	case errors.Is(err, errNotMined):
		return nil, fmt.Errorf("%s: %w; run this again to keep waiting", what, err)
	}
	return nil, fmt.Errorf("%s: %w", what, err)
}

// resume takes up the transaction *tx records: one the chain knows is waited
// for; one it doesn't is sent again, or, if that fails, *tx is cleared for a new
// one with the same nonce, so at most one of them is mined.
func (r recorder) resume(ctx context.Context, what string, tx **common.Hash) (*uint64, error) {
	h := **tx
	_, _, err := r.b.TransactionByHash(ctx, h)
	if err == nil {
		return nil, nil
	}
	if !errors.Is(err, ethereum.NotFound) {
		return nil, fmt.Errorf("%s: looking up transaction %s: %w", what, h, err)
	}
	raw, ok := r.rec.SignedTxs[h]
	if !ok {
		// recorded once sent, by an older fce: dropped
		*tx = nil
		return nil, nil
	}
	t := new(types.Transaction)
	if err := t.UnmarshalBinary(raw); err != nil || t.Hash() != h {
		return nil, fmt.Errorf("%s: %s holds transaction %s's signed bytes, but they don't decode to it", what, r.path, h)
	}
	from, err := types.Sender(r.signer, t)
	if err != nil {
		return nil, fmt.Errorf("%s: transaction %s's sender: %w", what, h, err)
	}
	used, err := r.nonceUsed(ctx, from, t)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if used {
		_, err := r.b.TransactionReceipt(ctx, h)
		if err == nil {
			return nil, nil
		}
		if !errors.Is(err, ethereum.NotFound) {
			return nil, fmt.Errorf("%s: reading transaction %s's receipt: %w", what, h, err)
		}
		return nil, fmt.Errorf("%s: %w", what, r.nonceTaken(t))
	}
	if from != r.from {
		return nil, fmt.Errorf("%s: transaction %s, not sent yet, is %s's; sign with that account", what, h, from)
	}
	if serr := r.b.SendTransaction(ctx, t); serr != nil {
		known, err := r.known(ctx, h)
		if err != nil {
			return nil, fmt.Errorf("%s: sending transaction %s again: %w; looking it up: %w; run this again", what, h, serr, err)
		}
		if !known {
			delete(r.rec.SignedTxs, h)
			*tx = nil
			n := t.Nonce()
			return &n, nil
		}
	}
	fmt.Printf("      %s: sent transaction %s again\n", what, h)
	return nil, nil
}

// nonceUsed reports whether from's mined transactions used t's nonce.
func (r recorder) nonceUsed(ctx context.Context, from common.Address, t *types.Transaction) (bool, error) {
	n, err := r.b.NonceAt(ctx, from, nil)
	if err != nil {
		return false, fmt.Errorf("reading %s's nonce: %w", from, err)
	}
	return n > t.Nonce(), nil
}

// known reports whether the chain knows transaction h, pending or mined; only
// NotFound means it doesn't.
func (r recorder) known(ctx context.Context, h common.Hash) (bool, error) {
	_, _, err := r.b.TransactionByHash(ctx, h)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, ethereum.NotFound):
		return false, nil
	}
	return false, err
}

// unsent is the error for t, which the chain didn't take; t stays recorded, as
// a lagging node may not know it yet.
func (r recorder) unsent(ctx context.Context, what string, t *types.Transaction, sendErr error) error {
	if used, err := r.nonceUsed(ctx, r.from, t); err == nil && used {
		if _, err := r.b.TransactionReceipt(ctx, t.Hash()); errors.Is(err, ethereum.NotFound) {
			return fmt.Errorf("%s: sending transaction %s: %w; %w", what, t.Hash(), sendErr, r.nonceTaken(t))
		}
	}
	return fmt.Errorf("%s: sending transaction %s: %w; run this again to send it again", what, t.Hash(), sendErr)
}

// nonceTaken is the error for t, recorded, not on chain, its nonce used.
func (r recorder) nonceTaken(t *types.Transaction) error {
	h := t.Hash()
	return fmt.Errorf("transaction %s isn't on chain, but its nonce %d is used, so fce won't send another. That nonce may have gone to %s itself, which a node may not show yet, or to an earlier attempt of it. Look up the account's transaction with nonce %d on an explorer: if it is an earlier attempt, put its hash in place of %s's in %s and delete %s's signedTxs entry; if it is neither, delete %s's hash and its signedTxs entry; then run this again", h, t.Nonce(), h, t.Nonce(), h, r.path, h, h)
}

// keep records t in *tx, with its signed bytes, and saves the record.
func (r recorder) keep(tx **common.Hash, t *types.Transaction) error {
	raw, err := t.MarshalBinary()
	if err != nil {
		return err
	}
	h := t.Hash()
	if r.rec.SignedTxs == nil {
		r.rec.SignedTxs = map[common.Hash]hexutil.Bytes{}
	}
	r.rec.SignedTxs[h] = raw
	*tx = &h
	return r.save()
}

// forget drops *tx's signed bytes, and *tx too if drop, saving the record if that changed it.
func (r recorder) forget(tx **common.Hash, drop bool) error {
	_, had := r.rec.SignedTxs[**tx]
	delete(r.rec.SignedTxs, **tx)
	if len(r.rec.SignedTxs) == 0 {
		r.rec.SignedTxs = nil
	}
	if drop {
		*tx = nil
	}
	if !had && !drop {
		return nil
	}
	return r.save()
}
