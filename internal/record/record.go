// Package record reads and writes an extension's deployment record: what fce
// deployed and registered on one chain, kept in the fork next to its code.
package record

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
)

// Dir is the directory, in an extension's directory, that holds its records.
const Dir = "deployments"

// Record is an extension's deployment on one chain.
type Record struct {
	ChainID uint64 `json:"chainId"`
	// FlareTeeManager is the FlareTeeManager the extension is registered at.
	FlareTeeManager common.Address `json:"flareTeeManager"`
	// Deployer deployed and registered the extension, so first owned it.
	Deployer          common.Address  `json:"deployer"`
	InstructionSender common.Address  `json:"instructionSender"`
	StateVerifier     *common.Address `json:"stateVerifier,omitempty"`
	// RegisterTx is ExtensionManager.register's transaction, recorded, signed, before it is sent.
	RegisterTx  *common.Hash `json:"registerTx,omitempty"`
	ExtensionID *uint64      `json:"extensionId,omitempty"`
	Versions    []Version    `json:"versions,omitempty"`
	Governance  *Governance  `json:"governance,omitempty"`
	// WalletProject is the extension's wallet project, by fce wallet.
	WalletProject *WalletProject `json:"walletProject,omitempty"`
	// MachinePaths is the machine path list fce wallet restore is making, until it is signed.
	MachinePaths *PendingPaths `json:"machinePaths,omitempty"`
	// SignedTxs are the signed bytes, by hash, of the recorded transactions above, kept from
	// before they are sent until mined, so a rerun sends the same one again, not a second.
	SignedTxs map[common.Hash]hexutil.Bytes `json:"signedTxs,omitempty"`
}

// PendingPaths is the machine path list fce wallet restore is making, and its transactions.
type PendingPaths struct {
	// Paths are the active list's paths, then the pair to restore between, in the order fce adds them.
	Paths []struct {
		SourceTeeIds      []common.Address `json:"sourceTeeIds"`
		DestinationTeeIds []common.Address `json:"destinationTeeIds"`
	} `json:"paths,omitempty"`
	// Base is the nonce of the active list Paths start with.
	Base     *uint64      `json:"base,omitempty"`
	CreateTx *common.Hash `json:"createTx,omitempty"`
	// Nonce is the list's, from CreateTx's receipt.
	Nonce      *uint64      `json:"nonce,omitempty"`
	AddTx      *common.Hash `json:"addTx,omitempty"`
	FinalizeTx *common.Hash `json:"finalizeTx,omitempty"`
	SignTx     *common.Hash `json:"signTx,omitempty"`
}

// Version is a code hash the extension allows, by ExtensionManager.addTeeVersion.
type Version struct {
	Version   string      `json:"version"`
	CodeHash  common.Hash `json:"codeHash"`
	Platforms []string    `json:"platforms"`
	// Disabled are the platforms ExtensionManager.disableCodeHashPlatforms disabled it on, for good.
	Disabled []string `json:"disabled,omitempty"`
	// Commit is the fork's commit the image was built from; empty for a test version, or a build
	// with uncommitted changes.
	Commit string `json:"commit,omitempty"`
}

// Governance is the extension's TEE governance, by ExtensionGovernance.setNewTeeGovernance.
type Governance struct {
	Signers   []common.Address `json:"signers"`
	Threshold uint64           `json:"threshold"`
}

// WalletProject is the extension's wallet project, by WalletProjectManager.createProject, and
// what fce wallet sent and hasn't finished; its key type and signing algorithm are fixed for good.
type WalletProject struct {
	// CreateTx is createProject's transaction, recorded before it is mined: the id is only in its receipt.
	CreateTx    *common.Hash `json:"createTx,omitempty"`
	ID          *common.Hash `json:"id,omitempty"`
	KeyType     string       `json:"keyType"`
	SigningAlgo string       `json:"signingAlgo"`
	// CreateWalletTx is createWallet's transaction, recorded before it is mined.
	CreateWalletTx *common.Hash `json:"createWalletTx,omitempty"`
	// Wallet is the wallet fce wallet is setting up, until it is enabled.
	Wallet *common.Hash `json:"wallet,omitempty"`
	// Keys are the keys asked for and not yet confirmed.
	Keys []PendingKey `json:"keys,omitempty"`
	// Restores are the keys being copied to another TEE and not yet confirmed there.
	Restores []PendingRestore `json:"restores,omitempty"`
}

// PendingRestore is a key being copied from TEE From to TEE To: the transactions that back it
// up, restore and confirm it, and the instructions the backup's and restore's receipts name.
type PendingRestore struct {
	Wallet             common.Hash    `json:"wallet"`
	KeyID              uint64         `json:"keyId"`
	From               common.Address `json:"from"`
	To                 common.Address `json:"to"`
	BackupTx           *common.Hash   `json:"backupTx,omitempty"`
	BackupInstruction  *common.Hash   `json:"backupInstruction,omitempty"`
	RestoreTx          *common.Hash   `json:"restoreTx,omitempty"`
	RestoreInstruction *common.Hash   `json:"restoreInstruction,omitempty"`
	ConfirmTx          *common.Hash   `json:"confirmTx,omitempty"`
}

// PendingKey is a key a TEE was asked to generate: addKey's transaction, and the key id and
// KEY_GENERATE instruction its receipt names.
type PendingKey struct {
	Wallet      common.Hash    `json:"wallet"`
	TEE         common.Address `json:"tee"`
	AddKeyTx    *common.Hash   `json:"addKeyTx,omitempty"`
	KeyID       *uint64        `json:"keyId,omitempty"`
	Instruction *common.Hash   `json:"instruction,omitempty"`
}

// Path is the record of the extension in dir, under root, on the chain named name.
func Path(root, dir, name string) string {
	return filepath.Join(root, filepath.FromSlash(dir), Dir, name+".json")
}

// Load reads the record at path; nil when there is none.
func Load(path string) (*Record, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	var r Record
	if err := d.Decode(&r); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if d.More() {
		return nil, fmt.Errorf("reading %s: data after the record", path)
	}
	return &r, nil
}

// Save writes r to path, replacing the old record only once the new one is complete.
func (r *Record) Save(path string) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".record-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) //nolint:errcheck // gone after the rename
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close() //nolint:errcheck,gosec // the write failed already
		return err
	}
	// synced: the record must outlive an OS crash after the send it precedes
	if err := f.Sync(); err != nil {
		f.Close() //nolint:errcheck,gosec // the sync failed already
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(f.Name(), 0o644); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

// syncDir flushes dir's entries; Windows can't open a directory to sync it.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		d.Close() //nolint:errcheck,gosec // the sync failed already
		return err
	}
	return d.Close()
}
