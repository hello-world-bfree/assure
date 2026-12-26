//go:build !unix

package adapterproto

import (
	"fmt"
	"os/exec"
	"runtime"
)

func runGroup(*exec.Cmd) error {
	return fmt.Errorf("campaigns are not supported on %s: assure cannot stop an adapter's test processes there", runtime.GOOS)
}
