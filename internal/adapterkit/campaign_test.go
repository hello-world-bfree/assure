package adapterkit

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

var requiredCampaignFlags = []string{"scope", "budget", "seed", "out", "crashers"}

func campaignSeed() *rapid.Generator[uint64] {
	return rapid.OneOf(
		rapid.SampledFrom([]uint64{0, 1, 12, math.MaxInt64, math.MaxInt64 + 1, math.MaxUint64 - 1, math.MaxUint64}),
		rapid.Uint64(),
	)
}

func campaignBudget() *rapid.Generator[time.Duration] {
	return rapid.OneOf(
		rapid.SampledFrom([]time.Duration{1, time.Second, 90 * time.Second, 5 * time.Minute, math.MaxInt64}),
		rapid.Map(rapid.Int64Range(1, math.MaxInt64), func(n int64) time.Duration { return time.Duration(n) }),
	)
}

func drawCampaign(t *rapid.T, dir string) (map[string]string, CampaignArgs) {
	want := CampaignArgs{
		Scope:    scopeGen().Draw(t, "scope"),
		Budget:   campaignBudget().Draw(t, "budget"),
		Seed:     campaignSeed().Draw(t, "seed"),
		Out:      repoPath().Draw(t, "out"),
		Crashers: repoPath().Draw(t, "crashers"),
	}
	values := map[string]string{
		"scope":    writeScope(t, dir, scopeJSON(t, want.Scope)),
		"budget":   want.Budget.String(),
		"seed":     strconv.FormatUint(want.Seed, 10),
		"out":      want.Out,
		"crashers": want.Crashers,
	}
	if rapid.Bool().Draw(t, "cached") {
		want.CoverageCache = repoPath().Draw(t, "coverage-cache")
		values["coverage-cache"] = want.CoverageCache
	}
	return values, want
}

func campaignArgv(t *rapid.T, values map[string]string) []string {
	var names []string
	for _, n := range append(slices.Clone(requiredCampaignFlags), "coverage-cache") {
		if _, ok := values[n]; ok {
			names = append(names, n)
		}
	}
	var argv []string
	for _, n := range rapid.Permutation(names).Draw(t, "order") {
		if rapid.Bool().Draw(t, "joined") {
			argv = append(argv, "--"+n+"="+values[n])
		} else {
			argv = append(argv, "--"+n, values[n])
		}
	}
	return argv
}

func checkErrorNamesFlag(t *rapid.T, argv []string, name string) {
	t.Helper()
	got, err := ParseCampaign(argv)
	if err == nil {
		t.Fatalf("ParseCampaign(%q) = %+v, want an error naming --%s", argv, got, name)
	}
	if !regexp.MustCompile(`(^|\s)--?` + name + `($|[^\w-])`).MatchString(err.Error()) {
		t.Fatalf("ParseCampaign(%q): error %q does not name --%s", argv, err, name)
	}
}

