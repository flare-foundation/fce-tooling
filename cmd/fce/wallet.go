package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	teetypes "github.com/flare-foundation/fcc-node/pkg/types"
	"github.com/flare-foundation/fce-tooling/internal/chain"
	"github.com/flare-foundation/fce-tooling/internal/machine"
	"github.com/flare-foundation/fce-tooling/internal/record"
	"github.com/flare-foundation/fce-tooling/internal/stack"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/extensiongovernance"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/extensionmanager"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/machinemanager"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/machinepathmanager"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/operationfees"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/ownerallowlist"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/walletbackupmanager"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/walletkeymanager"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/walletmanager"
	"github.com/flare-foundation/go-flare-common/pkg/contracts/tee/walletprojectmanager"
	"github.com/flare-foundation/go-flare-common/pkg/tee/op"
)

// The wallet statuses WalletManager reports.
const (
	walletCreated     = 1
	walletInitialized = 2
	walletProduction  = 3
	walletPaused      = 4
)

// The one kind of key fce sets up: an EVM key signing with deterministic ECDSA.
const (
	keyTypeEVM       = "EVM"
	signingAlgoECDSA = "keccak256-secp256k1-ecdsa"
)

// The subcommands of fce wallet; without one, it runs create, add-key and enable for one key.
var walletSubs = []string{"create", "add-key", "enable", "restore"}

type walletOpts struct {
	wallet, tee, proxy, name, from, to, key string
	timeout                                 time.Duration
	threshold                               uint64
	retry                                   bool
}

// txTimeout is how long a wallet command waits for each transaction without -timeout.
const txTimeout = 5 * time.Minute

func walletCmd(ctx context.Context, args []string) int {
	sub := ""
	if len(args) > 0 && slices.Contains(walletSubs, args[0]) {
		sub, args = args[0], args[1:]
	}
	var o walletOpts
	extra := func(fs *flag.FlagSet) {
		if sub == "add-key" || sub == "enable" {
			fs.StringVar(&o.wallet, "wallet", "", "the wallet's id; the one fce wallet is setting up if unset")
		}
		if sub == "restore" {
			fs.StringVar(&o.wallet, "wallet", "", "the wallet's id; the project's only wallet if unset")
			fs.StringVar(&o.from, "from", "", "the TEE holding the keys: an address, or the -name of a machine fce runs, "+stack.Default+" for the one run without")
			fs.StringVar(&o.to, "to", "", "the TEE to copy them to, a machine of the extension in production: an address, or a -name as -from takes")
			fs.StringVar(&o.key, "key", "", "the key's id; every key of the wallet -from holds and -to doesn't if unset")
			fs.DurationVar(&o.timeout, "timeout", 10*time.Minute, "how long to wait for each step: the nodes taking the machine path list, the backup, the restore")
		}
		if sub == "" || sub == "add-key" {
			fs.StringVar(&o.tee, "tee", "", "the TEE that generates the key, a machine of the extension in production; fce run's if unset")
			fs.StringVar(&o.proxy, "proxy", "", "the machine's proxy URL, in place of the one on chain")
			fs.DurationVar(&o.timeout, "timeout", 5*time.Minute, "how long to wait for the machine to generate the key, and for each transaction")
			fs.BoolVar(&o.retry, "retry", false, "give up the key asked of the TEE and not confirmed, and ask for a new one, paying the fee again")
		}
		if sub == "enable" {
			fs.Uint64Var(&o.threshold, "threshold", 1, "how many of the wallet's keys a signature needs")
		}
		if sub == "" || sub == "add-key" {
			nameFlag(fs, &o.name)
		}
	}
	name := "wallet"
	if sub != "" {
		name += " " + sub
	}
	return sessionCmd(ctx, name, args, true, extra, func(s *session) error {
		if err := s.setName(o.name); err != nil {
			return err
		}
		l, err := s.lock()
		if err != nil {
			return err
		}
		defer l.Close() //nolint:errcheck // the process ends soon after
		return s.wallet(ctx, sub, o)
	})
}

// lock takes the record's lock for the rest of the session, then reads the
// record again: another fce may have changed it since the session read it.
func (s *session) lock() (*record.Lock, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	l, err := record.TryLock(filepath.Join(cache, "fce", "locks"), s.path)
	if errors.Is(err, record.ErrLocked) {
		return nil, fmt.Errorf("another fce is working on %s (%w): let it finish, then run this again", s.relPath(), err)
	}
	if err != nil {
		return nil, err
	}
	if s.rec, err = record.Load(s.path); err != nil {
		l.Close() //nolint:errcheck,gosec // failing already
		return nil, err
	}
	return l, nil
}

// walletSession is a wallet command's contracts, on the session's chain.
type walletSession struct {
	*session
	em   *extensionmanager.ExtensionManager
	oa   *ownerallowlist.OwnerAllowlist
	wpm  *walletprojectmanager.WalletProjectManager
	wm   *walletmanager.WalletManager
	wkm  *walletkeymanager.WalletKeyManager
	mm   *machinemanager.MachineManagerCaller
	mpm  *machinepathmanager.MachinePathManager
	wbm  *walletbackupmanager.WalletBackupManager
	eg   *extensiongovernance.ExtensionGovernance
	fees *operationfees.OperationFeesCaller
	abis []*abi.ABI
	// txTimeout bounds the wait for each transaction
	txTimeout time.Duration
}

