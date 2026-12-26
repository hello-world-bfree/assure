package adapterkit

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

type CampaignArgs struct {
	Scope         Scope
	Budget        time.Duration
	Seed          uint64
	Out           string
	Crashers      string
	CoverageCache string
}

func ParseCampaign(args []string) (CampaignArgs, error) {
	fs := flag.NewFlagSet("campaign", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	scope := fs.String("scope", "", "scope file naming the paths and line ranges to fuzz")
	budget := fs.String("budget", "", "time to spend, including target discovery")
	seed := fs.String("seed", "", "decimal seed every run's seed is derived from")
	out := fs.String("out", "", "directory for evidence files")
	crashers := fs.String("crashers", "", "directory failing inputs are saved in")
	cache := fs.String("coverage-cache", "", "directory holding this commit's discovery coverage")
	if err := fs.Parse(args); err != nil {
		return CampaignArgs{}, err
	}
	if fs.NArg() > 0 {
		return CampaignArgs{}, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	for _, name := range []string{"scope", "budget", "seed", "out", "crashers"} {
		if fs.Lookup(name).Value.String() == "" {
			return CampaignArgs{}, errors.New("missing --" + name)
		}
	}
	ca := CampaignArgs{Out: *out, Crashers: *crashers, CoverageCache: *cache}
	var err error
	if ca.Budget, err = time.ParseDuration(*budget); err != nil {
		return CampaignArgs{}, fmt.Errorf("--budget: %w", err)
	}
	if ca.Budget <= 0 {
		return CampaignArgs{}, fmt.Errorf("--budget: %s is not a positive duration", *budget)
	}
	if ca.Seed, err = strconv.ParseUint(*seed, 10, 64); err != nil {
		return CampaignArgs{}, fmt.Errorf("--seed: %w", err)
	}
	if ca.Scope, err = ReadScope(*scope); err != nil {
		return CampaignArgs{}, fmt.Errorf("--scope: %w", err)
	}
	return ca, nil
}

// RunSeed gives each run of each target its own seed, so a campaign's one recorded seed fixes them all.
func RunSeed(campaign uint64, path, name string, run int) uint64 {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%d %q %q %d", campaign, path, name, run)
	return binary.BigEndian.Uint64(h.Sum(nil))
}

func CrasherDir(path, name string, artifact []byte) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%q %q ", path, name)
	_, _ = h.Write(artifact)
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// ShellQuote makes one word of a reproduce command, which the user pastes into a shell.
func ShellQuote(s string) string {
	safe := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./=:,+@", r)
	}
	if s != "" && !strings.ContainsFunc(s, func(r rune) bool { return !safe(r) }) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