func TestParseCampaignRoundTripsValidArguments(t *testing.T) {
	dir := t.TempDir()
	rapid.Check(t, func(t *rapid.T) {
		values, want := drawCampaign(t, dir)
		argv := campaignArgv(t, values)
		got, err := ParseCampaign(argv)
		if err != nil {
			t.Fatalf("ParseCampaign(%q): %v", argv, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("ParseCampaign(%q) = %+v, want %+v", argv, got, want)
		}
	})
}

func TestParseCampaignNamesTheMissingFlag(t *testing.T) {
	dir := t.TempDir()
	rapid.Check(t, func(t *rapid.T) {
		values, _ := drawCampaign(t, dir)
		name := rapid.SampledFrom(requiredCampaignFlags).Draw(t, "missing")
		how := rapid.SampledFrom([]string{"omitted", "empty", "no value"}).Draw(t, "how")
		delete(values, name)
		if how == "empty" {
			values[name] = ""
		}
		argv := campaignArgv(t, values)
		if how == "no value" {
			argv = append(argv, "--"+name)
		}
		checkErrorNamesFlag(t, argv, name)
	})
}

func TestParseCampaignNamesTheMalformedFlag(t *testing.T) {
	dir := t.TempDir()
	malformed := map[string][]string{
		"budget": {"0", "0s", "-1ns", "-5m", "5", "five", "1h1", "9223372036854775808ns"},
		"seed":   {"-1", "18446744073709551616", "0x10", "1.0", "1e3", "abc", "1 2"},
		"scope": {
			filepath.Join(dir, "absent.json"),
			writeScope(t, dir, nil),
			writeScope(t, dir, []byte(`null`)),
			writeScope(t, dir, []byte(`[]`)),
			writeScope(t, dir, []byte(`[{"path":"a.go","ranges":[[3,2]]}]`)),
		},
	}
	rapid.Check(t, func(t *rapid.T) {
		values, _ := drawCampaign(t, dir)
		for _, name := range []string{"budget", "seed", "scope"} {
			valid := values[name]
			for _, bad := range malformed[name] {
				values[name] = bad
				checkErrorNamesFlag(t, campaignArgv(t, values), name)
			}
			values[name] = valid
		}
	})
}

func TestParseCampaignRejectsArgumentsItWouldIgnore(t *testing.T) {
	dir := t.TempDir()
	rapid.Check(t, func(t *rapid.T) {
		values, _ := drawCampaign(t, dir)
		argv := campaignArgv(t, values)
		extra := rapid.SampledFrom([][]string{{"stray"}, {"stray", "--coverage-cache", "d"}, {"--objective", "x"}}).Draw(t, "extra")
		argv = append(argv, extra...)
		if got, err := ParseCampaign(argv); err == nil {
			t.Fatalf("ParseCampaign(%q) = %+v, want an error; %q would be silently ignored", argv, got, extra)
		}
	})
}

type runKey struct {
	campaign   uint64
	path, name string
	run        int
}

type crasherKey struct {
	path, name, artifact string
}

// hashText draws short strings over the characters a joined key could confuse with its separators.
func hashText() *rapid.Generator[string] {
	return rapid.StringOfN(rapid.SampledFrom([]rune{'a', '1', ' ', '"', '\\', '/', '\x00', 'é'}), 0, 4, -1)
}

// otherRunKeys returns keys to compare with k: some differ in one argument, and some divide the
// same characters differently between neighboring arguments, which a joined key can confuse.
func otherRunKeys(t *rapid.T, k runKey) [][2]runKey {
	path, name := hashText().Draw(t, "other path"), hashText().Draw(t, "other name")
	pairs := [][2]runKey{
		{k, k},
		{k, {campaignSeed().Draw(t, "other campaign"), k.path, k.name, k.run}},
		{k, {k.campaign, path, k.name, k.run}},
		{k, {k.campaign, k.path, name, k.run}},
		{k, {k.campaign, k.path, k.name, rapid.IntRange(0, 12).Draw(t, "other run")}},
		{k, {k.campaign, k.name, k.path, k.run}},
		{{1, "2" + k.path, k.name, k.run}, {12, k.path, k.name, k.run}},
		{{k.campaign, k.path, k.name + "1", 2}, {k.campaign, k.path, k.name, 12}},
	}
	for _, sep := range separators {
		pairs = append(pairs, [2]runKey{{k.campaign, k.path + sep + path, k.name, k.run}, {k.campaign, k.path, path + sep + k.name, k.run}})
	}
	return pairs
}

var separators = []string{"", " ", "/", "\x00", `" "`}

func (k runKey) seed() uint64 { return RunSeed(k.campaign, k.path, k.name, k.run) }

func (k crasherKey) dir() string { return CrasherDir(k.path, k.name, []byte(k.artifact)) }

func TestRunSeedIsEqualExactlyForEqualArguments(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		k := runKey{campaignSeed().Draw(t, "campaign"), hashText().Draw(t, "path"), hashText().Draw(t, "name"), rapid.IntRange(0, 12).Draw(t, "run")}
		for _, pair := range otherRunKeys(t, k) {
			a, b := pair[0], pair[1]
			if same := a.seed() == b.seed(); same != (a == b) {
				t.Fatalf("RunSeed(%+v) = %d and RunSeed(%+v) = %d; two runs share a seed exactly when they are the same run of the same target in the same campaign", a, a.seed(), b, b.seed())
			}
		}
	})
}

func TestCrasherDirIsEqualExactlyForEqualArguments(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		k := crasherKey{hashText().Draw(t, "path"), hashText().Draw(t, "name"), hashText().Draw(t, "artifact")}
		other := crasherKey{hashText().Draw(t, "other path"), hashText().Draw(t, "other name"), hashText().Draw(t, "other artifact")}
		pairs := [][2]crasherKey{
			{k, k},
			{k, {other.path, k.name, k.artifact}},
			{k, {k.path, other.name, k.artifact}},
			{k, {k.path, k.name, other.artifact}},
			{k, {k.name, k.path, k.artifact}},
		}
		for _, sep := range separators {
			pairs = append(pairs,
				[2]crasherKey{{k.path + sep + other.path, k.name, k.artifact}, {k.path, other.path + sep + k.name, k.artifact}},
				[2]crasherKey{{k.path, k.name + sep + other.name, k.artifact}, {k.path, k.name, other.name + sep + k.artifact}})
		}
		for _, pair := range pairs {
			a, b := pair[0], pair[1]
			if same := a.dir() == b.dir(); same != (a == b) {
				t.Fatalf("CrasherDir(%+q) = %s and CrasherDir(%+q) = %s; a shared directory overwrites one crasher with the other, and a changing one saves the same crasher twice", a, a.dir(), b, b.dir())
			}
			if d := a.dir(); d == "" || d == "." || d == ".." || strings.ContainsAny(d, `/\`) {
				t.Fatalf("CrasherDir(%+q) = %q, want a single directory name, so the artifact stays under --crashers", a, d)
			}
		}
	})
}

const stabilityEnv = "ASSURE_TEST_PRINT_HASHES"

// TestHashesAreStableAcrossProcesses: a crasher found again in a later campaign must land in the
// directory it already has, and a recorded campaign seed must give the same run seeds.
func TestHashesAreStableAcrossProcesses(t *testing.T) {
	line := fmt.Sprintf("hashes %d %s\n", runKey{math.MaxUint64, "a/b_test.go", "FuzzX", 3}.seed(), crasherKey{"a/b_test.go", "FuzzX", "\x00artifact"}.dir())
	if os.Getenv(stabilityEnv) != "" {
		fmt.Print(line)
		return
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHashesAreStableAcrossProcesses$")
	cmd.Env = append(os.Environ(), stabilityEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !bytes.Contains(out, []byte(line)) {
		t.Fatalf("another process printed %q, want it to contain %q", out, line)
	}
}
