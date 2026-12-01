package main

import (
	"fmt"
	"io"
	"os"

	"github.com/hello-world-bfree/assure/internal/hookio"
)

var hookStdin io.Reader = os.Stdin

func runHook(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "protocol" {
		_, _ = fmt.Fprintln(stdout, hookio.Protocol)
		return 0
	}
	if len(args) != 1 || !hookio.IsEvent(args[0]) {
		_, _ = fmt.Fprintln(stderr, "usage: assure hook session-start|stop|protocol  (hook JSON on stdin)")
		return 2
	}
	return hookio.Run(args[0], hookStdin, stdout, stderr)
}