func (s *session) walletContracts() (*walletSession, error) {
	ws := &walletSession{session: s, txTimeout: txTimeout}
	var err error
	m, c := s.c.Manager, s.c.Client
	if ws.em, err = extensionmanager.NewExtensionManager(m, c); err != nil {
		return nil, err
	}
	if ws.oa, err = ownerallowlist.NewOwnerAllowlist(m, c); err != nil {
		return nil, err
	}
	if ws.wpm, err = walletprojectmanager.NewWalletProjectManager(m, c); err != nil {
		return nil, err
	}
	if ws.wm, err = walletmanager.NewWalletManager(m, c); err != nil {
		return nil, err
	}
	if ws.wkm, err = walletkeymanager.NewWalletKeyManager(m, c); err != nil {
		return nil, err
	}
	if ws.mm, err = machinemanager.NewMachineManagerCaller(m, c); err != nil {
		return nil, err
	}
	if ws.fees, err = operationfees.NewOperationFeesCaller(m, c); err != nil {
		return nil, err
	}
	if ws.mpm, err = machinepathmanager.NewMachinePathManager(m, c); err != nil {
		return nil, err
	}
	if ws.wbm, err = walletbackupmanager.NewWalletBackupManager(m, c); err != nil {
		return nil, err
	}
	if ws.eg, err = extensiongovernance.NewExtensionGovernance(m, c); err != nil {
		return nil, err
	}
	for _, md := range []*bind.MetaData{
		extensionmanager.ExtensionManagerMetaData, ownerallowlist.OwnerAllowlistMetaData, machinemanager.MachineManagerMetaData,
		walletprojectmanager.WalletProjectManagerMetaData, walletmanager.WalletManagerMetaData, walletkeymanager.WalletKeyManagerMetaData,
		machinepathmanager.MachinePathManagerMetaData, walletbackupmanager.WalletBackupManagerMetaData,
	} {
		if a, err := md.GetAbi(); err == nil {
			ws.abis = append(ws.abis, a)
		}
	}
	return ws, nil
}

// wallet runs fce wallet's subcommand sub, or, without one, sets up a wallet of
// one key: each step is skipped when done, so a rerun finishes what is left.
func (s *session) wallet(ctx context.Context, sub string, o walletOpts) error {
	id, err := s.extensionID()
	if err != nil {
		return err
	}
	walletFlag, err := parseID("wallet", o.wallet)
	if err != nil {
		return err
	}
	teeFlag, err := parseAddress("tee", o.tee)
	if err != nil {
		return err
	}
	if sub == "enable" && o.threshold == 0 {
		return errors.New("-threshold: at least 1")
	}
	ws, err := s.walletContracts()
	if err != nil {
		return err
	}
	if o.timeout > 0 {
		ws.txTimeout = o.timeout
	}
	keyType, err := chain.Bytes32(keyTypeEVM)
	if err != nil {
		return err
	}
	algo, err := chain.Bytes32(signingAlgoECDSA)
	if err != nil {
		return err
	}
	switch sub {
	case "create":
		walletID, err := ws.setup(ctx, id, keyType, algo, true)
		if err != nil {
			return err
		}
		fmt.Printf("wallet %s takes keys now: fce wallet add-key, once per key, then fce wallet enable\n", walletID)
		return nil
	case "add-key":
		walletID, err := ws.target(ctx, walletFlag)
		if err != nil {
			return err
		}
		m, err := ws.machine(ctx, id, teeFlag, o.proxy)
		if err != nil {
			return err
		}
		if err := ws.key(ctx, walletID, m, o.timeout, o.retry); err != nil {
			return err
		}
		return ws.describe(ctx, os.Stdout, walletID, "")
	case "enable":
		walletID, err := ws.target(ctx, walletFlag)
		if err != nil {
			return err
		}
		if err := ws.enable(ctx, walletID, o.threshold); err != nil {
			return err
		}
		return ws.describe(ctx, os.Stdout, walletID, "")
	case "restore":
		var key *uint64
		if o.key != "" {
			k, err := strconv.ParseUint(o.key, 10, 64)
			if err != nil {
				return fmt.Errorf("-key %q: a key id, a number", o.key)
			}
			key = &k
		}
		return ws.restore(ctx, id, walletFlag, key, o)
	}
	if done, err := ws.finished(ctx); done || err != nil {
		return err
	}
	// the machine first: without one, nothing is worth sending
	m, err := ws.machine(ctx, id, teeFlag, o.proxy)
	if err != nil {
		return err
	}
	walletID, err := ws.setup(ctx, id, keyType, algo, false)
	if err != nil {
		return err
	}
	info, err := ws.wkm.GetWalletKeysInfo(ws.call(ctx), walletID)
	if err != nil {
		return fmt.Errorf("reading the wallet's keys: %w", err)
	}
	if len(info.KeyIds) > 0 {
		stepOK("key", "%d confirmed already", len(info.KeyIds))
	} else if err := ws.key(ctx, walletID, m, o.timeout, o.retry); err != nil {
		return err
	}
	if err := ws.enable(ctx, walletID, 1); err != nil {
		return err
	}
	if err := ws.describe(ctx, os.Stdout, walletID, ""); err != nil {
		return err
	}
	if m.run {
		fmt.Println("its key lives as long as fce run's machine, unless fce wallet restore copies it to another first")
	}
	return nil
}

// finished reports whether fce wallet has nothing left to do: the wallet it
// was setting up is enabled, by an earlier run that stopped before the record
// forgot it, or outside fce, and is described and forgotten; or, with none in
// progress, the project has an enabled wallet already. So a rerun never pays
// for a second wallet.
func (ws *walletSession) finished(ctx context.Context) (bool, error) {
	p := ws.rec.WalletProject
	if p == nil {
		return false, nil
	}
	if p.Wallet == nil {
		return ws.enabledBefore(ctx)
	}
	w := *p.Wallet
	status, err := ws.wm.GetWalletStatus(ws.call(ctx), w)
	if err != nil {
		return false, fmt.Errorf("reading wallet %s's status: %w", w, err)
	}
	if status != walletProduction {
		return false, nil
	}
	if err := ws.describe(ctx, os.Stdout, w, ""); err != nil {
		return false, err
	}
	if err := ws.forget(w); err != nil {
		return false, err
	}
	fmt.Printf("wallet %s is enabled already, so the record forgets it; fce wallet create starts another\n", w)
	return true, nil
}

