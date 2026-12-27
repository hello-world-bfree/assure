package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
	"github.com/hello-world-bfree/assure/internal/adapterproto"
)

const (
	declarationSuffix = "_sensitivity_test.go"
	declarationPrefix = "Sensitivity"
	declarationType   = "func() (map[string]map[string]float64, map[string]float64, func(map[string]float64) (map[string]float64, error))"
	wrongDeclaration  = "the declaration is malformed: its signature is not " + declarationType
)

// scanDriver is the part of the generated file after its package clause. It is compiled by the
// project's Go version, into the project's package: its imports are renamed because a package-level
// declaration may have the same name as an import.
//
//go:embed scan_driver.go.txt
var scanDriver string

func (t goTarget) isScan() bool {
	return strings.HasSuffix(t.path, declarationSuffix) && isTestName(t.name, declarationPrefix)
}

// driverTest is the generated test that runs the declaration. The package under test and its external
// test package can both declare a target of the same name, and share one test binary.
func (t goTarget) driverTest() string {
	sum := sha256.Sum256([]byte(t.path + "\x00" + t.name))
	return fmt.Sprintf("TestAssureScan%x", sum[:8])
}

// declarations lists the sensitivity functions in decls. malformed holds those with another
// signature: a driver that called one would not compile, nor would the rest of its package.
func declarations(decls []ast.Decl) (names, malformed []string) {
	for _, d := range decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || !isTestName(fn.Name.Name, declarationPrefix) ||
			slices.Contains(names, fn.Name.Name) || slices.Contains(malformed, fn.Name.Name) {
			continue
		}
		if fn.Type.TypeParams == nil && typeText(fn.Type) == declarationType {
			names = append(names, fn.Name.Name)
		} else {
			malformed = append(malformed, fn.Name.Name)
		}
	}
	return names, malformed
}

// typeText prints a type without the names of parameters and results.
func typeText(e ast.Expr) string {
	fn, ok := e.(*ast.FuncType)
	if !ok {
		return types.ExprString(e)
	}
	list := func(fs *ast.FieldList) []string {
		var out []string
		if fs != nil {
			for _, f := range fs.List {
				out = append(out, slices.Repeat([]string{typeText(f.Type)}, max(len(f.Names), 1))...)
			}
		}
		return out
	}
	text := "func(" + strings.Join(list(fn.Params), ", ") + ")"
	switch results := list(fn.Results); len(results) {
	case 0:
		return text
	case 1:
		return text + " " + results[0]
	default:
		return text + " (" + strings.Join(results, ", ") + ")"
	}
}

// onlyDeclares reports whether a file holds sensitivity targets and no test.
func onlyDeclares(file string, src []byte) bool {
	if !strings.HasSuffix(file, declarationSuffix) {
		return false
	}
	f, err := parser.ParseFile(token.NewFileSet(), "", src, parser.SkipObjectResolution)
	if err != nil {
		return false
	}
	names, malformed := declarations(f.Decls)
	tests, err := testFuncs(src)
	return err == nil && len(tests) == 0 && len(names)+len(malformed) > 0
}

// writeDrivers generates the tests that run the declarations among targets, which share a directory.
func (r *campaignRun) writeDrivers(targets []goTarget) error {
	files := map[string]string{}
	for _, t := range targets {
		if !t.isScan() {
			continue
		}
		source := filepath.Join(r.root, filepath.FromSlash(t.path))
		f, err := parser.ParseFile(token.NewFileSet(), source, nil, parser.PackageClauseOnly)
		if err != nil {
			return err
		}
		// The package name is not last, where one such as "linux" would be a build constraint.
		file := filepath.Join(filepath.Dir(source), "assure_"+f.Name.Name+"_scan_test.go")
		if files[file] == "" {
			files[file] = "package " + f.Name.Name + "\n\n" + scanDriver
		}
		files[file] += fmt.Sprintf("\nfunc %s(t *assureTesting.T) { assureScan(t, %s) }\n", t.driverTest(), t.name)
	}
	for file, src := range files {
		if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// scan runs a declaration's driver until ctx is done. Extra args go to the test binary.
func (r *campaignRun) scan(ctx context.Context, bin string, t goTarget, baseOnly bool, args ...string) (adapterkit.Scan, error) {
	results, err := os.CreateTemp(filepath.Join(r.tmp, "bin"), "scan-*.jsonl")
	if err != nil {
		return adapterkit.Scan{}, err
	}
	file := results.Name()
	if err := results.Close(); err != nil {
		return adapterkit.Scan{}, err
	}
	env := []string{"ASSURE_SCAN_FILE=" + file, "ASSURE_SCAN_BASE_ONLY="}
	if baseOnly {
		env[1] += "1"
	}
	res, err := r.exec(ctx, bin, t.dir(), env, append([]string{"-test.run=^" + t.driverTest() + "$"}, args...)...)
	stopped := expired(ctx)
	if err != nil && !stopped {
		return adapterkit.Scan{}, err
	}
	s, err := adapterkit.ReadScan(file, t.path, t.name, baseOnly)
	if err == nil && !stopped {
		s.Crashed(t.path, t.name, fmt.Sprintf("the test binary exited %d before the run ended: %s", res.Code, adapterkit.CapText(res.Output)))
	}
	return s, err
}

// measureScan runs a declaration at its base points. A malformed one has a report instead of coverage.
func (r *campaignRun) measureScan(ctx context.Context, bin string, t goTarget, inTree map[string]string) (c adapterkit.CoveredTarget, malformed *adapterproto.CampaignTarget, err error) {
	c = adapterkit.CoveredTarget{Path: t.path, Name: t.name, Kind: adapterproto.SensitivityTarget, Lines: map[string][]int{}}
	profile := bin + "." + t.driverTest() + ".cover"
	s, err := r.scan(ctx, bin, t, true, "-test.coverprofile="+profile)
	switch {
	case err != nil || expired(ctx):
		return c, nil, err
	case s.Malformed != "":
		rep, _ := s.Report(t.report("", ""))
		return c, &rep, nil
	case s.Failure != "":
		c.Failure = s.Failure
		return c, nil, nil
	}
	c.Lines, err = profileLines(profile, inTree)
	return c, nil, err
}

func (r *campaignRun) measureAny(ctx context.Context, bin string, t goTarget, inTree map[string]string) (adapterkit.CoveredTarget, *adapterproto.CampaignTarget, error) {
	if t.isScan() {
		return r.measureScan(ctx, bin, t, inTree)
	}
	c, err := r.measure(ctx, bin, t, inTree)
	return c, nil, err
}

func (r *campaignRun) scanTarget(ctx context.Context, t readyTarget, share time.Duration) (adapterproto.CampaignTarget, []adapterproto.Measurement) {
	start := time.Now()
	run, cancel := context.WithTimeout(ctx, share)
	defer cancel()
	s, err := r.scan(run, t.bin, t.goTarget, false)
	rep := t.report("not-run", "")
	rep.Seconds = time.Since(start).Seconds()
	if err != nil {
		rep.Reason = err.Error()
		return rep, nil
	}
	return s.Report(rep)
}
