//go:build unix

package adapterproto

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"testing"

	"pgregory.net/rapid"
)

func TestExecutableSHA256IsTheHashOfTheAdapterOnPath(t *testing.T) {
	exe := fakeAdapter(t, "go", "exit 0")
	rapid.Check(t, func(rt *rapid.T) {
		body := rapid.SliceOf(rapid.Byte()).Draw(rt, "adapter")
		if err := os.WriteFile(exe, body, 0o755); err != nil {
			rt.Fatal(err)
		}
		got, err := ExecutableSHA256("go")
		if want := fmt.Sprintf("%x", sha256.Sum256(body)); err != nil || got != want {
			rt.Fatalf("got %q, %v; want %s", got, err, want)
		}
	})
}

func TestExecutableSHA256OfAMissingAdapterNamesIt(t *testing.T) {
	fakeAdapter(t, "go", "exit 0")
	got, err := ExecutableSHA256("python")
	if ae, ok := errors.AsType[*Error](err); !ok || ae.Adapter != "assure-adapter-python" || got != "" {
		t.Fatalf("got %q, %v; want an error from assure-adapter-python", got, err)
	}
}
