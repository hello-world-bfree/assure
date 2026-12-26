package adapterkit

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

func Ancestors(top, unit string) []string {
	var out []string
	for dir := unit; dir != top && filepath.Dir(dir) != dir; {
		dir = filepath.Dir(dir)
		out = append(out, dir)
	}
	return out
}

func copyEntry(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		link, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(link, dst)
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, info.Mode().Perm())
}

// workFiles lists dir's tracked and untracked-not-ignored paths that exist now. Git lists an unmerged
// path once per stage. It also still lists the files of a tracked directory that a symlink has
// replaced; copying one would write through the copied link, possibly into the original tree.
func workFiles(dir string) ([]string, error) {
	listed, err := GitPaths(dir, "ls-files", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	slices.Sort(listed)
	return slices.DeleteFunc(slices.Compact(listed), func(l string) bool {
		_, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(l)))
		return err != nil || underSymlink(dir, l)
	}), nil
}

func underSymlink(dir, rel string) bool {
	for p := path.Dir(rel); p != "."; p = path.Dir(p) {
		info, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(p)))
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return true
		}
	}
	return false
}

// WorkTree mirrors the git top-level under dst with the current content of the unit's tracked and
// untracked-not-ignored files and each ancestor directory's own such files.
func WorkTree(top, unit, dst string) error {
	for _, dir := range append([]string{unit}, Ancestors(top, unit)...) {
		files, err := workFiles(dir)
		if err != nil {
			return err
		}
		for _, l := range files {
			if dir != unit && strings.Contains(l, "/") {
				continue
			}
			local := filepath.FromSlash(l)
			if err := copyEntry(filepath.Join(dir, local), filepath.Join(dst, RelSlash(top, dir), local)); err != nil {
				return err
			}
		}
	}
	return nil
}
