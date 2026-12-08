package main

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	teetypes "github.com/flare-foundation/fcc-node/pkg/types"
	"github.com/flare-foundation/fce-tooling/internal/chain"
	"github.com/flare-foundation/fce-tooling/internal/machine"
	"github.com/flare-foundation/fce-tooling/internal/record"
	"github.com/flare-foundation/fce-tooling/internal/stack"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/system"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/machinepathmanager"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/walletbackupmanager"
	"github.com/flare-foundation/go-flare-common/pkg/signing"
	"github.com/flare-foundation/go-flare-common/pkg/tee/op"
	"github.com/flare-foundation/go-flare-common/pkg/tee/structs/machinepath"
)

// restore copies keys of a wallet from TEE o.from to TEE o.to: a machine path
// list that lets it, then for each key directBackup, directRestore and confirmKey.
func (ws *walletSession) restore(ctx context.Context, id *big.Int, wallet *common.Hash, key *uint64, o walletOpts) error {
	if o.from == "" || o.to == "" {
		return errors.New("-from and -to: the TEE holding the keys and the TEE to copy them to, each an address or the -name of a machine fce runs")
	}
	from, err := ws.ref(ctx, id, "from", o.from)
	if err != nil {
		return err
	}
	to, err := ws.ref(ctx, id, "to", o.to)
	if err != nil {
		return err
	}
	if from.tee == to.tee {
		return fmt.Errorf("-from and -to are both TEE %s", from.tee)
	}
	walletID, err := ws.restoreWallet(ctx, wallet)
	if err != nil {
		return err
	}
	if err := ws.pruneRestores(ctx); err != nil {
		return err
	}
	keys, err := ws.restoreKeys(ctx, walletID, from.tee, to.tee, key)
	if err != nil {
		return err
	}
	if len(keys) > 0 {
		if err := ws.paths(ctx, id, from, to, o.timeout); err != nil {
			return err
		}
		for _, k := range keys {
			if err := ws.restoreKey(ctx, walletID, k, from, to, o.timeout); err != nil {
				return err
			}
		}
	} else if ws.rec.MachinePaths != nil {
		ok, err := ws.mpm.IsMachinePathValid(ws.call(ctx), id, from.tee, to.tee)
		if err != nil {
			return fmt.Errorf("reading the machine paths: %w", err)
		}
		if ok {
			if err := ws.leavePaths(); err != nil {
				return err
			}
		}
	}
	return ws.describe(ctx, os.Stdout, walletID, "")
}

// ref is the machine v names, for flag name: a TEE address, or the -name of a
// machine fce runs (stack.Default for the unnamed one).
func (ws *walletSession) ref(ctx context.Context, id *big.Int, name, v string) (machineTarget, error) {
	if common.IsHexAddress(v) {
		a := common.HexToAddress(v)
		return ws.machine(ctx, id, &a, "")
	}
	n := v
	if n == stack.Default {
		n = ""
	} else if err := stack.CheckName(n); err != nil {
		return machineTarget{}, fmt.Errorf("-%s: an address, or %w", name, err)
	}
	rs, err := ws.running()
	if err != nil {
		return machineTarget{}, err
	}
	for _, r := range rs {
		if r.State.Name == n && r.State.TeeID != nil {
			tee := *r.State.TeeID
			return ws.machine(ctx, id, &tee, "")
		}
	}
	return machineTarget{}, fmt.Errorf("-%s %s: no machine of %s by that name runs on %s", name, v, ws.ext.Dir, ws.c.Name)
}

// restoreWallet is wallet, or the project's only wallet if wallet is nil.
func (ws *walletSession) restoreWallet(ctx context.Context, wallet *common.Hash) (common.Hash, error) {
	p := ws.rec.WalletProject
	if p == nil || p.ID == nil {
		return common.Hash{}, fmt.Errorf("%s has no wallet project: fce wallet first", ws.relPath())
	}
	if wallet != nil {
		return ws.target(ctx, wallet)
	}
	ids, err := ws.wm.GetProjectWalletIds(ws.call(ctx), *p.ID)
	if err != nil {
		return common.Hash{}, fmt.Errorf("reading the wallet project's wallets: %w", err)
	}
	if len(ids) != 1 {
		return common.Hash{}, fmt.Errorf("wallet project %s has %d wallets: name one with -wallet", *p.ID, len(ids))
	}
	return ids[0], nil
}

// restoreKeys is the wallet's keys, or key alone, that TEE from holds and TEE to doesn't.
func (ws *walletSession) restoreKeys(ctx context.Context, walletID common.Hash, from, to common.Address, key *uint64) ([]uint64, error) {
	call := ws.call(ctx)
	info, err := ws.wkm.GetWalletKeysInfo(call, walletID)
	if err != nil {
		return nil, fmt.Errorf("reading the wallet's keys: %w", err)
	}
	if key != nil && !slices.Contains(info.KeyIds, *key) {
		return nil, fmt.Errorf("wallet %s has no confirmed key %d", walletID, *key)
	}
	var out []uint64
	for _, k := range info.KeyIds {
		if key != nil && k != *key {
			continue
		}
		holders, err := ws.wkm.GetWalletKeyTeeIds(call, walletID, k)
		if err != nil {
			return nil, fmt.Errorf("reading key %d's holders: %w", k, err)
		}
		switch {
		case slices.Contains(holders, to):
			stepOK("key", "%d, held by TEE %s (restored already)", k, to)
		case slices.Contains(holders, from):
			out = append(out, k)
		case key != nil:
			return nil, fmt.Errorf("TEE %s doesn't hold key %d of wallet %s", from, k, walletID)
		}
	}
	if len(out) == 0 && key == nil {
		stepOK("keys", "TEE %s holds none of wallet %s's keys that TEE %s lacks", from, walletID, to)
	}
	return out, nil
}