// enabledBefore describes the project's first enabled wallet, if any.
func (ws *walletSession) enabledBefore(ctx context.Context) (bool, error) {
	p := ws.rec.WalletProject
	if p.ID == nil {
		return false, nil
	}
	ids, err := ws.wm.GetProjectWalletIds(ws.call(ctx), *p.ID)
	if err != nil {
		return false, fmt.Errorf("reading the project's wallets: %w", err)
	}
	for _, w := range ids {
		status, err := ws.wm.GetWalletStatus(ws.call(ctx), w)
		if err != nil {
			return false, fmt.Errorf("reading wallet %s's status: %w", common.Hash(w), err)
		}
		if status != walletProduction {
			continue
		}
		if err := ws.describe(ctx, os.Stdout, w, ""); err != nil {
			return false, err
		}
		fmt.Printf("the project has wallet %s enabled already; fce wallet create starts another, fce wallet add-key adds a key\n", common.Hash(w))
		return true, nil
	}
	return false, nil
}

// parseID is the 32-byte id in flag name's value v; nil if v is empty.
func parseID(name, v string) (*common.Hash, error) {
	if v == "" {
		return nil, nil
	}
	b, err := hexutil.Decode(v)
	if err != nil || len(b) != common.HashLength {
		return nil, fmt.Errorf("-%s %q: a 32-byte id, 0x and 64 hex digits", name, v)
	}
	h := common.BytesToHash(b)
	return &h, nil
}

// parseAddress is the address in flag name's value v; nil if v is empty.
func parseAddress(name, v string) (*common.Address, error) {
	if v == "" {
		return nil, nil
	}
	if !common.IsHexAddress(v) {
		return nil, fmt.Errorf("-%s %q: an address", name, v)
	}
	a := common.HexToAddress(v)
	return &a, nil
}

// machineTarget is the machine that generates a key, and where its results are.
type machineTarget struct {
	tee, proxyID common.Address
	url          string
	// run is set for fce run's machine, whose stack check watches.
	run   bool
	check func() error
}

// machine is the TEE tee, or fce run's machine if tee is nil: a machine of the
// extension in production, with its proxy's URL from chain unless proxy is set.
func (ws *walletSession) machine(ctx context.Context, id *big.Int, tee *common.Address, proxy string) (machineTarget, error) {
	call := ws.call(ctx)
	var t machineTarget
	var st stack.Stack
	if tee == nil {
		s, state, err := ws.stack()
		if err != nil {
			return t, err
		}
		if state == nil || state.TeeID == nil || state.ProxyID == nil || state.URL == "" {
			return t, fmt.Errorf("no machine of %s is running on %s: fce run -detach first, or name a machine in production with -tee", ws.ext.Dir, ws.c.Name)
		}
		st = s
		t = machineTarget{tee: *state.TeeID, proxyID: *state.ProxyID, url: state.URL, run: true}
	} else {
		if ws.name != "" || ws.pinned {
			return t, errors.New("-tee and -name both name the machine: give one")
		}
		ext, err := ws.mm.GetExtensionId(call, *tee)
		if err != nil {
			return t, fmt.Errorf("reading TEE %s: %w", *tee, chain.Explain(err, ws.abis...))
		}
		if ext.Cmp(id) != 0 {
			return t, fmt.Errorf("TEE %s is a machine of extension %s, not %s", *tee, ext, id)
		}
		m, err := ws.mm.GetTeeMachine(call, *tee)
		if err != nil {
			return t, fmt.Errorf("reading TEE %s: %w", *tee, chain.Explain(err, ws.abis...))
		}
		t = machineTarget{tee: *tee, proxyID: m.TeeProxyId, url: m.Url}
		rs, err := ws.running()
		if err != nil {
			return t, err
		}
		for _, r := range rs {
			if r.State.TeeID != nil && *r.State.TeeID == *tee {
				st, t.run = r.Stack, true
			}
		}
	}
	t.check = func() error { return nil }
	if t.run {
		if err := alive(ctx, st); err != nil {
			return t, err
		}
		t.check = func() error { return alive(ctx, st) }
	}
	status, err := ws.mm.GetTeeMachineStatus(call, t.tee)
	if err != nil {
		return t, fmt.Errorf("reading TEE %s's status: %w", t.tee, err)
	}
	if status != statusProduction {
		return t, fmt.Errorf("TEE %s is %s, not in production: only a machine in production takes keys", t.tee, machineStatus(status))
	}
	if proxy != "" {
		t.url = proxy
	}
	stepOK("machine", "TEE %s, proxy %s", t.tee, t.url)
	return t, nil
}

func machineStatus(s uint8) string {
	if int(s) < len(machineStatuses) {
		return machineStatuses[s]
	}
	return fmt.Sprintf("status %d", s)
}

// setup takes a wallet as far as keys: the extension's wallet enablement, its
// project, then the wallet in progress or a new one, its admin and initialization.
// Unless another, a recorded wallet enabled already fails it.
func (ws *walletSession) setup(ctx context.Context, id *big.Int, keyType, algo [32]byte, another bool) (common.Hash, error) {
	if err := ws.enablement(ctx, id, keyType, algo); err != nil {
		return common.Hash{}, err
	}
	projectID, err := ws.project(ctx, id, keyType, algo)
	if err != nil {
		return common.Hash{}, err
	}
	walletID, err := ws.create(ctx, projectID, another)
	if err != nil {
		return common.Hash{}, err
	}
	return walletID, ws.initialize(ctx, walletID)
}

