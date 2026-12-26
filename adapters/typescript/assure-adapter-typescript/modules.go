package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
)

// linkModules gives every directory of the copy the packages its original has installed. Each
// node_modules is a directory of links, not a link itself, because vite and vitest write their caches
// into it.
func linkModules(top, tree string) error {
	return filepath.WalkDir(tree, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.Name() == "node_modules" && p != tree {
			if e.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !e.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(tree, p)
		if err != nil {
			return err
		}
		return linkPackages(top, tree, filepath.Join(rel, "node_modules"))
	})
}

func linkPackages(top, tree, rel string) error {
	src, dst := filepath.Join(top, rel), filepath.Join(tree, rel)
	info, err := os.Stat(src)
	if errors.Is(err, fs.ErrNotExist) || err == nil && !info.IsDir() {
		return nil
	}
	if err != nil {
		return err
	}
	if err := makeModulesDir(dst); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		switch {
		case strings.HasPrefix(name, ".vite") || name == ".cache":
			continue
		case strings.HasPrefix(name, "@"):
			if err := linkPackages(top, tree, filepath.Join(rel, name)); err != nil {
				return err
			}
			continue
		}
		if err := os.Symlink(packageTarget(top, tree, filepath.Join(src, name)), filepath.Join(dst, name)); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	return nil
}

func makeModulesDir(dir string) error {
	// "node_modules/" in .gitignore does not match a symlink, so the copy can hold one.
	if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(dir); err != nil {
			return err
		}
	}
	return os.MkdirAll(dir, 0o755)
}

// packageTarget sends a workspace package to its copy. Its original would run the code in the work
// tree, whose coverage is not measured.
func packageTarget(top, tree, entry string) string {
	real, err := filepath.EvalSymlinks(entry)
	if err != nil {
		return entry
	}
	rel, err := filepath.Rel(top, real)
	if err != nil || !filepath.IsLocal(rel) || inNodeModules(filepath.ToSlash(rel)) {
		return entry
	}
	if p := filepath.Join(tree, rel); adapterkit.Exists(p) {
		return p
	}
	return entry
}