// paths makes sure the active machine path list lets TEE from's keys go to TEE
// to, making a new list of the active one's paths and that pair if it doesn't,
// then waits until both nodes have the list.
func (ws *walletSession) paths(ctx context.Context, id *big.Int, from, to machineTarget, timeout time.Duration) error {
	ok, err := ws.mpm.IsMachinePathValid(ws.call(ctx), id, from.tee, to.tee)
	if err != nil {
		return fmt.Errorf("reading the machine paths: %w", err)
	}
	var nonce uint64
	if ok {
		if nonce, _, err = ws.activePaths(ctx, id); err != nil {
			return err
		}
		stepOK("machine paths", "list %d lets TEE %s's keys go to TEE %s", nonce, from.tee, to.tee)
		if err := ws.leavePaths(); err != nil {
			return err
		}
	} else if nonce, err = ws.newPaths(ctx, id, from.tee, to.tee); err != nil {
		return err
	}
	return ws.waitPaths(ctx, nonce, timeout, from, to)
}

// activePaths is the extension's active machine path list, the latest signed, and its paths; 0 if none is.
func (ws *walletSession) activePaths(ctx context.Context, id *big.Int) (uint64, []machinePath, error) {
	call := ws.call(ctx)
	count, err := ws.mpm.GetMachinePathListsCount(call, id)
	if err != nil {
		return 0, nil, fmt.Errorf("reading the machine path lists: %w", err)
	}
	// active is the highest signed: its getter reverts when none is
	for n := count.Uint64(); n > 0; n-- {
		list, err := ws.mpm.GetMachinePathList(call, id, new(big.Int).SetUint64(n))
		if err != nil {
			return 0, nil, fmt.Errorf("reading machine path list %d: %w", n, err)
		}
		if list.Signed {
			return n, list.Paths, nil
		}
	}
	return 0, nil, nil
}

// machinePath is a path of a machine path list.
type machinePath = machinepathmanager.IMachinePathManagerMachinePath

// recordPath is record.PendingPaths' path type: must match it.
type recordPath = struct {
	SourceTeeIds      []common.Address `json:"sourceTeeIds"`
	DestinationTeeIds []common.Address `json:"destinationTeeIds"`
}

func recordedPaths(pp *record.PendingPaths) []machinePath {
	out := make([]machinePath, len(pp.Paths))
	for i, p := range pp.Paths {
		out[i] = machinePath(p)
	}
	return out
}

func hasPath(paths []machinePath, from, to common.Address) bool {
	return slices.ContainsFunc(paths, func(p machinePath) bool {
		return slices.Contains(p.SourceTeeIds, from) && slices.Contains(p.DestinationTeeIds, to)
	})
}

// pathTees is each TEE of paths once, in order.
func pathTees(paths []machinePath) []common.Address {
	var out []common.Address
	for _, p := range paths {
		for _, t := range slices.Concat(p.SourceTeeIds, p.DestinationTeeIds) {
			if !slices.Contains(out, t) {
				out = append(out, t)
			}
		}
	}
	return out
}

// errPathsChanged means a machine path list holds other paths than fce added.
var errPathsChanged = errors.New("someone else changed it")

// checkPaths fails unless got is want exactly, in order: the contract keeps the order it got them in.
func checkPaths(got, want []machinePath) error {
	if !slices.EqualFunc(got, want, func(a, b machinePath) bool {
		return slices.Equal(a.SourceTeeIds, b.SourceTeeIds) && slices.Equal(a.DestinationTeeIds, b.DestinationTeeIds)
	}) {
		return errPathsChanged
	}
	return nil
}

// errHashMismatch means the chain's message hash of a machine path list isn't fce's.
var errHashMismatch = errors.New("the chain's message hash isn't the hash of the paths fce added")

// pathsHash is the message hash of machine path list nonce of paths, as
// finalizeMachinePathList computes it, checked against onChain's.
func pathsHash(chainID uint64, id *big.Int, nonce uint64, paths []machinePath, onChain common.Hash) (common.Hash, error) {
	ps := make([]machinepath.IMachinePathManagerMachinePath, len(paths))
	for i, p := range paths {
		ps[i] = machinepath.IMachinePathManagerMachinePath(p)
	}
	d, err := teetypes.MachinePathListDataHash(common.BigToHash(id), nonce, ps)
	if err != nil {
		return common.Hash{}, fmt.Errorf("hashing the machine paths: %w", err)
	}
	h, err := signing.NewPayload(signing.TEEMachinePathList, chainID, d).Hash()
	if err != nil {
		return common.Hash{}, fmt.Errorf("hashing the machine paths: %w", err)
	}
	if common.Hash(h) != onChain {
		return common.Hash(h), fmt.Errorf("%w: %s, not %s", errHashMismatch, onChain, common.Hash(h))
	}
	return h, nil
}