// target is wallet, or the wallet in progress if wallet is nil; a wallet of the extension's project.
func (ws *walletSession) target(ctx context.Context, wallet *common.Hash) (common.Hash, error) {
	p := ws.rec.WalletProject
	if p == nil || p.ID == nil {
		return common.Hash{}, fmt.Errorf("%s has no wallet project: fce wallet create first", ws.relPath())
	}
	if wallet == nil {
		if p.Wallet == nil {
			return common.Hash{}, fmt.Errorf("%s has no wallet being set up: fce wallet create, or -wallet", ws.relPath())
		}
		wallet = p.Wallet
	}
	project, err := ws.wm.GetWalletProjectId(ws.call(ctx), *wallet)
	if err != nil {
		return common.Hash{}, fmt.Errorf("reading wallet %s's project: %w", *wallet, err)
	}
	if common.Hash(project) != *p.ID {
		return common.Hash{}, fmt.Errorf("wallet %s isn't in the extension's wallet project %s", *wallet, *p.ID)
	}
	return *wallet, nil
}

// keyAddress is the EVM address of a wallet key's 64-byte public key, X ‖ Y.
func keyAddress(pub []byte) (common.Address, error) {
	if len(pub) != 64 {
		return common.Address{}, fmt.Errorf("the key's public key is %d bytes, not 64", len(pub))
	}
	k, err := crypto.UnmarshalPubkey(append([]byte{4}, pub...))
	if err != nil {
		return common.Address{}, fmt.Errorf("the key's public key: %w", err)
	}
	return crypto.PubkeyToAddress(*k), nil
}

