package main

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/hello-world-bfree/assure/internal/adapterkit"
	"github.com/hello-world-bfree/assure/internal/adapterproto"
)

const (
	rapidPath = "pgregory.net/rapid"
	// Each package's build already uses every core; a few at once hide the time spent linking.
	discoverWorkers = 4
)

// campaignRun is one campaign's copy of the work tree. root is the manifest root inside that copy.
type campaignRun struct {
	args adapterkit.CampaignArgs
	root string
	tmp  string
	seed string
	bins int
	mu   sync.Mutex
}

type goTarget struct{ path, name string }

func (t goTarget) dir() string  { return path.Dir(t.path) }
func (t goTarget) isFuzz() bool { return strings.HasPrefix(t.name, "Fuzz") }
func (t goTarget) run() string  { return "^" + t.name + "$" }

func (t goTarget) report(status, reason string) adapterproto.CampaignTarget {
	rep := adapterproto.CampaignTarget{Name: t.name, Path: t.path, FoundBy: "coverage", Status: status, Reason: reason}
	if t.isScan() {
		rep.Kind = adapterproto.SensitivityTarget
	}
	return rep
}

// discovery splits the targets that matter to the scope into those left to fuzz and those whose
// outcome is already known.
type discovery struct {
	ready   []goTarget
	settled []adapterproto.CampaignTarget
}

type testPackage struct {
	mod, dir  string // slash-separated, relative to the root
	targets   []goTarget
	malformed []goTarget
}

func (r *campaignRun) discover(ctx context.Context) (discovery, error) {
	covered, cached := adapterkit.ReadCoverage(r.args.CoverageCache, ".")
	var d discovery
	if !cached {
		var err error
		if covered, d.settled, err = r.gather(ctx); err != nil {
			return d, err
		}
		if len(d.settled) == 0 {
			if err := adapterkit.WriteCoverage(r.args.CoverageCache, ".", covered); err != nil {
				return d, err
			}
		}
	}
	for _, t := range covered {
		gt := goTarget{path: t.Path, name: t.Name}
		switch {
		case t.Failure != "":
			d.settled = append(d.settled, gt.report("failing", t.Failure))
		case t.Reaches(r.args.Scope):
			d.ready = append(d.ready, gt)
		}
	}
	return d, nil
}

// gather runs every candidate once with the fixed seed. unmeasured holds the ones whose coverage it
// could not get, which are reported instead of being left out.
func (r *campaignRun) gather(ctx context.Context) (covered []adapterkit.CoveredTarget, unmeasured []adapterproto.CampaignTarget, err error) {
	mods, err := r.modules()
	if err != nil {
		return nil, nil, err
	}
	var pkgs []testPackage
	dirs := map[string]map[string]string{}
	for _, m := range mods {
		found, inTree, err := r.testPackages(m, mods)
		if err != nil {
			return nil, nil, err
		}
		pkgs = append(pkgs, found...)
		dirs[m.dir] = inTree
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []error
	slots := make(chan struct{}, discoverWorkers)
	for _, p := range pkgs {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			c, u, err := r.gatherPackage(ctx, p, mods, dirs[p.mod])
			mu.Lock()
			defer mu.Unlock()
			covered, unmeasured, errs = append(covered, c...), append(unmeasured, u...), append(errs, err)
		})
	}
	wg.Wait()
	slices.SortFunc(covered, func(a, b adapterkit.CoveredTarget) int {
		return strings.Compare(a.Path+"\x00"+a.Name, b.Path+"\x00"+b.Name)
	})
	slices.SortFunc(unmeasured, func(a, b adapterproto.CampaignTarget) int {
		return strings.Compare(a.Path+"\x00"+a.Name, b.Path+"\x00"+b.Name)
	})
	return covered, unmeasured, errors.Join(errs...)
}

type goModule struct{ dir, path string }

func (r *campaignRun) modules() ([]goModule, error) {
	var out []goModule
	err := filepath.WalkDir(r.root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := adapterkit.RelSlash(r.root, p)
		if e.IsDir() || e.Name() != "go.mod" || ignoredByGo(rel) {
			return nil
		}
		dir := path.Dir(rel)
		name, err := adapterkit.ToolOutput(filepath.Dir(p), "go", "list", "-m", "-f", "{{if .Main}}{{.Dir}}\t{{.Path}}{{end}}")
		if err != nil {
			return err
		}
		// In a workspace, go list -m names every module of the workspace.
		for l := range strings.SplitSeq(name, "\n") {
			modDir, modPath, ok := strings.Cut(l, "\t")
			if ok && realPath(modDir) == realPath(filepath.Dir(p)) {
				out = append(out, goModule{dir: dir, path: modPath})
			}
		}
		return nil
	})
	return out, err
}

func modulePatterns(m goModule, mods []goModule) []string {
	patterns := []string{"./..."}
	for _, o := range mods {
		if o != m {
			patterns = append(patterns, o.path+"/...")
		}
	}
	return patterns
}

