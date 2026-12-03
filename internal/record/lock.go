package record

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ErrLocked means another process holds the record's lock.
var ErrLocked = errors.New("the record is locked")

// Lock is an exclusive lock on a record, held until Close or the process exits.
type Lock struct {
	f *os.File
}

// TryLock takes the lock on the record at path, a file in dir named after the
// record's absolute path, without waiting: ErrLocked, naming the holder's pid,
// if another process holds it.
func TryLock(dir, path string) (*Lock, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(abs))
	// a file of its own: Save replaces the record's, and a lock with it
	f, err := os.OpenFile(filepath.Join(dir, hex.EncodeToString(sum[:8])+".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	ok, err := flock(f)
	if err != nil {
		f.Close() //nolint:errcheck,gosec // locking failed already
		return nil, fmt.Errorf("locking %s: %w", path, err)
	}
	if !ok {
		b, _ := os.ReadFile(f.Name()) // the pid is only a hint
		f.Close()                     //nolint:errcheck,gosec // not ours
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
			return nil, fmt.Errorf("%w by process %d", ErrLocked, pid)
		}
		return nil, ErrLocked
	}
	// the pid, for the next one's message
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0) // the pid is only a hint
	}
	return &Lock{f: f}, nil
}

// Close releases the lock.
func (l *Lock) Close() error {
	return l.f.Close()
}
