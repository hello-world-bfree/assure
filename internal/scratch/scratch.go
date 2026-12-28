// Package scratch gives each adapter run one temporary directory, which is deleted when the run ends.
package scratch

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The names are short because a test can listen on a unix socket below them, and Linux allows its path 107
// bytes.
const prefix = "asr-"

// Dir is locked while its owner lives, so that Sweep can tell an abandoned one from one in use.
type Dir struct {
	Path string
	lock *os.File
}

// Root is on disk where it can be, because /tmp is often held in memory, where a mutation run can use it up.
// The user's cache directory is not an option: its path leaves too little room for a socket's.
func Root() string {
	if dir := os.Getenv("ASSURE_TMPDIR"); dir != "" {
		return dir
	}
	return firstWritable("/var/tmp", os.TempDir())
}

func firstWritable(dir, otherwise string) string {
	probe, err := os.MkdirTemp(dir, prefix)
	if err != nil {
		return otherwise
	}
	_ = os.Remove(probe)
	return dir
}

// New makes a directory under root.
func New(root string) (*Dir, error) {
	for {
		p, err := os.MkdirTemp(root, prefix)
		if err != nil {
			return nil, err
		}
		lock, err := tryLock(p)
		if err != nil {
			_ = os.RemoveAll(p)
			return nil, err
		}
		// Another assure's Sweep can take the directory between its creation and its lock.
		if lock != nil {
			if _, err := os.Stat(p); err == nil {
				return &Dir{Path: p, lock: lock}, nil
			}
			_ = lock.Close()
		}
	}
}

func (d *Dir) Env() []string {
	return []string{"TMPDIR=" + d.Path, "TMP=" + d.Path, "TEMP=" + d.Path, "GOTMPDIR=" + d.Path}
}

func (d *Dir) Remove() error {
	defer func() { _ = d.lock.Close() }()
	return RemoveTree(d.Path)
}

// Exceeds reports whether the files in the directory hold more than limit bytes.
func (d *Dir) Exceeds(limit int64) bool {
	var size int64
	// A file that vanishes during the walk is not an error: the run is still using the directory.
	_ = filepath.WalkDir(d.Path, func(_ string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return nil
		}
		if info, err := e.Info(); err == nil {
			size += info.Size()
		}
		if size > limit {
			return filepath.SkipAll
		}
		return nil
	})
	return size > limit
}

// Sweep deletes the directories under root whose owner was killed before it could.
func Sweep(root string) {
	if !canLock {
		return
	}
	dirs, _ := os.ReadDir(root)
	for _, e := range dirs {
		if !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		p := filepath.Join(root, e.Name())
		if lock, err := tryLock(p); err == nil && lock != nil {
			_ = RemoveTree(p)
			_ = lock.Close()
		}
	}
}

// RemoveTree retries, because a process that a killed test tool started can still be writing into the
// directory for a moment.
func RemoveTree(dir string) error {
	var err error
	for range 20 {
		if err = os.RemoveAll(dir); err == nil {
			return nil
		}
		makeWritable(dir)
		time.Sleep(100 * time.Millisecond)
	}
	return err
}

// makeWritable is for trees such as a Go module cache, whose directories are read-only.
func makeWritable(dir string) {
	_ = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err == nil && e.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
}
