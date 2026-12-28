//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd)

package scratch

import "os"

const canLock = false

// tryLock locks nothing, so no directory can be shown to be abandoned, and Sweep deletes none.
func tryLock(string) (*os.File, error) { return os.Open(os.DevNull) }