// testPackages lists a module's packages that hold a candidate target. inTree maps the import path
// of each package the module can build from this copy to its directory: a property may cover another
// module that go.mod replaces with a path in the repository.
func (r *campaignRun) testPackages(m goModule, mods []goModule) (pkgs []testPackage, inTree map[string]string, err error) {
	args := append([]string{"list", "-e", "-f", "{{.ImportPath}}\t{{.Dir}}\t{{join .TestGoFiles \"/\"}}/{{join .XTestGoFiles \"/\"}}"}, modulePatterns(m, mods)...)
	modDir := filepath.Join(r.root, filepath.FromSlash(m.dir))
	stdout, stderr, code, err := runTool(modDir, "go", args...)
	if err != nil {
		return nil, nil, err
	}
	if code != 0 {
		return nil, nil, fmt.Errorf("go list in %s: exit %d: %s", m.dir, code, adapterkit.CapText(stderr))
	}
	inTree = map[string]string{}
	for l := range strings.SplitSeq(string(stdout), "\n") {
		f := strings.SplitN(l, "\t", 3)
		if len(f) != 3 || f[1] == "" {
			continue
		}
		dir := adapterkit.RelSlash(r.root, realPath(f[1]))
		if !filepath.IsLocal(filepath.FromSlash(dir)) {
			continue
		}
		inTree[f[0]] = dir
		if owner, ok := moduleOf(r.root, dir); !ok || owner != m.dir {
			continue
		}
		p := testPackage{mod: m.dir, dir: dir}
		for name := range strings.SplitSeq(f[2], "/") {
			if name == "" {
				continue
			}
			ts, malformed, err := r.candidates(path.Join(dir, name))
			if err != nil {
				return nil, nil, err
			}
			p.targets, p.malformed = append(p.targets, ts...), append(p.malformed, malformed...)
		}
		if len(p.targets)+len(p.malformed) > 0 {
			pkgs = append(pkgs, p)
		}
	}
	return pkgs, inTree, nil
}

func (r *campaignRun) candidates(file string) (targets, malformed []goTarget, err error) {
	src, err := os.ReadFile(filepath.Join(r.root, filepath.FromSlash(file)))
	if err != nil {
		return nil, nil, err
	}
	names, wrong := candidateNames(src), []string(nil)
	if strings.HasSuffix(file, declarationSuffix) {
		_, decls := parseDecls(src)
		scans, malformed := declarations(decls)
		names, wrong = append(names, scans...), malformed
	}
	for _, n := range names {
		targets = append(targets, goTarget{path: file, name: n})
	}
	for _, n := range wrong {
		malformed = append(malformed, goTarget{path: file, name: n})
	}
	return targets, malformed, nil
}

// candidateNames lists the fuzz targets in a test file, and the tests whose own body runs a rapid
// property. A file with a syntax error still yields its targets: their package does not build, and
// that is reported for each of them.
func candidateNames(src []byte) []string {
	f, decls := parseDecls(src)
	if f == nil {
		return nil
	}
	rapidName := ""
	for _, imp := range f.Imports {
		if p, err := strconv.Unquote(imp.Path.Value); err == nil && p == rapidPath {
			rapidName = "rapid"
			if imp.Name != nil {
				rapidName = imp.Name.Name
			}
		}
	}
	var out []string
	for _, d := range decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || slices.Contains(out, fn.Name.Name) {
			continue
		}
		name, param := fn.Name.Name, testParam(fn)
		if param == "F" && isTestName(name, "Fuzz") || param == "T" && isTestName(name, "Test") && checksProperty(fn, rapidName) {
			out = append(out, name)
		}
	}
	return out
}

func parseDecls(src []byte) (*ast.File, []ast.Decl) {
	const mode = parser.SkipObjectResolution | parser.AllErrors
	f, err := parser.ParseFile(token.NewFileSet(), "", src, mode)
	if f == nil {
		return nil, nil
	}
	if err != nil {
		return f, append(f.Decls, eachFunc(src, mode)...)
	}
	return f, f.Decls
}

var topLevelFunc = regexp.MustCompile(`(?m)^func\b`)

// eachFunc parses each function of a file on its own, since the parser can drop the declarations that
// follow a syntax error.
func eachFunc(src []byte, mode parser.Mode) []ast.Decl {
	const header = "package p\n"
	var out []ast.Decl
	end := 0
	for _, at := range topLevelFunc.FindAllIndex(src, -1) {
		if at[0] < end {
			continue // a line of a raw string or comment in the function before
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "", append([]byte(header), src[at[0]:]...), mode)
		if f == nil || len(f.Decls) == 0 {
			continue
		}
		out = append(out, f.Decls[0])
		stop := fset.Position(f.Decls[0].End()).Offset
		// Only a function without an error of its own is known to end where the parser says.
		if errs, ok := errors.AsType[scanner.ErrorList](err); err == nil || ok && errs[0].Pos.Offset >= stop {
			end = at[0] + stop - len(header)
		}
	}
	return out
}

