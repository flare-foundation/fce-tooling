//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package record

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTryLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := Path(t.TempDir(), "template", "coston2")

	l, err := TryLock(dir, path)
	require.NoError(t, err)
	_, err = TryLock(dir, path)
	require.ErrorIs(t, err, ErrLocked)
	assert.ErrorContains(t, err, "by process "+strconv.Itoa(os.Getpid()))

	other, err := TryLock(dir, filepath.Join(filepath.Dir(path), "coston.json"))
	require.NoError(t, err, "another record's lock")
	require.NoError(t, other.Close())

	require.NoError(t, l.Close())
	l, err = TryLock(dir, path)
	require.NoError(t, err, "released on close")
	require.NoError(t, l.Close())
}