// leavePaths forgets the machine path list an earlier run left in the record.
func (ws *walletSession) leavePaths() error {
	pp := ws.rec.MachinePaths
	if pp == nil {
		return nil
	}
	if pp.Nonce != nil {
		fmt.Printf("      forgetting machine path list %d, an earlier run's\n", *pp.Nonce)
	}
	ws.rec.MachinePaths = nil
	return ws.save()
}

// samePaths is checkPaths for list nonce, forgetting the list on a mismatch.
func (ws *walletSession) samePaths(nonce uint64, got, want []machinePath) error {
	if checkPaths(got, want) == nil {
		return nil
	}
	ws.rec.MachinePaths = nil
	if err := ws.save(); err != nil {
		return err
	}
	return fmt.Errorf("machine path list %d holds %d paths, not the %d fce added: %w; fce leaves it unsigned, run this again to make a new list", nonce, len(got), len(want), errPathsChanged)
}

// errBaseMoved means the active machine path list isn't the one a pending list's paths start with.
var errBaseMoved = errors.New("a newer list is active")

// checkBase fails unless active, the active list's nonce, is the one pp's paths
// start with, or pp's own.
func checkBase(pp *record.PendingPaths, active uint64) error {
	if pp.Base != nil && *pp.Base == active || pp.Nonce != nil && *pp.Nonce == active {
		return nil
	}
	base := "an older list"
	if pp.Base != nil {
		base = fmt.Sprintf("list %d", *pp.Base)
	}
	return fmt.Errorf("its paths start with %s's, but list %d is active: %w", base, active, errBaseMoved)
}

// sameBase is checkBase for the record's pending list and the active one,
// forgetting the pending list on a mismatch.
func (ws *walletSession) sameBase(ctx context.Context, id *big.Int) error {
	pp := ws.rec.MachinePaths
	active, _, err := ws.activePaths(ctx, id)
	if err != nil {
		return err
	}
	err = checkBase(pp, active)
	if err == nil {
		return nil
	}
	ws.rec.MachinePaths = nil
	if serr := ws.save(); serr != nil {
		return serr
	}
	return fmt.Errorf("machine path list %d: %w; fce leaves it unsigned, run this again to make a new list", *pp.Nonce, err)
}

// newPaths makes, signs and activates a machine path list of the active one's
// paths and from → to, resuming the one an earlier run left in the record.
// The record keeps those paths: fce finalizes and signs no list that holds others.
func (ws *walletSession) newPaths(ctx context.Context, id *big.Int, from, to common.Address) (uint64, error) {
	call := ws.call(ctx)
	if pp := ws.rec.MachinePaths; pp != nil && !hasPath(recordedPaths(pp), from, to) {
		if err := ws.leavePaths(); err != nil {
			return 0, err
		}
	}
	if ws.rec.MachinePaths == nil {
		ws.rec.MachinePaths = &record.PendingPaths{}
	}
	pp := ws.rec.MachinePaths
	added := false
	if pp.Nonce != nil {
		list, err := ws.mpm.GetMachinePathList(call, id, new(big.Int).SetUint64(*pp.Nonce))
		if err != nil {
			return 0, fmt.Errorf("reading machine path list %d: %w", *pp.Nonce, err)
		}
		if len(list.Paths) > 0 {
			if err := ws.samePaths(*pp.Nonce, list.Paths, recordedPaths(pp)); err != nil {
				return 0, err
			}
			added = true
		}
	}
	// fixed once adding them is sent
	if !added && pp.AddTx == nil {
		base, active, err := ws.activePaths(ctx, id)
		if err != nil {
			return 0, err
		}
		pp.Base = &base
		pp.Paths = nil
		for _, p := range append(active, machinePath{SourceTeeIds: []common.Address{from}, DestinationTeeIds: []common.Address{to}}) {
			pp.Paths = append(pp.Paths, recordPath(p))
		}
	}
	want := recordedPaths(pp)
	if !added {
		// a list fce can't sign isn't worth paying for
		if err := ws.checkSigner(ctx, id, want); err != nil {
			return 0, err
		}
	}
	if pp.Nonce == nil {
		r, err := ws.transactRecorded(ctx, "creating a machine path list", &pp.CreateTx, ws.save, func(o *bind.TransactOpts) (*types.Transaction, error) {
			return ws.mpm.CreateNewMachinePathList(o, id)
		})
		if err != nil {
			return 0, err
		}
		for _, l := range r.Logs {
			if e, err := ws.mpm.ParseMachinePathListStarted(*l); l.Address == ws.c.Manager && err == nil && e.ExtensionId.Cmp(id) == 0 {
				n := e.Nonce.Uint64()
				pp.Nonce, pp.CreateTx = &n, nil
			}
		}
		if pp.Nonce == nil {
			return 0, fmt.Errorf("creating a machine path list: transaction %s has no MachinePathListStarted event", *pp.CreateTx)
		}
		if err := ws.save(); err != nil {
			return 0, err
		}
		stepOK("machine paths", "list %d created", *pp.Nonce)
	}
	nonce := *pp.Nonce
	n := new(big.Int).SetUint64(nonce)
	if !added {
		if _, err := ws.transactRecorded(ctx, "adding the machine paths", &pp.AddTx, ws.save, func(o *bind.TransactOpts) (*types.Transaction, error) {
			return ws.mpm.AddMachinePaths(o, id, n, want)
		}); err != nil {
			return 0, err
		}
		pp.AddTx = nil
		stepOK("machine paths", "list %d: the %d paths of the active list, and TEE %s → TEE %s", nonce, len(want)-1, from, to)
	}
	list, err := ws.mpm.GetMachinePathList(call, id, n)
	if err != nil {
		return 0, fmt.Errorf("reading machine path list %d: %w", nonce, err)
	}
	if err := ws.samePaths(nonce, list.Paths, want); err != nil {
		return 0, err
	}
	finalized, err := ws.mpm.IsMachinePathListFinalized(call, id, n)
	if err != nil {
		return 0, fmt.Errorf("reading machine path list %d: %w", nonce, err)
	}
	if !finalized {
		if err := ws.sameBase(ctx, id); err != nil {
			return 0, err
		}
		if err := ws.checkInvolved(ctx, id, nonce, list.InvolvedGovernanceHashes); err != nil {
			return 0, err
		}
		if _, err := ws.transactRecorded(ctx, "finalizing the machine path list", &pp.FinalizeTx, ws.save, func(o *bind.TransactOpts) (*types.Transaction, error) {
			return ws.mpm.FinalizeMachinePathList(o, id, n)
		}); err != nil {
			return 0, err
		}
		pp.FinalizeTx = nil
	}
	if err := ws.signPaths(ctx, id, pp); err != nil {
		return 0, err
	}
	// a newer list, signed meanwhile, stays active
	if ok, err := ws.mpm.IsMachinePathValid(call, id, from, to); err != nil {
		return 0, fmt.Errorf("reading the machine paths: %w", err)
	} else if !ok {
		ws.rec.MachinePaths = nil
		if err := ws.save(); err != nil {
			return 0, err
		}
		return 0, fmt.Errorf("machine path list %d is signed, but a newer one without TEE %s → TEE %s is active; run this again to make a new list", nonce, from, to)
	}
	ws.rec.MachinePaths = nil
	return nonce, ws.save()
}

