package adapterkit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

type CoveredTarget struct {
	Path string `json:"path"`
	Name string `json:"name"`
	// Kind is set for a sensitivity target, as in the campaign response.
	Kind string `json:"kind,omitempty"`
	// Lines maps each file the target runs to the line numbers it runs there.
	Lines map[string][]int `json:"lines"`
	// LinesUnknown is set when a failing target's coverage was lost, so it may reach any scope.
	LinesUnknown bool `json:"lines_unknown,omitempty"`
	// Failure is why the target fails with its fixed seed. A cached map must keep it, or the second
	// campaign on a commit would fuzz a target the first one reported as already failing.
	Failure string `json:"failure,omitempty"`
}

type coverageMap struct {
	Unit    string          `json:"unit"`
	Targets []CoveredTarget `json:"targets"`
}

func coverageFile(dir, unit string) string {
	sum := sha256.Sum256([]byte(unit))
	return filepath.Join(dir, hex.EncodeToString(sum[:8])+".json")
}

// ReadCoverage returns a unit's cached discovery coverage. A file it cannot use counts as absent,
// since gathering the coverage again is always correct.
func ReadCoverage(dir, unit string) ([]CoveredTarget, bool) {
	if dir == "" {
		return nil, false
	}
	data, err := os.ReadFile(coverageFile(dir, unit))
	if err != nil {
		return nil, false
	}
	var m coverageMap
	if json.Unmarshal(data, &m) != nil || m.Unit != unit || m.Targets == nil {
		return nil, false
	}
	for _, t := range m.Targets {
		if t.Path == "" || t.Name == "" || t.Lines == nil {
			return nil, false
		}
	}
	return m.Targets, true
}

func WriteCoverage(dir, unit string, targets []CoveredTarget) (err error) {
	if dir == "" {
		return nil
	}
	m := coverageMap{Unit: unit, Targets: make([]CoveredTarget, len(targets))}
	for i, t := range targets {
		if t.Lines == nil {
			t.Lines = map[string][]int{}
		}
		m.Targets[i] = t
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "coverage-*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(tmp.Name()))
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), coverageFile(dir, unit))
}
