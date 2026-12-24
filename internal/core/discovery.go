package core

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hello-world-bfree/assure/internal/decode"
	"github.com/hello-world-bfree/assure/schemas"
)

type ManifestKind int

const (
	InRepo ManifestKind = iota
	UserLevel
)

// Location is where discovery found a manifest and the three roots it implies: RepoRoot is
// what gets tested and diffed, ConfigDir holds waivers and coverage resolutions, StateDir
// holds run state. All are absolute.
type Location struct {
	File      string
	Kind      ManifestKind
	RepoRoot  string
	ConfigDir string
	StateDir  string
	Warnings  []schemas.Violation
}

// UserReposDir is where user-level manifests live: one directory per normalized origin. It
// ignores XDG_CONFIG_HOME, as the audit skill's ~/.config/assure/audit.yaml does.
func UserReposDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "assure", "repos"), nil
}

// FindManifest looks for an in-repo assurance.yaml from dir upward, then for a user-level
// manifest keyed by the origin of the git repository containing dir.
func FindManifest(dir string) (Location, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return Location{}, err
	}
	file, err := walkUp(dir)
	if err != nil && !errors.Is(err, ErrNoManifest) {
		return Location{}, err
	}
	if err == nil {
		loc := InRepoLocation(file)
		// The lookup is best effort here: a broken user-level setup must not break a repo
		// that carries its own manifest.
		if user, err := findUserLevel(dir); err == nil {
			loc.Warnings = append(loc.Warnings, schemas.Violation{Keyword: "user-manifest",
				Message: fmt.Sprintf("the user-level manifest %s is ignored because this repository has its own %s", user.File, ManifestName)})
		}
		return loc, nil
	}
	return findUserLevel(dir)
}

func walkUp(dir string) (string, error) {
	for {
		p := filepath.Join(dir, ManifestName)
		if _, err := os.Stat(p); err == nil {
			return p, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", ErrNoManifest
		}
		dir = parent
	}
}

func findUserLevel(dir string) (Location, error) {
	repos, err := UserReposDir()
	if err != nil {
		return Location{}, ErrNoManifest
	}
	if info, err := os.Stat(repos); err != nil || !info.IsDir() {
		return Location{}, ErrNoManifest
	}
	top, err := gitOutput(dir, "rev-parse", "--show-toplevel", "--absolute-git-dir")
	if err != nil || len(top) != 2 {
		return Location{}, ErrNoManifest
	}
	key, err := originKey(dir)
	if err != nil {
		return Location{}, ErrNoManifest
	}
	file := filepath.Join(repos, filepath.FromSlash(key), ManifestName)
	if _, err := os.Stat(file); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return Location{}, err
		}
		if file, err = matchingManifest(repos, key); err != nil {
			return Location{}, err
		}
	}
	return Location{File: file, Kind: UserLevel, RepoRoot: top[0],
		ConfigDir: filepath.Dir(file), StateDir: filepath.Join(top[1], "assure", "state")}, nil
}

var ErrNoOrigin = errors.New("this repository has no origin remote; a user-level manifest is keyed by origin's URL")

func originKey(dir string) (string, error) {
	origin, err := gitOutput(dir, "remote", "get-url", "origin")
	if err != nil || len(origin) != 1 {
		return "", ErrNoOrigin
	}
	key, ok := decode.NormalizeRemote(origin[0])
	if !ok {
		return "", fmt.Errorf("origin %s is a local path, not a remote URL a user-level manifest can be keyed by", origin[0])
	}
	return key, nil
}

// UserManifestPath is where the user-level manifest for the repository containing dir lives,
// whether or not it exists. It ignores match:, which only discovery reads.
func UserManifestPath(dir string) (string, error) {
	key, err := originKey(dir)
	if err != nil {
		return "", err
	}
	repos, err := UserReposDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(repos, filepath.FromSlash(key), ManifestName), nil
}

// matchingManifest returns the one user-level manifest listing key under match:. A manifest
// that fails to decode is skipped: it is some other repository's, and loading it reports it.
func matchingManifest(repos, key string) (string, error) {
	var found []string
	err := filepath.WalkDir(repos, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() && p != repos {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || d.Name() != ManifestName {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		if slices.Contains(matchKeys(data), key) {
			found = append(found, p)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	switch len(found) {
	case 0:
		return "", ErrNoManifest
	case 1:
		return found[0], nil
	}
	return "", fmt.Errorf("%d user-level manifests list this repository's origin %s under match:, so none can be chosen: %s", len(found), key, strings.Join(found, ", "))
}

func matchKeys(data []byte) []string {
	doc, err := decode.YAML(data)
	if err != nil {
		return nil
	}
	v, _ := doc.Value.(map[string]any)
	list, _ := v["match"].([]any)
	var keys []string
	for _, item := range list {
		if s, ok := item.(string); ok {
			if k, ok := decode.NormalizeRemote(s); ok {
				keys = append(keys, k)
			}
		}
	}
	return keys
}

func gitOutput(dir string, args ...string) ([]string, error) {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		return nil, err
	}
	return strings.Split(strings.TrimRight(string(out), "\n"), "\n"), nil
}

// InRepoLocation is the Location of an in-repo manifest at file.
func InRepoLocation(file string) Location {
	if abs, err := filepath.Abs(file); err == nil {
		file = abs
	}
	root := filepath.Dir(file)
	return Location{File: file, Kind: InRepo, RepoRoot: root,
		ConfigDir: filepath.Join(root, ".assure"), StateDir: filepath.Join(root, ".assure", "state")}
}
