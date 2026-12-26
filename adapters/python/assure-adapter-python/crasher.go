package main

import (
	"bytes"
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
	"github.com/hello-world-bfree/assure/internal/adapterproto"
)

// crasher saves the example database a failure left, replays it once in the copy, and writes the
// command that reproduces the failure from the manifest root. It returns nil when an interrupted
// round's database holds no example that fails: Hypothesis also saves examples that pass.
func (t pyTarget) crasher(ctx context.Context, ca adapterkit.CampaignArgs, storage string, f failure) *adapterproto.Crasher {
	c := &adapterproto.Crasher{Target: t.name, Path: t.path}
	examples, err := savedExamples(storage)
	if err != nil || len(examples) == 0 {
		if f.text == "" {
			return nil
		}
		c.Counterexample, c.Reproduce = counterexample(f.text), t.command("", f.name)
		switch {
		case err != nil:
			c.Note = "The failing example could not be read: " + err.Error()
		case f.died:
			c.Note = "The input ended the pytest run before Hypothesis could save it, so the command may draw inputs that pass."
		default:
			c.Note = "Hypothesis saved no example, as when the property sets database=None, so the command may draw inputs that pass. Add the counterexample as an @example to reproduce the failure."
		}
		return c
	}
	replay, cancel := context.WithTimeout(ctx, replayTimeout)
	defer cancel()
	// Hypothesis deletes an example that no longer fails, so the replay must not use the saved copy.
	log, _, err := t.u.pytest(replay, []string{"HYPOTHESIS_STORAGE_DIRECTORY=" + storage, "ASSURE_CAMPAIGN_REPLAY=1"},
		append(t.u.withoutCoverage(), t.file()+"::"+f.name)...)
	again, failed := log.failure()
	switch {
	case failed:
		c.Reproduced = true
		if f.text == "" {
			f = failure{name: selection(log, again.ID, f.name), text: again.Text}
			c.Note = "The share ended while Hypothesis was shrinking, so a smaller counterexample may exist."
		}
	case f.text == "":
		return nil
	case replay.Err() != nil:
		c.Note = "The replay did not finish within " + replayTimeout.String() + "."
	case err != nil:
		c.Note = "The replay did not start: " + err.Error()
	default:
		c.Note = "The saved example did not fail again. The property is flaky, or the project's pytest options turn the example database off."
	}
	c.Counterexample = counterexample(f.text)
	var artifact bytes.Buffer
	for _, p := range slices.Sorted(maps.Keys(examples)) {
		artifact.WriteString(p + "\x00")
		artifact.Write(examples[p])
	}
	dir := adapterkit.CrasherDir(t.path, t.name, artifact.Bytes())
	saved := filepath.Join(ca.Crashers, dir)
	if err := writeExamples(saved, examples); err != nil {
		c.Note = "The failing example could not be saved: " + err.Error()
		c.Reproduce = t.command("", f.name)
		return c
	}
	c.File, c.Reproduce = dir, t.command(saved, f.name)
	return c
}

func writeExamples(dir string, examples map[string][]byte) error {
	for p, data := range examples {
		file := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(file, data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// command reruns a property in the work tree. The default profile keeps a project's CI profile from
// turning the example database off.
func (t pyTarget) command(storage, name string) string {
	u := t.u
	cmd := ""
	if storage != "" {
		cmd = "HYPOTHESIS_STORAGE_DIRECTORY=" + adapterkit.ShellQuote(storage) + " "
	}
	test := adapterkit.RelSlash(u.orig, filepath.Join(u.c.root, filepath.FromSlash(t.path)))
	cmd += adapterkit.ShellQuote(u.python()) + " -m pytest -p hypothesispytest --hypothesis-profile=default " + adapterkit.ShellQuote(test+"::"+name)
	if u.orig != u.c.root {
		cmd = "(cd " + adapterkit.ShellQuote(adapterkit.RelSlash(u.c.root, u.orig)) + " && " + cmd + ")"
	}
	return cmd
}
