//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package scratch

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

const ownerRoot = "ASSURE_TEST_SCRATCH_OWNER_ROOT"

func TestMain(m *testing.M) {
	if root := os.Getenv(ownerRoot); root != "" {
		d, err := New(root)
		if err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		fmt.Println(d.Path)
		time.Sleep(60 * time.Second)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// startOwner starts a process that owns a directory under root. kill ends it with SIGKILL.
func startOwner(t *testing.T, root string) (path string, kill func()) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), ownerRoot+"="+root)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	kill = sync.OnceFunc(func() {
		if err := cmd.Process.Kill(); err != nil {
			t.Errorf("killing the owner: %v", err)
		}
		_ = cmd.Wait()
	})
	t.Cleanup(kill)
	line, err := bufio.NewReader(out).ReadString('\n')
	path = strings.TrimSpace(line)
	if err != nil || filepath.Dir(path) != root {
		t.Fatalf("the owner printed %q: %v", line, err)
	}
	return path, kill
}

func TestSweepDeletesADirectoryOnlyOnceItsOwnerIsKilled(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dead, kill := startOwner(t, root)
	live, _ := startOwner(t, root)
	write(t, filepath.Join(live, "f"), 1)
	readOnlyTree(t, dead)

	Sweep(root)
	if !exists(filepath.Join(dead, "mod", "a", "b", "f")) || !exists(filepath.Join(live, "f")) {
		t.Fatal("Sweep deleted from a directory whose owner is alive")
	}
	kill()
	Sweep(root)
	if exists(dead) {
		t.Error("Sweep left the directory of an owner that SIGKILL ended")
	}
	if !exists(filepath.Join(live, "f")) {
		t.Error("Sweep deleted from a directory whose owner is alive")
	}
}

func TestSweepDeletesExactlyTheAbandonedDirectories(t *testing.T) {
	parent := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		root, err := os.MkdirTemp(parent, "root")
		if err != nil {
			rt.Fatal(err)
		}
		var abandoned []string
		for i, kind := range rapid.SliceOfN(rapid.SampledFrom([]string{"owned", "abandoned", "unprefixed"}), 0, 6).Draw(rt, "kinds") {
			var dir string
			switch kind {
			case "owned":
				d := mustNew(rt, root)
				defer func() { _ = d.Remove() }()
				dir = d.Path
			case "abandoned":
				dir = filepath.Join(root, fmt.Sprintf("%s%d", prefix, i))
				abandoned = append(abandoned, dir)
			case "unprefixed":
				name := rapid.SampledFrom([]string{"assure-run", "assure-ru-", "x" + prefix, "." + prefix, "ASSURE-RUN-", "go-build"}).Draw(rt, "name")
				dir = filepath.Join(root, fmt.Sprintf("%s%d", name, i))
				// Sweep looks only at root's own entries.
				write(rt, filepath.Join(dir, prefix+"nested", "f"), 1)
			}
			write(rt, filepath.Join(dir, "sub", "f"), 1)
		}
		want := slices.DeleteFunc(snapshot(rt, root), func(p string) bool {
			return slices.ContainsFunc(abandoned, func(a string) bool { return p == a || strings.HasPrefix(p, a+"/") })
		})
		for range 2 {
			Sweep(root)
			if got := snapshot(rt, root); !slices.Equal(got, want) {
				rt.Fatalf("after Sweep the root holds\n%q\nwant\n%q", got, want)
			}
		}
	})
}

func TestSweepOfAMissingRootMakesNothing(t *testing.T) {
	root := filepath.Join(t.TempDir(), "absent")
	Sweep(root)
	if exists(root) {
		t.Fatal("Sweep made the root")
	}
}

func TestSweepWorksInARootWithPatternCharacters(t *testing.T) {
	for _, name := range []string{"plain", "with space", "[cache]", "a*b", "a?b", `a\b`, "[", "{x}"} {
		root := filepath.Join(t.TempDir(), name)
		dead := filepath.Join(root, prefix+"1")
		write(t, filepath.Join(dead, "f"), 1)
		Sweep(root)
		if exists(dead) {
			t.Errorf("Sweep left an abandoned directory in a root named %q", name)
		}
	}
}

// Another assure's Sweep can run at any moment of a run, the one between New's mkdir and its lock included.
func TestADirectoryInUseSurvivesConcurrentSweeps(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stop := make(chan struct{})
	var sweepers, owners sync.WaitGroup
	for range 4 {
		sweepers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					Sweep(root)
				}
			}
		})
	}
	for range 4 {
		owners.Go(func() {
			for range 2000 {
				d, err := New(root)
				if err != nil {
					t.Errorf("New: %v", err)
					return
				}
				f := filepath.Join(d.Path, "f")
				if err := os.WriteFile(f, nil, 0o644); err != nil {
					t.Errorf("the directory went missing under its owner: %v", err)
				}
				if err := d.Remove(); err != nil {
					t.Errorf("Remove: %v", err)
				}
			}
		})
	}
	owners.Wait()
	close(stop)
	sweepers.Wait()
	if got := entries(t, root); len(got) != 0 {
		t.Errorf("the root still holds %v", got)
	}
}