// checkSigner fails unless the account is a signer of a governance a TEE of paths
// registered with: signMachinePathList counts no other signature.
func (ws *walletSession) checkSigner(ctx context.Context, id *big.Int, paths []machinePath) error {
	var hashes []common.Hash
	tees := map[common.Hash][]common.Address{}
	for _, t := range pathTees(paths) {
		h, err := ws.teeGovernance(ctx, id, t)
		if err != nil {
			return err
		}
		if _, ok := tees[h]; !ok {
			hashes = append(hashes, h)
		}
		tees[h] = append(tees[h], t)
	}
	not := make([]string, 0, len(hashes))
	for _, h := range hashes {
		ok, err := ws.eg.IsTeeGovernanceSigner(ws.call(ctx), id, h, ws.w.Address)
		if err != nil {
			return fmt.Errorf("reading governance %s's signers: %w", h, err)
		}
		if ok {
			return nil
		}
		not = append(not, fmt.Sprintf("governance %s, of TEE %s", h, joinAddresses(tees[h])))
	}
	return fmt.Errorf("a new machine path list counts only the signatures of signers of the governances its TEEs registered with; %s is a signer of none: %s. A machine registers with the governance latest when it starts: fce governance with this account before fce run", ws.w.Address, strings.Join(not, "; "))
}

// checkInvolved fails unless the account is a signer of a governance of hashes, list nonce's.
func (ws *walletSession) checkInvolved(ctx context.Context, id *big.Int, nonce uint64, hashes [][32]byte) error {
	for _, h := range hashes {
		ok, err := ws.eg.IsTeeGovernanceSigner(ws.call(ctx), id, h, ws.w.Address)
		if err != nil {
			return fmt.Errorf("reading governance %s's signers: %w", common.Hash(h), err)
		}
		if ok {
			return nil
		}
	}
	hs := make([]string, len(hashes))
	for i, h := range hashes {
		hs[i] = common.Hash(h).Hex()
	}
	return fmt.Errorf("machine path list %d counts only the signatures of signers of governance %s; %s is none of them, so fce leaves it unfinalized", nonce, strings.Join(hs, ", "), ws.w.Address)
}

// teeStates is the slot of MachineManager's teeMachineStates mapping, at
// fsc-v2's layout: field 3 of ERC-7201 namespace tee.MachineManager.State.
var teeStates = new(big.Int).Add(erc7201Slot("tee.MachineManager.State"), big.NewInt(3))

// TeeMachineState's fields teeGovernance reads, by slot offset.
const (
	teeExtensionSlot  = 0
	teeProxySlot      = 5
	teeGovernanceSlot = 8
)

func erc7201Slot(namespace string) *big.Int {
	n := new(big.Int).SetBytes(crypto.Keccak256([]byte(namespace)))
	h := crypto.Keccak256(common.BigToHash(n.Sub(n, big.NewInt(1))).Bytes())
	h[31] = 0
	return new(big.Int).SetBytes(h)
}

// teeStateSlot is the first slot of TEE tee's TeeMachineState.
func teeStateSlot(tee common.Address) *big.Int {
	return new(big.Int).SetBytes(crypto.Keccak256(common.LeftPadBytes(tee.Bytes(), 32), common.BigToHash(teeStates).Bytes()))
}

