package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/hello-world-bfree/assure/internal/adapterproto"
	"github.com/hello-world-bfree/assure/internal/core"
)

const initUsage = "usage: assure init > " + core.ManifestName + "\n       assure init --user"

func runInit(args []string, stdout, stderr io.Writer) int {
	user := len(args) == 1 && args[0] == "--user"
	if len(args) > 0 && !user {
		_, _ = fmt.Fprintln(stderr, initUsage)
		return 2
	}
	cat, err := core.LoadCatalog(core.CurrentCatalog)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "assure: %v\n", err)
		return 1
	}
	langs := adapterproto.Installed()
	if len(langs) == 0 {
		_, _ = fmt.Fprintln(stderr, "assure: warning: no assure-adapter-* on PATH; languages is empty and the manifest will not load until you fill it")
	}
	tmpl := core.RenderInit(cat, langs)
	if user {
		return initUser(tmpl, stdout, stderr)
	}
	if _, err := io.WriteString(stdout, tmpl); err != nil {
		_, _ = fmt.Fprintf(stderr, "assure: %v\n", err)
		return 1
	}
	return 0
}

// initUser writes the template to the current repository's user-level manifest path. It never
// overwrites: an existing manifest may hold edits and waivers live beside it.
func initUser(tmpl string, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		_, _ = fmt.Fprintf(stderr, "assure: init --user: %v\n", err)
		return 1
	}
	wd, err := os.Getwd()
	if err != nil {
		return fail(err)
	}
	path, err := core.UserManifestPath(wd)
	if err != nil {
		return fail(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fail(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return fail(fmt.Errorf("%s already exists; edit it instead", path))
	}
	if err != nil {
		return fail(err)
	}
	_, werr := io.WriteString(f, tmpl)
	if err := errors.Join(werr, f.Close()); err != nil {
		return fail(err)
	}
	_, _ = fmt.Fprintln(stdout, path)
	return 0
}