// transact sends f's transaction and waits for it to be mined.
func (ws *walletSession) transact(ctx context.Context, what string, f func(*bind.TransactOpts) (*types.Transaction, error)) error {
	opts, err := ws.w.Opts(ctx, ws.c)
	if err != nil {
		return err
	}
	tx, err := f(opts)
	if err != nil {
		return fmt.Errorf("%s: %w", what, chain.Explain(err, ws.abis...))
	}
	if _, err := ws.wait(ctx, tx.Hash()); errors.Is(err, errNotMined) {
		return fmt.Errorf("%s: %w; once it is, run this again", what, err)
	} else if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// wait waits for transaction tx, failing with errNotMined after ws.txTimeout.
func (ws *walletSession) wait(ctx context.Context, tx common.Hash) (*types.Receipt, error) {
	wctx, cancel := context.WithTimeout(ctx, ws.txTimeout)
	defer cancel()
	r, err := ws.c.Wait(wctx, tx)
	if err != nil && ctx.Err() == nil && wctx.Err() != nil {
		return nil, fmt.Errorf("transaction %s %w after %s", tx, errNotMined, ws.txTimeout)
	}
	return r, err
}

// transactRecorded is transact for a transaction whose result is only in its
// receipt: *tx records it, saved before it is sent, so a later run finds it,
// with its signed bytes until it is mined, so a later run sends the same again
// rather than a second; a reverted one is forgotten, and a new one sent.
func (ws *walletSession) transactRecorded(ctx context.Context, what string, tx **common.Hash, save func() error, f func(*bind.TransactOpts) (*types.Transaction, error)) (*types.Receipt, error) {
	r := recorder{
		b: ws.c.Client, signer: types.LatestSignerForChainID(ws.c.ID), from: ws.w.Address,
		rec: ws.rec, save: save, wait: ws.wait, path: ws.relPath(),
	}
	return r.send(ctx, what, tx, func(nonce *uint64) (*types.Transaction, error) {
		opts, err := ws.w.Opts(ctx, ws.c)
		if err != nil {
			return nil, err
		}
		opts.NoSend = true
		if nonce != nil {
			opts.Nonce = new(big.Int).SetUint64(*nonce)
		}
		t, err := f(opts)
		if err != nil {
			return nil, chain.Explain(err, ws.abis...)
		}
		return t, nil
	})
}

// enablement lets the signer own wallet projects of the extension, with keys
// of keyType: ExtensionManager and OwnerAllowlist calls, the extension owner's
// only, and neither idempotent, so each is checked first.
func (ws *walletSession) enablement(ctx context.Context, id *big.Int, keyType, algo [32]byte) error {
	call := ws.call(ctx)
	ok, err := ws.em.IsSigningAlgoSupported(call, keyType, algo)
	if err != nil {
		return fmt.Errorf("reading the signing algorithms: %w", err)
	}
	if !ok {
		return fmt.Errorf("%s supports no %s keys signing with %s", ws.c.Name, keyTypeEVM, signingAlgoECDSA)
	}
	all, err := ws.oa.AllTeeWalletProjectOwnersAllowed(call, id)
	if err != nil {
		return fmt.Errorf("reading the wallet project owners: %w", err)
	}
	allowed, err := ws.oa.IsAllowedTeeWalletProjectOwner(call, id, ws.w.Address)
	if err != nil {
		return fmt.Errorf("reading the wallet project owners: %w", err)
	}
	if all || allowed {
		stepOK("wallet project owner", "%s (allowed already)", ws.w.Address)
	} else {
		if err := ws.owner(ctx, id); err != nil {
			return err
		}
		if err := ws.transact(ctx, "allowing the wallet project owner", func(o *bind.TransactOpts) (*types.Transaction, error) {
			return ws.oa.AddAllowedTeeWalletProjectOwners(o, id, []common.Address{ws.w.Address})
		}); err != nil {
			return err
		}
		stepOK("wallet project owner", "%s allowed", ws.w.Address)
	}
	supported, err := ws.em.IsKeyTypeSupported(call, id, keyType)
	if err != nil {
		return fmt.Errorf("reading the key types: %w", err)
	}
	if supported {
		stepOK("key type", "%s (supported already)", keyTypeEVM)
		return nil
	}
	if err := ws.owner(ctx, id); err != nil {
		return err
	}
	if err := ws.transact(ctx, "adding the key type", func(o *bind.TransactOpts) (*types.Transaction, error) {
		return ws.em.AddSupportedKeyTypes(o, id, [][32]byte{keyType})
	}); err != nil {
		return err
	}
	stepOK("key type", "%s supported", keyTypeEVM)
	return nil
}

// project is the extension's wallet project, created once and kept in the record.
func (ws *walletSession) project(ctx context.Context, id *big.Int, keyType, algo [32]byte) (common.Hash, error) {
	if ws.rec.WalletProject == nil {
		ws.rec.WalletProject = &record.WalletProject{KeyType: keyTypeEVM, SigningAlgo: signingAlgoECDSA}
	}
	p := ws.rec.WalletProject
	if p.KeyType != keyTypeEVM || p.SigningAlgo != signingAlgoECDSA {
		return common.Hash{}, fmt.Errorf("%s's wallet project is for %s keys signing with %s; fce sets up %s keys signing with %s", ws.relPath(), p.KeyType, p.SigningAlgo, keyTypeEVM, signingAlgoECDSA)
	}
	if p.ID != nil {
		call := ws.call(ctx)
		owner, err := ws.wpm.GetOwner(call, *p.ID)
		if err != nil {
			return common.Hash{}, fmt.Errorf("reading the project's owner: %w", err)
		}
		if owner != ws.w.Address {
			return common.Hash{}, fmt.Errorf("wallet project %s is owned by %s; sign with that account", *p.ID, owner)
		}
		ext, err := ws.wpm.GetExtensionId(call, *p.ID)
		if err != nil {
			return common.Hash{}, fmt.Errorf("reading the project's extension: %w", err)
		}
		if ext.Cmp(id) != 0 {
			return common.Hash{}, fmt.Errorf("wallet project %s is extension %s's, not %s", *p.ID, ext, id)
		}
		stepOK("wallet project", "%s (recorded)", *p.ID)
		return *p.ID, nil
	}
	r, err := ws.transactRecorded(ctx, "creating the wallet project", &p.CreateTx, ws.save, func(o *bind.TransactOpts) (*types.Transaction, error) {
		return ws.wpm.CreateProject(o, id, keyType, algo)
	})
	if err != nil {
		return common.Hash{}, err
	}
	for _, l := range r.Logs {
		if l.Address != ws.c.Manager {
			continue
		}
		if e, err := ws.wpm.ParseProjectCreated(*l); err == nil {
			h := common.Hash(e.ProjectId)
			p.ID = &h
			if err := ws.save(); err != nil {
				return common.Hash{}, err
			}
			stepOK("wallet project", "%s created, %s keys signing with %s", h, keyTypeEVM, signingAlgoECDSA)
			return h, nil
		}
	}
	return common.Hash{}, fmt.Errorf("creating the wallet project: transaction %s has no ProjectCreated event", *p.CreateTx)
}

// create is the wallet in progress, or a new one, kept in the record until it is
// enabled; a recorded wallet enabled already is forgotten if another, else fails.
func (ws *walletSession) create(ctx context.Context, projectID common.Hash, another bool) (common.Hash, error) {
	p := ws.rec.WalletProject
	if p.Wallet != nil {
		status, err := ws.wm.GetWalletStatus(ws.call(ctx), *p.Wallet)
		if err != nil {
			return common.Hash{}, fmt.Errorf("reading wallet %s's status: %w", *p.Wallet, err)
		}
		if status != walletProduction {
			stepOK("wallet", "%s (being set up)", *p.Wallet)
			return *p.Wallet, nil
		}
		if !another {
			return common.Hash{}, fmt.Errorf("wallet %s is enabled already; fce wallet create starts another", *p.Wallet)
		}
		p.Wallet = nil
		if err := ws.save(); err != nil {
			return common.Hash{}, err
		}
	}
	r, err := ws.transactRecorded(ctx, "creating the wallet", &p.CreateWalletTx, ws.save, func(o *bind.TransactOpts) (*types.Transaction, error) {
		return ws.wm.CreateWallet(o, projectID)
	})
	if err != nil {
		return common.Hash{}, err
	}
	for _, l := range r.Logs {
		if l.Address != ws.c.Manager {
			continue
		}
		if e, err := ws.wm.ParseWalletCreated(*l); err == nil {
			h := common.Hash(e.WalletId)
			// cleared, or the next wallet would find this one's receipt
			p.Wallet, p.CreateWalletTx = &h, nil
			if err := ws.save(); err != nil {
				return common.Hash{}, err
			}
			stepOK("wallet", "%s created", h)
			return h, nil
		}
	}
	return common.Hash{}, fmt.Errorf("creating the wallet: transaction %s has no WalletCreated event", *p.CreateWalletTx)
}

// initialize makes the signer the wallet's only admin, of threshold 1, with no
// cosigners, confirms it, and closes the initialization, so the wallet takes keys.
func (ws *walletSession) initialize(ctx context.Context, walletID common.Hash) error {
	call := ws.call(ctx)
	status, err := ws.wm.GetWalletStatus(call, walletID)
	if err != nil {
		return fmt.Errorf("reading the wallet's status: %w", err)
	}
	switch status {
	case walletCreated:
	case walletInitialized:
		stepOK("admins", "set (initialized already)")
		return nil
	case walletProduction:
		stepOK("admins", "set (enabled already)")
		return nil
	default:
		return fmt.Errorf("wallet %s has status %d, not created, initialized or enabled", walletID, status)
	}
	a, err := ws.wm.GetWalletAdminsAndThreshold(call, walletID)
	if err != nil {
		return fmt.Errorf("reading the wallet's admins: %w", err)
	}
	switch {
	case len(a.Admins) == 0:
		x, y := ws.w.PublicKey()
		if err := ws.transact(ctx, "setting the admins", func(o *bind.TransactOpts) (*types.Transaction, error) {
			return ws.wm.SetAdmins(o, walletID, []walletmanager.PublicKey{{X: x, Y: y}}, 1)
		}); err != nil {
			return err
		}
	case !slices.Equal(a.Admins, []common.Address{ws.w.Address}):
		return fmt.Errorf("wallet %s's admins are %s; fce confirms only its signer's", walletID, joinAddresses(a.Admins))
	}
	// idempotent, and nothing reads a confirmation back
	if err := ws.transact(ctx, "confirming the admin", func(o *bind.TransactOpts) (*types.Transaction, error) {
		return ws.wm.ConfirmAdmin(o, walletID)
	}); err != nil {
		return err
	}
	if err := ws.transact(ctx, "closing the initialization", func(o *bind.TransactOpts) (*types.Transaction, error) {
		return ws.wm.CloseWalletInitialization(o, walletID)
	}); err != nil {
		return err
	}
	stepOK("admins", "%s, threshold 1, confirmed; no cosigners", ws.w.Address)
	return nil
}

// key has machine m generate a key of the wallet and confirms it, unless m holds
// one already; retry gives up the key asked of m before, if any, for a new one.
func (ws *walletSession) key(ctx context.Context, walletID common.Hash, m machineTarget, timeout time.Duration, retry bool) error {
	call := ws.call(ctx)
	status, err := ws.wm.GetWalletStatus(call, walletID)
	if err != nil {
		return fmt.Errorf("reading wallet %s's status: %w", walletID, err)
	}
	switch status {
	case walletInitialized:
	case walletProduction:
		return fmt.Errorf("wallet %s is enabled: it takes no more keys", walletID)
	default:
		return fmt.Errorf("wallet %s isn't initialized: fce wallet create first", walletID)
	}
	if err := ws.prune(ctx); err != nil {
		return err
	}
	p := ws.rec.WalletProject
	match := func(k record.PendingKey) bool { return k.Wallet == walletID && k.TEE == m.tee }
	drop := func() error {
		n := len(p.Keys)
		if p.Keys = slices.DeleteFunc(p.Keys, match); len(p.Keys) == n {
			return nil
		}
		return ws.save()
	}
	info, err := ws.wkm.GetWalletKeysInfo(call, walletID)
	if err != nil {
		return fmt.Errorf("reading the wallet's keys: %w", err)
	}
	for _, k := range info.KeyIds {
		holders, err := ws.wkm.GetWalletKeyTeeIds(call, walletID, k)
		if err != nil {
			return fmt.Errorf("reading key %d's holders: %w", k, err)
		}
		if slices.Contains(holders, m.tee) {
			stepOK("key", "%d, held by TEE %s (confirmed already)", k, m.tee)
			return drop()
		}
	}
	i := slices.IndexFunc(p.Keys, match)
	if retry && i >= 0 {
		// an addKey not yet mined would make a second key: finish it first
		if k := p.Keys[i]; k.KeyID != nil && k.Instruction != nil {
			fmt.Printf("      -retry: giving up key %d on TEE %s\n", *k.KeyID, m.tee)
			if err := drop(); err != nil {
				return err
			}
			i = -1
		} else {
			fmt.Printf("      -retry: TEE %s's addKey isn't through yet; finishing it\n", m.tee)
		}
	}
	if i < 0 {
		p.Keys = append(p.Keys, record.PendingKey{Wallet: walletID, TEE: m.tee})
		i = len(p.Keys) - 1
	}
	keyID, instruction, err := ws.addKey(ctx, &p.Keys[i], walletID, m.tee)
	if err != nil {
		return err
	}
	err = ws.confirm(ctx, m, walletID, keyID, instruction, timeout)
	if _, ok := errors.AsType[signedFailureError](err); ok {
		if derr := drop(); derr != nil {
			return derr
		}
	}
	if err != nil {
		return err
	}
	return drop()
}

// prune forgets the pending keys that can no longer be confirmed: their wallet
// is no longer initialized, or their TEE is banned. A TEE suspended or paused
// may return to production, so its key is kept for a later run.
func (ws *walletSession) prune(ctx context.Context) error {
	p := ws.rec.WalletProject
	call := ws.call(ctx)
	var kept []record.PendingKey
	for _, k := range p.Keys {
		status, err := ws.wm.GetWalletStatus(call, k.Wallet)
		if err != nil {
			return fmt.Errorf("reading wallet %s's status: %w", k.Wallet, err)
		}
		tee, err := ws.mm.GetTeeMachineStatus(call, k.TEE)
		if err != nil {
			return fmt.Errorf("reading TEE %s's status: %w", k.TEE, err)
		}
		switch {
		case status != walletInitialized:
			fmt.Printf("      forgetting wallet %s's key on TEE %s: the wallet takes no more keys\n", k.Wallet, k.TEE)
		case tee == statusBanned:
			fmt.Printf("      forgetting wallet %s's key on TEE %s: the TEE is banned, so its key can't be confirmed\n", k.Wallet, k.TEE)
		case tee != statusProduction:
			fmt.Printf("      keeping wallet %s's key on TEE %s for later: the TEE is %s, and may return to production\n", k.Wallet, k.TEE, machineStatus(tee))
			kept = append(kept, k)
		default:
			kept = append(kept, k)
		}
	}
	if len(kept) == len(p.Keys) {
		return nil
	}
	p.Keys = kept
	return ws.save()
}

// addKey has TEE tee generate a key of the wallet, paying the KEY_GENERATE
// instruction's fee; k keeps the transaction and what its receipt names.
func (ws *walletSession) addKey(ctx context.Context, k *record.PendingKey, walletID common.Hash, tee common.Address) (uint64, common.Hash, error) {
	if k.KeyID != nil && k.Instruction != nil {
		stepOK("key", "%d on TEE %s (asked already)", *k.KeyID, tee)
		return *k.KeyID, *k.Instruction, nil
	}
	fee, err := ws.fees.CalculateFeeByTeeIds(ws.call(ctx), op.Wallet.Hash(), op.KeyGenerate.Hash(), []common.Address{tee})
	if err != nil {
		return 0, common.Hash{}, fmt.Errorf("reading the fee of %s %s: %w", op.Wallet, op.KeyGenerate, err)
	}
	r, err := ws.transactRecorded(ctx, "adding the key", &k.AddKeyTx, ws.save, func(o *bind.TransactOpts) (*types.Transaction, error) {
		o.Value = fee
		return ws.wkm.AddKey(o, tee, walletID, ws.w.Address)
	})
	if err != nil {
		return 0, common.Hash{}, err
	}
	var keyID *uint64
	var instruction *common.Hash
	for _, l := range r.Logs {
		if l.Address != ws.c.Manager {
			continue
		}
		if e, err := ws.wkm.ParseWalletKeyAdded(*l); err == nil && e.TeeId == tee && common.Hash(e.WalletId) == walletID {
			keyID = &e.KeyId
		}
		if e, err := ws.wkm.ParseTeeInstructionsSent(*l); err == nil && common.Hash(e.OpType) == op.Wallet.Hash() && common.Hash(e.OpCommand) == op.KeyGenerate.Hash() {
			h := common.Hash(e.InstructionId)
			instruction = &h
		}
	}
	if keyID == nil || instruction == nil {
		return 0, common.Hash{}, fmt.Errorf("adding the key: transaction %s has no WalletKeyAdded or KEY_GENERATE event", *k.AddKeyTx)
	}
	k.KeyID, k.Instruction = keyID, instruction
	if err := ws.save(); err != nil {
		return 0, common.Hash{}, err
	}
	stepOK("key", "%d on TEE %s, fee %s wei; instruction %s", *keyID, tee, fee, *instruction)
	return *keyID, *instruction, nil
}

// signedFailureError is a KEY_GENERATE result the TEE signed and failed: final,
// unlike fcc-proxy's unsigned decline, which a proxy can fake.
type signedFailureError struct{ error }

// confirm waits for machine m's KEY_GENERATE result and confirms the key with its proof.
func (ws *walletSession) confirm(ctx context.Context, m machineTarget, walletID common.Hash, keyID uint64, instruction common.Hash, timeout time.Duration) error {
	res, err := ws.result(ctx, m, instruction, op.KeyGenerate, timeout)
	if errors.Is(err, errInstructionFailed) {
		res, err = ws.keyFailed(ctx, m, instruction, err)
	}
	if err != nil {
		return err
	}
	proof, sig, err := machine.KeyProof(res.Result.Data, ws.c.ID.Uint64(), m.tee)
	if err != nil {
		return err
	}
	if proof.TeeId != m.tee || common.Hash(proof.WalletId) != walletID || proof.KeyId != keyID || proof.Restored {
		return fmt.Errorf("the key's proof is for TEE %s's wallet %x key %d (restored %t), not this one", proof.TeeId, proof.WalletId, proof.KeyId, proof.Restored)
	}
	if err := ws.transact(ctx, "confirming the key", func(o *bind.TransactOpts) (*types.Transaction, error) {
		return ws.wkm.ConfirmKey(o, proof, sig)
	}); err != nil {
		return err
	}
	stepOK("key confirmed", "%d, held by TEE %s", keyID, m.tee)
	return nil
}

// keyFailed sorts out a failed KEY_GENERATE by its result: a signedFailureError
// if the TEE signed it; the TEE's success if it replaced fcc-proxy's decline.
func (ws *walletSession) keyFailed(ctx context.Context, m machineTarget, instruction common.Hash, failed error) (*teetypes.ActionResponse, error) {
	const kept = "%w\n%s, so fce keeps the key: run this again, or with -retry to give it up and ask for a new one, paying the fee again"
	r, err := machine.New(m.url, 30*time.Second).Result(ctx, instruction, teetypes.Threshold)
	switch {
	case err != nil:
		return nil, fmt.Errorf(kept, failed, "the result can't be read again to check who signed it")
	case machine.Declined(r):
		return nil, fmt.Errorf(kept, failed, "the decline is fcc-proxy's, unsigned")
	case machine.Verify(r, ws.c.ID.Uint64(), m.tee, m.proxyID) != nil:
		return nil, fmt.Errorf(kept, failed, "the result isn't the TEE's")
	case r.Result.Status == 1:
		return r, nil
	}
	return nil, signedFailureError{fmt.Errorf("%w\nthe TEE signed the failure, so fce forgets the key; run this again to ask for a new one, paying the fee again", failed)}
}

// enable sets the wallet's multisig threshold and takes it to production; the
// record then forgets it.
func (ws *walletSession) enable(ctx context.Context, walletID common.Hash, threshold uint64) error {
	call := ws.call(ctx)
	status, err := ws.wm.GetWalletStatus(call, walletID)
	if err != nil {
		return fmt.Errorf("reading the wallet's status: %w", err)
	}
	switch status {
	case walletProduction:
		stepOK("enabled", "%s (enabled already)", walletID)
		return ws.forget(walletID)
	case walletInitialized:
	default:
		return fmt.Errorf("wallet %s isn't initialized: fce wallet create first", walletID)
	}
	info, err := ws.wkm.GetWalletKeysInfo(call, walletID)
	if err != nil {
		return fmt.Errorf("reading the wallet's keys: %w", err)
	}
	if uint64(len(info.KeyIds)) < threshold {
		return fmt.Errorf("wallet %s has %d confirmed keys, fewer than the threshold %d: fce wallet add-key first", walletID, len(info.KeyIds), threshold)
	}
	if info.MultisigThreshold != threshold {
		if err := ws.transact(ctx, "setting the multisig threshold", func(o *bind.TransactOpts) (*types.Transaction, error) {
			return ws.wkm.SetMultisigThreshold(o, walletID, threshold)
		}); err != nil {
			return err
		}
	}
	stepOK("multisig threshold", "%d of %d keys", threshold, len(info.KeyIds))
	if err := ws.transact(ctx, "enabling the wallet", func(o *bind.TransactOpts) (*types.Transaction, error) {
		return ws.wm.EnableWallet(o, walletID)
	}); err != nil {
		return err
	}
	stepOK("enabled", "%s in production", walletID)
	return ws.forget(walletID)
}

// forget drops an enabled wallet from the record: it takes no more keys.
func (ws *walletSession) forget(walletID common.Hash) error {
	p := ws.rec.WalletProject
	n := len(p.Keys)
	p.Keys = slices.DeleteFunc(p.Keys, func(k record.PendingKey) bool { return k.Wallet == walletID })
	if p.Wallet == nil || *p.Wallet != walletID {
		if len(p.Keys) == n {
			return nil
		}
	} else {
		p.Wallet = nil
	}
	return ws.save()
}

// describe writes the wallet's status, threshold and keys, each with its
// holders and their machines' statuses, each line after indent.
func (ws *walletSession) describe(ctx context.Context, w io.Writer, walletID common.Hash, indent string) error {
	call := ws.call(ctx)
	status, err := ws.wm.GetWalletStatus(call, walletID)
	if err != nil {
		return fmt.Errorf("reading wallet %s's status: %w", walletID, err)
	}
	info, err := ws.wkm.GetWalletKeysInfo(call, walletID)
	if err != nil {
		return fmt.Errorf("reading wallet %s's keys: %w", walletID, err)
	}
	fmt.Fprintf(w, "%swallet %s: %s, threshold %d of %d keys\n", indent, walletID, walletStatus(status), info.MultisigThreshold, len(info.KeyIds)) //nolint:errcheck // stdout
	for _, k := range info.KeyIds {
		pub, err := ws.wkm.GetWalletKeyPublicKey(call, walletID, k)
		if err != nil {
			return fmt.Errorf("reading key %d: %w", k, err)
		}
		key := fmt.Sprintf("public key %#x", pub)
		if addr, err := keyAddress(pub); err == nil {
			key = fmt.Sprintf("address %s, %s", addr, key)
		}
		holders, err := ws.wkm.GetWalletKeyTeeIds(call, walletID, k)
		if err != nil {
			return fmt.Errorf("reading key %d's holders: %w", k, err)
		}
		held := make([]string, 0, len(holders))
		for _, h := range holders {
			s, err := ws.mm.GetTeeMachineStatus(call, h)
			if err != nil {
				return fmt.Errorf("reading TEE %s's status: %w", h, err)
			}
			held = append(held, fmt.Sprintf("%s (%s)", h, machineStatus(s)))
		}
		if len(held) == 0 {
			held = append(held, "no TEE: the key is lost")
		}
		fmt.Fprintf(w, "%s  key %d: %s, held by %s\n", indent, k, key, strings.Join(held, ", ")) //nolint:errcheck // stdout
	}
	return nil
}

func walletStatus(s uint8) string {
	switch s {
	case walletCreated:
		return "created"
	case walletInitialized:
		return "initialized, taking keys"
	case walletProduction:
		return "enabled"
	case walletPaused:
		return "paused"
	}
	return fmt.Sprintf("status %d", s)
}

// wallets writes the extension's wallet project, its wallets, their keys and
// holders, as the chain has them, and the keys the record still waits for.
func (s *session) wallets(ctx context.Context) error {
	p := s.rec.WalletProject
	if p == nil || p.ID == nil {
		fmt.Println("wallet project: none recorded")
		return nil
	}
	ws, err := s.walletContracts()
	if err != nil {
		return err
	}
	owner, err := ws.wpm.GetOwner(s.call(ctx), *p.ID)
	if err != nil {
		return fmt.Errorf("reading the wallet project's owner: %w", err)
	}
	ids, err := ws.wm.GetProjectWalletIds(s.call(ctx), *p.ID)
	if err != nil {
		return fmt.Errorf("reading the wallet project's wallets: %w", err)
	}
	fmt.Printf("wallet project %s, %s keys signing with %s, owner %s: %d wallets\n", *p.ID, p.KeyType, p.SigningAlgo, owner, len(ids))
	for _, id := range ids {
		if err := ws.describe(ctx, os.Stdout, id, "      "); err != nil {
			return err
		}
	}
	if p.Wallet != nil {
		fmt.Printf("      being set up: wallet %s\n", *p.Wallet)
	}
	for _, k := range p.Keys {
		key := "asked"
		if k.KeyID != nil {
			key = fmt.Sprintf("key %d", *k.KeyID)
		}
		fmt.Printf("      waiting: wallet %s, %s on TEE %s\n", k.Wallet, key, k.TEE)
	}
	for _, r := range p.Restores {
		fmt.Printf("      restoring: wallet %s key %d from TEE %s to TEE %s\n", r.Wallet, r.KeyID, r.From, r.To)
	}
	return nil
}
