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
	teetypes "github.com/flare-foundation/fcc-node/pkg/types"
	"github.com/flare-foundation/fce-tooling/internal/machine"
	"github.com/flare-foundation/fce-tooling/internal/record"
	"github.com/flare-foundation/fce-tooling/internal/stack"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/system"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/machinepathmanager"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/walletbackupmanager"
	"github.com/flare-foundation/go-flare-common/pkg/tee/op"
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
	}
	return ws.describe(ctx, os.Stdout, walletID, "")
}

// ref is the machine flag name's value v names: a TEE's address, or the -name
// of a machine fce runs, stack.Default for the one run without.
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
	call := ws.call(ctx)
	ok, err := ws.mpm.IsMachinePathValid(call, id, from.tee, to.tee)
	if err != nil {
		return fmt.Errorf("reading the machine paths: %w", err)
	}
	var nonce uint64
	if ok {
		if nonce, _, err = ws.activePaths(ctx, id); err != nil {
			return err
		}
		stepOK("machine paths", "list %d lets TEE %s's keys go to TEE %s", nonce, from.tee, to.tee)
	} else if nonce, err = ws.newPaths(ctx, id, from.tee, to.tee); err != nil {
		return err
	}
	return ws.waitPaths(ctx, nonce, timeout, from, to)
}

