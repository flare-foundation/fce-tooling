//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd)

package record

import "os"

// flock locks nothing: no flock here, so concurrent fce runs aren't caught.
func flock(*os.File) (bool, error) { return true, nil }