// teeGovernance is the governance hash TEE tee registered with. MachineManager has
// no getter for it, so fce reads its storage, checked against getters of other fields.
func (ws *walletSession) teeGovernance(ctx context.Context, id *big.Int, tee common.Address) (common.Hash, error) {
	call := ws.call(ctx)
	base := teeStateSlot(tee)
	var v [teeGovernanceSlot + 1]common.Hash
	for _, off := range []int64{teeExtensionSlot, teeProxySlot, teeGovernanceSlot} {
		b, err := ws.c.Client.StorageAt(ctx, ws.c.Manager, common.BigToHash(new(big.Int).Add(base, big.NewInt(off))), nil)
		if err != nil {
			return common.Hash{}, fmt.Errorf("reading TEE %s's governance hash: %w", tee, err)
		}
		v[off] = common.BytesToHash(b)
	}
	m, err := ws.mm.GetTeeMachine(call, tee)
	if err != nil {
		return common.Hash{}, fmt.Errorf("reading TEE %s: %w", tee, chain.Explain(err, ws.abis...))
	}
	if m.TeeProxyId == (common.Address{}) || common.BytesToAddress(v[teeProxySlot][:]) != m.TeeProxyId {
		return common.Hash{}, fmt.Errorf("reading TEE %s's governance hash: MachineManager's storage isn't laid out as fce expects", tee)
	}
	if e := v[teeExtensionSlot].Big(); e.Cmp(id) != 0 {
		return common.Hash{}, fmt.Errorf("TEE %s is a machine of extension %s, not %s", tee, e, id)
	}
	g := v[teeGovernanceSlot]
	if g == (common.Hash{}) {
		return common.Hash{}, fmt.Errorf("TEE %s registered with no governance hash, so no machine path list can name it", tee)
	}
	if _, err := ws.eg.GetTeeGovernanceThreshold(call, id, g); err != nil {
		return common.Hash{}, fmt.Errorf("reading TEE %s's governance %s: %w", tee, g, err)
	}
	return g, nil
}

// signPaths signs machine path list pp as a governance signer, unless it is
// signed already or by the account; it fails while the list needs other signers too.
func (ws *walletSession) signPaths(ctx context.Context, id *big.Int, pp *record.PendingPaths) error {
	call := ws.call(ctx)
	nonce := *pp.Nonce
	n := new(big.Int).SetUint64(nonce)
	want := recordedPaths(pp)
	list, err := ws.mpm.GetMachinePathList(call, id, n)
	if err != nil {
		return fmt.Errorf("reading machine path list %d: %w", nonce, err)
	}
	if err := ws.samePaths(nonce, list.Paths, want); err != nil {
		return err
	}
	onChain, err := ws.mpm.GetMachinePathListMessageHash(call, id, n)
	if err != nil {
		return fmt.Errorf("reading machine path list %d: %w", nonce, err)
	}
	h, err := pathsHash(ws.c.ID.Uint64(), id, nonce, want, onChain)
	if err != nil {
		return fmt.Errorf("machine path list %d: %w; fce doesn't sign it", nonce, err)
	}
	if list.Signed {
		stepOK("machine paths", "list %d signed (already)", nonce)
		return nil
	}
	if err := ws.sameBase(ctx, id); err != nil {
		return err
	}
	eth := accounts.TextHash(h[:])
	if signedBy(list.Signatures, eth, ws.w.Address) {
		stepOK("machine paths", "list %d signed by %s (already)", nonce, ws.w.Address)
	} else {
		sig, err := ws.w.SignHash(eth)
		if err != nil {
			return err
		}
		if _, err := ws.transactRecorded(ctx, "signing the machine path list", &pp.SignTx, ws.save, func(o *bind.TransactOpts) (*types.Transaction, error) {
			return ws.mpm.SignMachinePathList(o, id, n, machinepathmanager.Signature{V: sig[64] + 27, R: [32]byte(sig[:32]), S: [32]byte(sig[32:64])})
		}); err != nil {
			return err
		}
		pp.SignTx = nil
	}
	signed, err := ws.mpm.IsMachinePathListSigned(call, id, n)
	if err != nil {
		return fmt.Errorf("reading machine path list %d: %w", nonce, err)
	}
	if !signed {
		return ws.unsigned(ctx, id, n, h)
	}
	stepOK("machine paths", "list %d signed by %s", nonce, ws.w.Address)
	return nil
}

// signedBy reports whether a signature of sigs over hash h is signer's.
func signedBy(sigs []machinepathmanager.Signature, h []byte, signer common.Address) bool {
	for _, s := range sigs {
		if s.V != 27 && s.V != 28 {
			continue
		}
		b := make([]byte, 0, crypto.SignatureLength)
		b = append(append(append(b, s.R[:]...), s.S[:]...), s.V-27)
		if pub, err := crypto.SigToPub(h, b); err == nil && crypto.PubkeyToAddress(*pub) == signer {
			return true
		}
	}
	return false
}

// governanceSignatures is how far a governance involved in a machine path list has signed it.
type governanceSignatures struct {
	hash             common.Hash
	threshold, count uint64
	counted          bool
	safeApproved     bool
}