// activePaths is the extension's active machine path list, the latest signed, and its paths; 0 if none is.
func (ws *walletSession) activePaths(ctx context.Context, id *big.Int) (uint64, []machinepathmanager.IMachinePathManagerMachinePath, error) {
	call := ws.call(ctx)
	count, err := ws.mpm.GetMachinePathListsCount(call, id)
	if err != nil {
		return 0, nil, fmt.Errorf("reading the machine path lists: %w", err)
	}
	// active is the highest signed: no getter that doesn't revert without one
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

func hasPath(paths []machinepathmanager.IMachinePathManagerMachinePath, from, to common.Address) bool {
	return slices.ContainsFunc(paths, func(p machinepathmanager.IMachinePathManagerMachinePath) bool {
		return slices.Contains(p.SourceTeeIds, from) && slices.Contains(p.DestinationTeeIds, to)
	})
}

// newPaths makes, signs and activates a machine path list of the active one's
// paths and from → to, resuming the one an earlier run left in the record.
func (ws *walletSession) newPaths(ctx context.Context, id *big.Int, from, to common.Address) (uint64, error) {
	call := ws.call(ctx)
	// a list fce can't sign isn't worth paying for
	g, err := latestGovernance(ctx, ws.eg, id)
	if err != nil {
		return 0, err
	}
	if g == nil || !slices.Contains(g.Signers, ws.w.Address) {
		return 0, fmt.Errorf("no machine path list lets TEE %s's keys go to TEE %s, and only the governance's signers can sign a new one; %s is none of them: fce governance with it, before fce run, since machines attest the governance they start with", from, to, ws.w.Address)
	}
	if pp := ws.rec.MachinePaths; pp != nil && pp.Nonce != nil {
		list, err := ws.mpm.GetMachinePathList(call, id, new(big.Int).SetUint64(*pp.Nonce))
		if err != nil {
			return 0, fmt.Errorf("reading machine path list %d: %w", *pp.Nonce, err)
		}
		if len(list.Paths) > 0 && !hasPath(list.Paths, from, to) {
			fmt.Printf("      leaving machine path list %d, an earlier run's, for another pair\n", *pp.Nonce)
			ws.rec.MachinePaths = nil
		}
	}
	if ws.rec.MachinePaths == nil {
		ws.rec.MachinePaths = &record.PendingPaths{}
	}
	pp := ws.rec.MachinePaths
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
	list, err := ws.mpm.GetMachinePathList(call, id, n)
	if err != nil {
		return 0, fmt.Errorf("reading machine path list %d: %w", nonce, err)
	}
	if len(list.Paths) == 0 {
		_, active, err := ws.activePaths(ctx, id)
		if err != nil {
			return 0, err
		}
		paths := append(active, machinepathmanager.IMachinePathManagerMachinePath{SourceTeeIds: []common.Address{from}, DestinationTeeIds: []common.Address{to}})
		if err := ws.transact(ctx, "adding the machine paths", func(o *bind.TransactOpts) (*types.Transaction, error) {
			return ws.mpm.AddMachinePaths(o, id, n, paths)
		}); err != nil {
			return 0, err
		}
		stepOK("machine paths", "list %d: TEE %s → TEE %s, and the %d paths of the active list", nonce, from, to, len(active))
	}
	finalized, err := ws.mpm.IsMachinePathListFinalized(call, id, n)
	if err != nil {
		return 0, fmt.Errorf("reading machine path list %d: %w", nonce, err)
	}
	if !finalized {
		if err := ws.transact(ctx, "finalizing the machine path list", func(o *bind.TransactOpts) (*types.Transaction, error) {
			return ws.mpm.FinalizeMachinePathList(o, id, n)
		}); err != nil {
			return 0, err
		}
	}
	if err := ws.signPaths(ctx, id, n); err != nil {
		return 0, err
	}
	ws.rec.MachinePaths = nil
	return nonce, ws.save()
}

// signPaths signs machine path list n as the governance's signer, unless it
// is signed already; it fails while the list needs other signers too.
func (ws *walletSession) signPaths(ctx context.Context, id, n *big.Int) error {
	call := ws.call(ctx)
	signed, err := ws.mpm.IsMachinePathListSigned(call, id, n)
	if err != nil {
		return fmt.Errorf("reading machine path list %s: %w", n, err)
	}
	if signed {
		stepOK("machine paths", "list %s signed (already)", n)
		return nil
	}
	h, err := ws.mpm.GetMachinePathListMessageHash(call, id, n)
	if err != nil {
		return fmt.Errorf("reading machine path list %s: %w", n, err)
	}
	g, err := latestGovernance(ctx, ws.eg, id)
	if err != nil {
		return err
	}
	if g == nil || !slices.Contains(g.Signers, ws.w.Address) {
		return fmt.Errorf("machine path list %s waits for the governance's signatures, over message hash %x, with signMachinePathList; %s is none of its signers", n, h, ws.w.Address)
	}
	sig, err := ws.w.SignHash(accounts.TextHash(h[:]))
	if err != nil {
		return err
	}
	err = ws.transact(ctx, "signing the machine path list", func(o *bind.TransactOpts) (*types.Transaction, error) {
		return ws.mpm.SignMachinePathList(o, id, n, machinepathmanager.Signature{V: sig[64] + 27, R: [32]byte(sig[:32]), S: [32]byte(sig[32:64])})
	})
	if err != nil && !strings.Contains(err.Error(), "SignerAlreadySigned") {
		return err
	}
	if signed, err = ws.mpm.IsMachinePathListSigned(call, id, n); err != nil {
		return fmt.Errorf("reading machine path list %s: %w", n, err)
	}
	if !signed {
		return fmt.Errorf("machine path list %s, signed by %s, waits for more of the governance's signatures (threshold %d), over message hash %x, with signMachinePathList; then run this again", n, ws.w.Address, g.SignersThreshold, h)
	}
	stepOK("machine paths", "list %s signed by %s; active", n, ws.w.Address)
	return nil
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

// pruneRestores forgets the pending restores that can no longer finish: a TEE of theirs is no longer in production.
func (ws *walletSession) pruneRestores(ctx context.Context) error {
	p := ws.rec.WalletProject
	call := ws.call(ctx)
	var kept []record.PendingRestore
	for _, r := range p.Restores {
		gone := ""
		for _, t := range []common.Address{r.From, r.To} {
			s, err := ws.mm.GetTeeMachineStatus(call, t)
			if err != nil {
				return fmt.Errorf("reading TEE %s's status: %w", t, err)
			}
			if s != statusProduction && gone == "" {
				gone = fmt.Sprintf("TEE %s is %s", t, machineStatus(s))
			}
		}
		if gone != "" {
			fmt.Printf("      forgetting wallet %s's key %d from TEE %s to TEE %s: %s\n", r.Wallet, r.KeyID, r.From, r.To, gone)
			continue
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
	if err := ws.transact(ctx, "confirming the restored key", func(o *bind.TransactOpts) (*types.Transaction, error) {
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

// directRestore has TEE r.To restore the backup id, paying KEY_DIRECT_RESTORE's fee, unless r has asked already.
func (ws *walletSession) directRestore(ctx context.Context, r *record.PendingRestore, to machineTarget, id walletbackupmanager.IWalletBackupManagerBackupId) error {
	if r.RestoreInstruction != nil {
		stepOK("restore", "key %d on TEE %s (asked already); instruction %s", r.KeyID, to.tee, *r.RestoreInstruction)
		return nil
	}
	epoch, err := ws.rewardEpoch(ctx)
	if err != nil {
		return err
	}
	if uint64(id.RewardEpochId)+1 < epoch {
		return fmt.Errorf("%w: reward epoch %d, now %d", errStaleBackup, id.RewardEpochId, epoch)
	}
	fee, err := ws.fees.CalculateFeeByTeeIds(ws.call(ctx), op.Wallet.Hash(), op.KeyDirectRestore.Hash(), []common.Address{r.To})
	if err != nil {
		return fmt.Errorf("reading the fee of %s %s: %w", op.Wallet, op.KeyDirectRestore, err)
	}
	rc, err := ws.transactRecorded(ctx, "restoring the key", &r.RestoreTx, ws.save, func(o *bind.TransactOpts) (*types.Transaction, error) {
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
	stepOK("restore", "key %d on TEE %s, fee %s wei; instruction %s", r.KeyID, to.tee, fee, *r.RestoreInstruction)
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
