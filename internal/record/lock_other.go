//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd)

package record

import (
	"os"
	"path/filepath"
)

// dirID is dir's absolute path, symlinks resolved.
func dirID(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// flock locks nothing: no flock here, so concurrent fce runs aren't caught.
func flock(*os.File) (bool, error) { return true, nil }