// unsigned is the error for list n, unsigned after the account's signature: each involved governance's signatures.
func (ws *walletSession) unsigned(ctx context.Context, id, n *big.Int, h common.Hash) error {
	call := ws.call(ctx)
	list, err := ws.mpm.GetMachinePathList(call, id, n)
	if err != nil {
		return fmt.Errorf("reading machine path list %s: %w", n, err)
	}
	gs := make([]governanceSignatures, 0, len(list.InvolvedGovernanceHashes))
	for _, g := range list.InvolvedGovernanceHashes {
		s := governanceSignatures{hash: g}
		if s.threshold, err = ws.eg.GetTeeGovernanceThreshold(call, id, g); err != nil {
			return fmt.Errorf("reading governance %s: %w", s.hash, err)
		}
		if s.count, err = ws.mpm.GetMachinePathListSignatureCount(call, id, n, g); err != nil {
			return fmt.Errorf("reading machine path list %s: %w", n, err)
		}
		if s.counted, err = ws.eg.IsTeeGovernanceSigner(call, id, g, ws.w.Address); err != nil {
			return fmt.Errorf("reading governance %s's signers: %w", s.hash, err)
		}
		if s.safeApproved, err = ws.mpm.IsMachinePathListSafeApproved(call, id, n, g); err != nil {
			return fmt.Errorf("reading machine path list %s: %w", n, err)
		}
		gs = append(gs, s)
	}
	return unsignedError(n.Uint64(), h, ws.w.Address, gs)
}

func unsignedError(nonce uint64, h common.Hash, account common.Address, gs []governanceSignatures) error {
	var b strings.Builder
	fmt.Fprintf(&b, "machine path list %d waits for more signatures, with signMachinePathList over message hash %s; then run this again:", nonce, h)
	for _, g := range gs {
		fmt.Fprintf(&b, "\n      governance %s: %d of %d signatures", g.hash, g.count, g.threshold)
		switch {
		case g.safeApproved:
			b.WriteString(", approved by its Safe")
		case g.counted:
			fmt.Fprintf(&b, ", %s's counted", account)
		default:
			fmt.Fprintf(&b, ", %s isn't its signer", account)
		}
	}
	return errors.New(b.String())
}

// waitPaths waits until each machine's node has machine path list nonce, which its proxy forwards once it sees it signed.
func (ws *walletSession) waitPaths(ctx context.Context, nonce uint64, timeout time.Duration, ms ...machineTarget) error {
	for _, m := range ms {
		p := machine.New(m.url, 10*time.Second)
		start := time.Now()
		var last uint64
		err := pollUntil(ctx, m.check, start.Add(timeout), 2*time.Second, func() (bool, error) {
			info, err := p.Info(ctx)
			if err != nil {
				return false, nil
			}
			last = info.TeeInfo.MachinePathListNonce
			return last >= nonce, nil
		})
		if errors.Is(err, errTimeout) {
			return fmt.Errorf("TEE %s has machine path list %d, not %d, after %s: its proxy forwards a signed list when it next reads the chain, every 30 s for fce run's machines, 10 minutes by default; run this again to wait longer", m.tee, last, nonce, timeout)
		}
		if err != nil {
			return err
		}
		stepOK("machine paths", "TEE %s has list %d", m.tee, nonce)
	}
	return nil
}

// pruneRestores forgets the pending restores that are done, their destination
// holding the key, or can no longer finish, a TEE of theirs banned. A TEE
// suspended or paused may return to production, so its restore is kept.
func (ws *walletSession) pruneRestores(ctx context.Context) error {
	p := ws.rec.WalletProject
	call := ws.call(ctx)
	var kept []record.PendingRestore
	for _, r := range p.Restores {
		holders, err := ws.wkm.GetWalletKeyTeeIds(call, r.Wallet, r.KeyID)
		if err != nil {
			return fmt.Errorf("reading key %d's holders: %w", r.KeyID, err)
		}
		if slices.Contains(holders, r.To) {
			fmt.Printf("      forgetting wallet %s's key %d from TEE %s to TEE %s: TEE %s holds it\n", r.Wallet, r.KeyID, r.From, r.To, r.To)
			continue
		}
		banned, away := "", ""
		for _, t := range []common.Address{r.From, r.To} {
			s, err := ws.mm.GetTeeMachineStatus(call, t)
			if err != nil {
				return fmt.Errorf("reading TEE %s's status: %w", t, err)
			}
			switch {
			case s == statusBanned && banned == "":
				banned = fmt.Sprintf("TEE %s is banned", t)
			case s != statusProduction && s != statusBanned && away == "":
				away = fmt.Sprintf("TEE %s is %s", t, machineStatus(s))
			}
		}
		switch {
		case banned != "":
			fmt.Printf("      forgetting wallet %s's key %d from TEE %s to TEE %s: %s\n", r.Wallet, r.KeyID, r.From, r.To, banned)
			continue
		case away != "":
			fmt.Printf("      keeping wallet %s's key %d from TEE %s to TEE %s for later: %s, and may return to production\n", r.Wallet, r.KeyID, r.From, r.To, away)
		}
		kept = append(kept, r)
	}
	if len(kept) == len(p.Restores) {
		return nil
	}
	p.Restores = kept
	return ws.save()
}

// errStaleBackup means a backup is older than directRestore takes: the previous reward epoch.
var errStaleBackup = errors.New("the backup is older than the previous reward epoch")

