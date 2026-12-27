package adapterkit

import (
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// UnitsBelow returns the directories under root that hold a marker file, such as pyproject.toml, sorted.
// Once one of them has a lockfile at or above it, those without one are left out: they are usually
// fixtures, and no install could be reproduced for them. A unit inside another is left out too, as the
// members of a workspace are when the workspace is the root.
func UnitsBelow(top, root, marker string, lockNames ...string) ([]string, error) {
	files, err := workFiles(root)
	if err != nil {
		return nil, err
	}
	var all, locked []string
	for _, f := range files {
		if path.Base(f) != marker || slices.Contains(strings.Split(f, "/"), "node_modules") {
			continue
		}
		dir := filepath.Join(root, filepath.FromSlash(path.Dir(f)))
		all = append(all, dir)
		if slices.ContainsFunc(lockNames, func(n string) bool { _, ok := FindUp(top, dir, n); return ok }) {
			locked = append(locked, dir)
		}
	}
	if len(locked) > 0 {
		all = locked
	}
	slices.Sort(all)
	return slices.DeleteFunc(slices.Clone(all), func(dir string) bool {
		return slices.ContainsFunc(all, func(o string) bool { return o != dir && Within(o, dir) })
	}), nil
}

// Within reports whether p is dir or below it.
func Within(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && filepath.IsLocal(rel)
}

// InstallIn makes an install line run in dir when the script holding it runs in root. The leading ./
// keeps CDPATH and a name starting with a dash from changing what cd does.
func InstallIn(root, dir, install string) string {
	if dir == root {
		return install
	}
	return "(cd " + ShellQuote("./"+RelSlash(root, dir)) + " && " + install + ")"
}
