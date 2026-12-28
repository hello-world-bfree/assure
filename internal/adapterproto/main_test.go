package adapterproto

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"
)

// helperTask makes the test binary act as an assure process, for tests that end one with a signal.
const helperTask = "ASSURE_TEST_HELPER"

const helperHung = 97

type helper struct {
	Root string
	// Dirs holds one work tree for each parallel run.
	Dirs []string
	// LateSignal replaces the runs by one that gets SIGTERM just before it ends.
	LateSignal bool
}

func (h helper) main() {
	time.AfterFunc(30*time.Second, func() { os.Exit(helperHung) })
	if h.LateSignal {
		self, err := os.FindProcess(os.Getpid())
		if err != nil {
			panic(err)
		}
		untilSignal(func(context.Context) { err = self.Signal(syscall.SIGTERM) })
		// The signal can still be on its way when untilSignal returns.
		time.Sleep(2 * time.Second)
		fmt.Println("the process outlived its signal:", err)
		return
	}
	var runs sync.WaitGroup
	for _, dir := range h.Dirs {
		runs.Go(func() {
			raw, err := invokeScratch(h.Root, 1<<30, 10*time.Millisecond, "/bin/sh", dir, "sh", time.Minute)
			fmt.Printf("%s%v\n", raw, err)
		})
	}
	runs.Wait()
}

func TestMain(m *testing.M) {
	if task := os.Getenv(helperTask); task != "" {
		var h helper
		if err := json.Unmarshal([]byte(task), &h); err != nil {
			panic(err)
		}
		h.main()
		os.Exit(0)
	}
	// RunObjective makes its directory in /var/tmp otherwise.
	cache, err := os.MkdirTemp("", "adapterproto-cache-")
	if err != nil {
		panic(err)
	}
	if err := os.Setenv("ASSURE_TMPDIR", cache); err != nil {
		panic(err)
	}
	code := m.Run()
	_ = os.RemoveAll(cache)
	os.Exit(code)
}