// restoreKey copies key keyID of the wallet from TEE from to TEE to, and confirms it there.
func (ws *walletSession) restoreKey(ctx context.Context, walletID common.Hash, keyID uint64, from, to machineTarget, timeout time.Duration) error {
	p := ws.rec.WalletProject
	match := func(r record.PendingRestore) bool {
		return r.Wallet == walletID && r.KeyID == keyID && r.From == from.tee && r.To == to.tee
	}
	if !slices.ContainsFunc(p.Restores, match) {
		p.Restores = append(p.Restores, record.PendingRestore{Wallet: walletID, KeyID: keyID, From: from.tee, To: to.tee})
	}
	r := &p.Restores[slices.IndexFunc(p.Restores, match)]
	for try := 0; ; try++ {
		id, err := ws.backup(ctx, r, from, timeout)
		if err != nil {
			return err
		}
		err = ws.directRestore(ctx, r, to, id)
		if !errors.Is(err, errStaleBackup) || try > 0 {
			if err != nil {
				return err
			}
			break
		}
		fmt.Printf("      %v; backing the key up again\n", err)
		r.BackupTx, r.BackupInstruction, r.RestoreTx, r.RestoreInstruction = nil, nil, nil, nil
		if err := ws.save(); err != nil {
			return err
		}
	}
	res, err := ws.result(ctx, to, *r.RestoreInstruction, op.KeyDirectRestore, timeout)
	if errors.Is(err, errInstructionFailed) {
		r.RestoreTx, r.RestoreInstruction = nil, nil
		if serr := ws.save(); serr != nil {
			return serr
		}
		return fmt.Errorf("%w; run this again to restore it anew", err)
	}
	if err != nil {
		return err
	}
	proof, sig, err := machine.KeyProof(res.Result.Data, ws.c.ID.Uint64(), to.tee)
	if err != nil {
		return err
	}
	if proof.TeeId != to.tee || common.Hash(proof.WalletId) != walletID || proof.KeyId != keyID || !proof.Restored {
		return fmt.Errorf("the key's proof is for TEE %s's wallet %x key %d (restored %t), not this restore", proof.TeeId, proof.WalletId, proof.KeyId, proof.Restored)
	}
	if _, err := ws.transactRecorded(ctx, "confirming the restored key", &r.ConfirmTx, ws.save, func(o *bind.TransactOpts) (*types.Transaction, error) {
		return ws.wkm.ConfirmKey(o, proof, sig)
	}); err != nil {
		return err
	}
	stepOK("key restored", "%d, held by TEE %s too", keyID, to.tee)
	p.Restores = slices.DeleteFunc(p.Restores, match)
	return ws.save()
}

// backup has TEE from back key r up for TEE r.To, paying KEY_DIRECT_BACKUP's
// fee, and is the backup's id, from its result.
func (ws *walletSession) backup(ctx context.Context, r *record.PendingRestore, from machineTarget, timeout time.Duration) (walletbackupmanager.IWalletBackupManagerBackupId, error) {
	var id walletbackupmanager.IWalletBackupManagerBackupId
	if r.BackupInstruction == nil {
		fee, err := ws.fees.CalculateFeeByTeeIds(ws.call(ctx), op.Wallet.Hash(), op.KeyDirectBackup.Hash(), []common.Address{r.From})
		if err != nil {
			return id, fmt.Errorf("reading the fee of %s %s: %w", op.Wallet, op.KeyDirectBackup, err)
		}
		rc, err := ws.transactRecorded(ctx, "backing the key up", &r.BackupTx, ws.save, func(o *bind.TransactOpts) (*types.Transaction, error) {
			o.Value = fee
			return ws.wbm.DirectBackup(o, r.From, r.To, r.Wallet, r.KeyID, ws.w.Address)
		})
		if err != nil {
			return id, err
		}
		for _, l := range rc.Logs {
			if e, err := ws.wbm.ParseDirectBackupTriggered(*l); l.Address == ws.c.Manager && err == nil {
				h := common.Hash(e.BackupInstructionId)
				r.BackupInstruction = &h
			}
		}
		if r.BackupInstruction == nil {
			return id, fmt.Errorf("backing the key up: transaction %s has no DirectBackupTriggered event", *r.BackupTx)
		}
		if err := ws.save(); err != nil {
			return id, err
		}
		stepOK("backup", "key %d on TEE %s for TEE %s, fee %s wei; instruction %s", r.KeyID, r.From, r.To, fee, *r.BackupInstruction)
	} else {
		stepOK("backup", "key %d on TEE %s for TEE %s (asked already); instruction %s", r.KeyID, r.From, r.To, *r.BackupInstruction)
	}
	res, err := ws.result(ctx, from, *r.BackupInstruction, op.KeyDirectBackup, timeout)
	if errors.Is(err, errInstructionFailed) {
		r.BackupTx, r.BackupInstruction = nil, nil
		if serr := ws.save(); serr != nil {
			return id, serr
		}
		return id, fmt.Errorf("%w; run this again to back it up anew", err)
	}
	if err != nil {
		return id, err
	}
	if id, err = machine.BackupID(res.Result.Data, ws.c.ID.Uint64(), from.tee); err != nil {
		return id, err
	}
	if common.Hash(id.WalletId) != r.Wallet || id.KeyId != r.KeyID {
		return id, fmt.Errorf("the backup is of wallet %x key %d, not wallet %s key %d", id.WalletId, id.KeyId, r.Wallet, r.KeyID)
	}
	return id, nil
}

