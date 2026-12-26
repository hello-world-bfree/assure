package main

import (
	"bytes"
	"context"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
	"github.com/hello-world-bfree/assure/internal/adapterproto"
)

// crasher saves a failure's artifact, replays it once in the copy, and writes the command that
// reproduces it from the manifest root.
func (r *campaignRun) crasher(ctx context.Context, t readyTarget, f failure) *adapterproto.Crasher {
	c := &adapterproto.Crasher{Target: t.name, Path: t.path, Seed: f.seed, Counterexample: failedOutput(f.output)}
	var saved string
	if f.file != "" {
		data, err := os.ReadFile(f.file)
		if err == nil {
			c.File = path.Join(adapterkit.CrasherDir(t.path, t.name, data), filepath.Base(f.file))
			saved = filepath.Join(r.args.Crashers, filepath.FromSlash(c.File))
			err = saveCrasher(saved, data)
		}
		if err != nil {
			c.File, saved = "", ""
			c.Note = "The failing input could not be saved: " + err.Error()
		} else if t.isFuzz() {
			c.Counterexample = adapterkit.CapText(data)
		}
	}
	var replay []string
	switch {
	case t.isFuzz() && saved != "":
		name := filepath.Base(saved)
		replay = []string{"-test.run=" + t.run() + "/^" + name + "$"}
		corpus := path.Join(t.dir(), "testdata/fuzz", t.name)
		c.Reproduce = "mkdir -p " + adapterkit.ShellQuote(corpus) + " && cp " + adapterkit.ShellQuote(saved) + " " + adapterkit.ShellQuote(corpus+"/") +
			" && " + goTest(t, t.run()+"/^"+name+"$")
	case t.isFuzz():
		c.Reproduce = goTest(t, "^$", "-fuzz="+t.run())
		c.Note = strings.TrimSpace(c.Note + " The fuzzer reported no failing input file, so the failure was not replayed.")
		return c
	case saved != "":
		// rapid replays every fail file it finds in the package, which would hide a saved one that no
		// longer works.
		if err := os.Remove(f.file); err != nil {
			c.Note = "The failure was not replayed: " + err.Error()
			return c
		}
		// No random checks after the saved one: a different failure must not count as this one.
		replay = []string{"-test.run=" + t.run(), "-rapid.failfile=" + saved, "-rapid.checks=0"}
		c.Reproduce = goTest(t, t.run(), "-rapid.failfile="+saved)
	default:
		args := []string{"-rapid.seed=" + f.seed, "-rapid.checks=" + strconv.Itoa(f.checks)}
		replay = append([]string{"-test.run=" + t.run()}, args...)
		c.Reproduce = goTest(t, t.run(), args...)
		c.Note = strings.TrimSpace(c.Note + " rapid saved no fail file, so the command repeats the whole run from its seed.")
	}
	ctx, cancel := context.WithTimeout(ctx, replayTimeout)
	defer cancel()
	res, err := r.exec(ctx, t.bin, t.dir(), nil, replay...)
	switch {
	case ctx.Err() != nil:
		c.Note = strings.TrimSpace(c.Note + " The replay did not finish within " + replayTimeout.String() + ".")
	case err != nil:
		c.Note = strings.TrimSpace(c.Note + " The replay did not start: " + err.Error())
	default:
		c.Reproduced = res.Code != 0
	}
	return c
}

func goTest(t readyTarget, run string, args ...string) string {
	words := []string{"go"}
	if t.mod != "." {
		words = append(words, "-C", t.mod)
	}
	pkg := inModule(t.mod, t.dir())
	if pkg != "." {
		pkg = "./" + pkg
	}
	words = append(words, "test", "-run", run, pkg)
	for i, w := range words {
		words[i] = adapterkit.ShellQuote(w)
	}
	for _, a := range args {
		words = append(words, adapterkit.ShellQuote(a))
	}
	return strings.Join(words, " ")
}

func saveCrasher(file string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(file, data, 0o644)
}

// failedOutput keeps what the failing test printed: for rapid, the drawn values of the minimized
// case.
func failedOutput(out []byte) string {
	if _, after, ok := bytes.Cut(out, []byte("Failed test output:\n")); ok {
		if body, _, _ := bytes.Cut(after, []byte("\n--- FAIL: ")); len(bytes.TrimSpace(body)) > 0 {
			out = body
		}
	}
	return adapterkit.CapText(out)
}