func checksProperty(fn *ast.FuncDecl, rapidName string) bool {
	if rapidName == "" || fn.Body == nil {
		return false
	}
	found := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return !found
		}
		switch f := call.Fun.(type) {
		case *ast.SelectorExpr:
			x, ok := f.X.(*ast.Ident)
			found = found || ok && x.Name == rapidName && isCheck(f.Sel.Name)
		case *ast.Ident:
			found = found || rapidName == "." && isCheck(f.Name)
		}
		return !found
	})
	return found
}

func isCheck(name string) bool { return name == "Check" || name == "MakeCheck" }

func (r *campaignRun) gatherPackage(ctx context.Context, p testPackage, mods []goModule, inTree map[string]string) ([]adapterkit.CoveredTarget, []adapterproto.CampaignTarget, error) {
	unmeasured := func(ts []goTarget, reason string) []adapterproto.CampaignTarget {
		out := make([]adapterproto.CampaignTarget, len(ts))
		for i, t := range ts {
			out[i] = t.report("not-run", reason)
		}
		return out
	}
	failed := unmeasured(p.malformed, wrongDeclaration)
	if len(p.targets) == 0 {
		return nil, failed, nil
	}
	const late = "the budget ended before target discovery had measured which lines it runs"
	mod := goModule{}
	for _, m := range mods {
		if m.dir == p.mod {
			mod = m
		}
	}
	if err := r.writeDrivers(p.targets); err != nil {
		return nil, nil, err
	}
	bin, msg, err := r.build(ctx, p.mod, p.dir, "-covermode=set", "-coverpkg="+strings.Join(modulePatterns(mod, mods), ","))
	switch {
	case expired(ctx):
		return nil, append(failed, unmeasured(p.targets, late)...), nil
	case err != nil:
		return nil, nil, err
	case msg != "":
		return nil, append(failed, unmeasured(p.targets, "its test binary does not build: "+msg)...), nil
	}
	var covered []adapterkit.CoveredTarget
	for i, t := range p.targets {
		c, malformed, err := r.measureAny(ctx, bin, t, inTree)
		if expired(ctx) {
			return covered, append(failed, unmeasured(p.targets[i:], late)...), nil
		}
		if err != nil {
			failed = append(failed, t.report("not-run", "which lines it runs could not be measured: "+err.Error()))
			continue
		}
		if malformed != nil {
			failed = append(failed, *malformed)
			continue
		}
		covered = append(covered, c)
	}
	return covered, failed, nil
}

func (r *campaignRun) measure(ctx context.Context, bin string, t goTarget, inTree map[string]string) (adapterkit.CoveredTarget, error) {
	c := adapterkit.CoveredTarget{Path: t.path, Name: t.name, Lines: map[string][]int{}}
	profile := bin + "." + t.name + ".cover"
	res, err := r.exec(ctx, bin, t.dir(), []string{"RAPID_SEED=" + r.seed}, "-test.run="+t.run(), "-test.coverprofile="+profile)
	if err != nil {
		return c, err
	}
	if res.Code != 0 {
		// A failing test binary writes an empty profile, so which lines the target runs is unknown.
		c.Failure = "fails with its fixed seed in a copy of the work tree: " + adapterkit.CapText(res.Output)
		return c, nil
	}
	c.Lines, err = profileLines(profile, inTree)
	return c, err
}

// profileLines reads the lines a run executed from its coverage profile, and deletes the profile.
func profileLines(profile string, inTree map[string]string) (map[string][]int, error) {
	data, err := os.ReadFile(profile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("its test binary exited 0 without writing a coverage profile, as when TestMain exits before running the tests")
	}
	if err != nil {
		return nil, err
	}
	out := map[string][]int{}
	hits, err := parseProfile(data)
	if err != nil {
		return nil, err
	}
	for file, lines := range hits {
		dir, ok := inTree[path.Dir(file)]
		if !ok {
			continue
		}
		maps.DeleteFunc(lines, func(_, count int) bool { return count == 0 })
		if len(lines) > 0 {
			out[path.Join(dir, path.Base(file))] = slices.Sorted(maps.Keys(lines))
		}
	}
	return out, os.Remove(profile)
}

// build compiles a package's test binary. msg is the compiler's output when the package is at fault.
func (r *campaignRun) build(ctx context.Context, mod, dir string, flags ...string) (bin, msg string, err error) {
	r.mu.Lock()
	r.bins++
	bin = filepath.Join(r.tmp, "bin", strconv.Itoa(r.bins)+".test")
	r.mu.Unlock()
	args := append([]string{"test", "-c", "-o", bin}, flags...)
	cmd := exec.CommandContext(ctx, "go", append(args, "./"+inModule(mod, dir))...)
	cmd.Dir = filepath.Join(r.root, filepath.FromSlash(mod))
	cmd.Env = append(cmd.Environ(), r.tempEnv()...)
	res, err := adapterkit.RunLogged(ctx, cmd, bin+".log")
	if err != nil || res.Code == 0 {
		return bin, "", err
	}
	return "", adapterkit.CapText(res.Output), nil
}

func inModule(mod, dir string) string {
	if mod == "." {
		return dir
	}
	return path.Clean(strings.TrimPrefix(strings.TrimPrefix(dir, mod), "/"))
}

func expired(ctx context.Context) bool { return ctx.Err() != nil }