// directRestore has TEE r.To restore the backup id, paying KEY_DIRECT_RESTORE's
// fee, unless r has asked already; a recorded transaction is resumed first.
func (ws *walletSession) directRestore(ctx context.Context, r *record.PendingRestore, to machineTarget, id walletbackupmanager.IWalletBackupManagerBackupId) error {
	if r.RestoreInstruction != nil {
		stepOK("restore", "key %d on TEE %s (asked already); instruction %s", r.KeyID, to.tee, *r.RestoreInstruction)
		return nil
	}
	var fee *big.Int
	rc, err := ws.transactRecorded(ctx, "restoring the key", &r.RestoreTx, ws.save, func(o *bind.TransactOpts) (*types.Transaction, error) {
		// only before a fresh send: a sent one may have used the backup while it was current
		epoch, err := ws.rewardEpoch(ctx)
		if err != nil {
			return nil, err
		}
		if uint64(id.RewardEpochId)+1 < epoch {
			return nil, fmt.Errorf("%w: reward epoch %d, now %d", errStaleBackup, id.RewardEpochId, epoch)
		}
		if fee, err = ws.fees.CalculateFeeByTeeIds(ws.call(ctx), op.Wallet.Hash(), op.KeyDirectRestore.Hash(), []common.Address{r.To}); err != nil {
			return nil, fmt.Errorf("reading the fee of %s %s: %w", op.Wallet, op.KeyDirectRestore, err)
		}
		o.Value = fee
		return ws.wbm.DirectRestore(o, r.To, id, *r.BackupInstruction, ws.w.Address)
	})
	if err != nil {
		return err
	}
	for _, l := range rc.Logs {
		if e, err := ws.wbm.ParseTeeInstructionsSent(*l); l.Address == ws.c.Manager && err == nil && common.Hash(e.OpCommand) == op.KeyDirectRestore.Hash() {
			h := common.Hash(e.InstructionId)
			r.RestoreInstruction = &h
		}
	}
	if r.RestoreInstruction == nil {
		return fmt.Errorf("restoring the key: transaction %s has no KEY_DIRECT_RESTORE instruction", *r.RestoreTx)
	}
	if err := ws.save(); err != nil {
		return err
	}
	if fee == nil {
		stepOK("restore", "key %d on TEE %s (sent already); instruction %s", r.KeyID, to.tee, *r.RestoreInstruction)
	} else {
		stepOK("restore", "key %d on TEE %s, fee %s wei; instruction %s", r.KeyID, to.tee, fee, *r.RestoreInstruction)
	}
	return nil
}

func (ws *walletSession) rewardEpoch(ctx context.Context) (uint64, error) {
	a, err := ws.c.Lookup(ctx, "FlareSystemsManager")
	if err != nil {
		return 0, err
	}
	fsm, err := system.NewFlareSystemsManagerCaller(a, ws.c.Client)
	if err != nil {
		return 0, err
	}
	e, err := fsm.GetCurrentRewardEpochId(ws.call(ctx))
	if err != nil {
		return 0, fmt.Errorf("reading the reward epoch: %w", err)
	}
	return e.Uint64(), nil
}

// errInstructionFailed means a machine ran an instruction and failed it, or the data providers declined it.
var errInstructionFailed = errors.New("the instruction failed")

// result waits for machine m's result of instruction, of command c, and checks its signatures and status.
func (ws *walletSession) result(ctx context.Context, m machineTarget, instruction common.Hash, c op.Command, timeout time.Duration) (*teetypes.ActionResponse, error) {
	chainID := ws.c.ID.Uint64()
	p := machine.New(m.url, 30*time.Second)
	var res *teetypes.ActionResponse
	start := time.Now()
	err := pollUntil(ctx, m.check, start.Add(timeout), resultPoll, func() (bool, error) {
		r, err := p.Result(ctx, instruction, teetypes.Threshold)
		if errors.Is(err, machine.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if machine.Declined(r) {
			return false, fmt.Errorf("%w: the data providers declined the %s instruction %s", errInstructionFailed, c, instruction)
		}
		if err := machine.Verify(r, chainID, m.tee, m.proxyID); err != nil {
			return false, err
		}
		if r.Result.Status != 1 {
			return false, fmt.Errorf("%w: %s on TEE %s: status %d: %s", errInstructionFailed, c, m.tee, r.Result.Status, r.Result.Log)
		}
		res = r
		return true, nil
	})
	if errors.Is(err, errTimeout) {
		return nil, fmt.Errorf("no %s result from %s in %s; run this again to wait longer", c, m.url, timeout)
	}
	if err != nil {
		return nil, err
	}
	stepOK(strings.ToLower(strings.ReplaceAll(string(c), "_", " ")), "signed by TEE %s, %s after asking", m.tee, since(start))
	return res, nil
}

// machinePaths writes the extension's active machine path list, and the one fce is making.
func (s *session) machinePaths(ctx context.Context, id *big.Int) error {
	ws, err := s.walletContracts()
	if err != nil {
		return err
	}
	nonce, paths, err := ws.activePaths(ctx, id)
	if err != nil {
		return err
	}
	if nonce == 0 {
		fmt.Println("machine paths: no list signed")
	} else {
		fmt.Printf("machine paths: list %d active, %d paths\n", nonce, len(paths))
		for _, p := range paths {
			fmt.Printf("      %s → %s\n", joinAddresses(p.SourceTeeIds), joinAddresses(p.DestinationTeeIds))
		}
	}
	if pp := s.rec.MachinePaths; pp != nil && pp.Nonce != nil {
		fmt.Printf("      being made: list %d\n", *pp.Nonce)
	}
	return nil
}
