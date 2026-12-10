package poc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/intelligence"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/specscore-cli/pkg/cci"
)

const (
	// DefaultS1Seed is the deterministic default PRNG seed for the S1 real-edit invalidation benchmark.
	DefaultS1Seed int64 = 20261210

	// DefaultS1Edits is the default number of randomized Go AST edits for S1.
	DefaultS1Edits = 100
)

// S1BenchmarkResult captures fixed-seed randomized real-edit + indexer.Sync invalidation
// stress results with per-hit fresh-compile verification.
type S1BenchmarkResult struct {
	Seed                        int64    `json:"seed"`
	EditsExecuted               int      `json:"editsExecuted"`
	SyncCalls                   int      `json:"syncCalls"`
	SourcePackages              []string `json:"sourcePackages"`
	SourceFiles                 int      `json:"sourceFiles"`
	TrackedBriefs               int      `json:"trackedBriefs"`
	TotalQueries                int      `json:"totalQueries"`
	TotalCacheHits              int      `json:"totalCacheHits"`
	FreshVerifyChecks           int      `json:"freshVerifyChecks"`
	StaleHits                   int      `json:"staleHits"`
	StaleHitDetails             []string `json:"staleHitDetails,omitempty"`
	AffectedQueries             int      `json:"affectedQueries"`
	AffectedInvalidated         int      `json:"affectedInvalidated"`
	AffectedInvalidationRate    float64  `json:"affectedInvalidationRate"`
	UnaffectedQueries           int      `json:"unaffectedQueries"`
	UnaffectedRetainedHits      int      `json:"unaffectedRetainedHits"`
	UnrelatedBriefRetentionRate float64  `json:"unrelatedBriefRetentionRate"`
	CCIStoreVerified            bool     `json:"cciStoreVerified"`
	CCILedgerEntries            int      `json:"cciLedgerEntries"`
	DurationMs                  float64  `json:"durationMs"`
}

type s1BriefSpec struct {
	kind   string // "symbol" | "component" | "impact"
	target string
	label  string
}

// RunS1InvalidationBenchmark copies a multi-package Go subset of repoRoot into a temporary
// directory, runs numEdits deterministic AST/statement/comment/call mutations using seed,
// invokes indexer.Sync after every edit, queries affected and unaffected briefs through CCICache,
// and verifies every cache hit against a fresh uncached compile to assert 0 stale hits.
func RunS1InvalidationBenchmark(repoRoot string, seed int64, numEdits int) (*S1BenchmarkResult, error) {
	if numEdits <= 0 {
		numEdits = DefaultS1Edits
	}
	start := time.Now()

	pkgs := []string{"model", "openflange", "query", "resolve", "store"}
	tmpDir, err := os.MkdirTemp("", "codegrapher-s1-repo-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	cciDir, err := os.MkdirTemp("", "codegrapher-s1-cci-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(cciDir) }()

	if _, err := copyFileBytes(filepath.Join(repoRoot, "go.mod"), filepath.Join(tmpDir, "go.mod")); err != nil {
		return nil, fmt.Errorf("copy go.mod: %w", err)
	}
	if sumData, serr := os.ReadFile(filepath.Join(repoRoot, "go.sum")); serr == nil {
		_ = os.WriteFile(filepath.Join(tmpDir, "go.sum"), sumData, 0o644)
	}

	var editableFiles []string
	totalCopiedFiles := 0
	for _, pkg := range pkgs {
		pkgDir := filepath.Join(repoRoot, pkg)
		entries, err := os.ReadDir(pkgDir)
		if err != nil {
			return nil, fmt.Errorf("read package %s: %w", pkg, err)
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".go") {
				continue
			}
			rel := filepath.ToSlash(filepath.Join(pkg, ent.Name()))
			src := filepath.Join(repoRoot, filepath.FromSlash(rel))
			dst := filepath.Join(tmpDir, filepath.FromSlash(rel))
			if _, err := copyFileBytes(src, dst); err != nil {
				return nil, fmt.Errorf("copy %s: %w", rel, err)
			}
			totalCopiedFiles++
			if !strings.HasSuffix(ent.Name(), "_test.go") && hasEditableFuncDecl(dst) {
				editableFiles = append(editableFiles, rel)
			}
		}
	}
	if len(editableFiles) == 0 {
		return nil, fmt.Errorf("no editable Go files found in %v", pkgs)
	}
	sort.Strings(editableFiles)

	idx, initRes, err := indexer.Init(tmpDir, indexer.Options{})
	if err != nil {
		return nil, fmt.Errorf("indexer.Init: %w", err)
	}
	defer func() { _ = idx.Close() }()
	if !initRes.Success {
		return nil, fmt.Errorf("indexer.Init errors: %+v", initRes.Errors)
	}

	fc, err := intelligence.NewFileCache(filepath.Join(tmpDir, ".codegraph", "intelligence-cache"))
	if err != nil {
		return nil, err
	}
	gitClean := false
	fixedNow := time.Unix(1735000000, 0)
	cciCache, err := intelligence.NewCCICache(intelligence.CCICacheConfig{
		StoreDir:      cciDir,
		LedgerPath:    filepath.Join(cciDir, "ledger.jsonl"),
		PrincipalID:   "bench:s1",
		ProjectRoot:   tmpDir,
		LocalFallback: fc,
		Now:           func() time.Time { return fixedNow },
		GitDirty:      &gitClean,
	})
	if err != nil {
		return nil, err
	}

	fixedNowMs := func() int64 { return 1735000000000 }
	compCached := intelligence.NewMultiStoreCompiler(
		idx.Stores(),
		intelligence.WithProjectRoot(tmpDir),
		intelligence.WithCache(cciCache),
		intelligence.WithNowFunc(fixedNowMs),
	)

	tracked, err := selectS1BriefSpecs(idx, pkgs)
	if err != nil {
		return nil, fmt.Errorf("select S1 briefs: %w", err)
	}

	// Warm all tracked briefs and capture initial dependency sets.
	depsByBrief := make(map[string][]string, len(tracked))
	for _, spec := range tracked {
		node, _, qerr := runS1Brief(compCached, spec)
		if qerr != nil {
			return nil, fmt.Errorf("initial warm %s: %w", spec.label, qerr)
		}
		depsByBrief[spec.label] = append([]string(nil), node.DependencyFiles...)
	}

	rng := rand.New(rand.NewSource(seed))
	res := &S1BenchmarkResult{
		Seed:           seed,
		EditsExecuted:  numEdits,
		SourcePackages: pkgs,
		SourceFiles:    totalCopiedFiles,
		TrackedBriefs:  len(tracked),
	}

	for step := 0; step < numEdits; step++ {
		relFile := editableFiles[rng.Intn(len(editableFiles))]
		fullPath := filepath.Join(tmpDir, filepath.FromSlash(relFile))
		if err := applyRandomGoASTEdit(fullPath, step, rng); err != nil {
			return nil, fmt.Errorf("step %d edit %s: %w", step, relFile, err)
		}

		syncRes := idx.Sync(indexer.Options{})
		res.SyncCalls++
		if len(syncRes.Errors) > 0 {
			return nil, fmt.Errorf("step %d indexer.Sync error: %+v", step, syncRes.Errors)
		}

		compFresh := intelligence.NewMultiStoreCompiler(
			idx.Stores(),
			intelligence.WithProjectRoot(tmpDir),
			intelligence.WithCache(intelligence.NewMemoryCache()),
			intelligence.WithNowFunc(fixedNowMs),
		)

		for _, spec := range tracked {
			prevDeps := depsByBrief[spec.label]
			expectedAffected := slices.Contains(prevDeps, relFile)

			node, cachedJSON, qerr := runS1Brief(compCached, spec)
			if qerr != nil {
				return nil, fmt.Errorf("step %d query %s: %w", step, spec.label, qerr)
			}
			res.TotalQueries++

			if expectedAffected {
				res.AffectedQueries++
				if !node.CacheHit {
					res.AffectedInvalidated++
				}
			} else {
				res.UnaffectedQueries++
				if node.CacheHit {
					res.UnaffectedRetainedHits++
				}
			}

			if node.CacheHit {
				res.TotalCacheHits++
				res.FreshVerifyChecks++
				_, freshJSON, ferr := runS1Brief(compFresh, spec)
				if ferr != nil {
					return nil, fmt.Errorf("step %d fresh verify %s: %w", step, spec.label, ferr)
				}
				if !bytes.Equal(cachedJSON, freshJSON) {
					res.StaleHits++
					if len(res.StaleHitDetails) < 10 {
						res.StaleHitDetails = append(res.StaleHitDetails,
							fmt.Sprintf("step=%d edited=%s brief=%s", step, relFile, spec.label))
					}
				}
			}

			depsByBrief[spec.label] = append([]string(nil), node.DependencyFiles...)
		}
	}

	if res.AffectedQueries > 0 {
		res.AffectedInvalidationRate = float64(res.AffectedInvalidated) / float64(res.AffectedQueries)
	}
	if res.UnaffectedQueries > 0 {
		res.UnrelatedBriefRetentionRate = float64(res.UnaffectedRetainedHits) / float64(res.UnaffectedQueries)
	}

	entries, lerr := cci.ReadLedger(cciCache.LedgerPath())
	if lerr == nil && len(entries) > 0 {
		res.CCILedgerEntries = len(entries)
		res.CCIStoreVerified = true
	}
	res.DurationMs = msSince(start)
	return res, nil
}

func selectS1BriefSpecs(idx *indexer.Indexer, pkgs []string) ([]s1BriefSpec, error) {
	var specs []s1BriefSpec
	for _, pkg := range pkgs {
		specs = append(specs, s1BriefSpec{
			kind:   "component",
			target: pkg,
			label:  "component:" + pkg,
		})
	}

	var allFuncs []model.Node
	for _, s := range idx.Stores() {
		ns, err := s.AllNodes()
		if err != nil {
			continue
		}
		for _, n := range ns {
			if n.Kind == model.KindFunction && !strings.HasSuffix(n.FilePath, "_test.go") &&
				n.Name != "" && !strings.HasPrefix(n.Name, "init") && !strings.HasPrefix(n.Name, "s1") {
				allFuncs = append(allFuncs, n)
			}
		}
	}
	// Keep only uniquely named functions so symbol lookup is unambiguous.
	nameCount := make(map[string]int, len(allFuncs))
	for _, n := range allFuncs {
		nameCount[n.Name]++
	}
	sort.Slice(allFuncs, func(i, j int) bool {
		if allFuncs[i].FilePath != allFuncs[j].FilePath {
			return allFuncs[i].FilePath < allFuncs[j].FilePath
		}
		return allFuncs[i].Name < allFuncs[j].Name
	})

	perPkg := make(map[string]int)
	var impactTargets []string
	for _, n := range allFuncs {
		if nameCount[n.Name] != 1 {
			continue
		}
		pkg := strings.Split(filepath.ToSlash(n.FilePath), "/")[0]
		if perPkg[pkg] >= 2 {
			continue
		}
		perPkg[pkg]++
		specs = append(specs, s1BriefSpec{
			kind:   "symbol",
			target: n.Name,
			label:  "symbol:" + n.Name,
		})
		if len(impactTargets) < 2 && ast.IsExported(n.Name) {
			impactTargets = append(impactTargets, n.Name)
		}
	}
	for _, tgt := range impactTargets {
		specs = append(specs, s1BriefSpec{
			kind:   "impact",
			target: tgt,
			label:  "impact:" + tgt,
		})
	}
	if len(specs) < len(pkgs)+2 {
		return nil, fmt.Errorf("insufficient uniquely named symbols found (%d)", len(specs))
	}
	return specs, nil
}

func runS1Brief(comp *intelligence.Compiler, spec s1BriefSpec) (*intelligence.IntelligenceNode, []byte, error) {
	switch spec.kind {
	case "symbol":
		b, err := comp.GetSymbolBrief(spec.target)
		if err != nil {
			return nil, nil, err
		}
		norm := *b
		normNode := *b.Node
		normNode.CacheHit = false
		norm.Node = &normNode
		raw, merr := json.Marshal(norm)
		return b.Node, raw, merr
	case "component":
		b, err := comp.GetComponentBrief(spec.target)
		if err != nil {
			return nil, nil, err
		}
		norm := *b
		normNode := *b.Node
		normNode.CacheHit = false
		norm.Node = &normNode
		raw, merr := json.Marshal(norm)
		return b.Node, raw, merr
	case "impact":
		b, err := comp.GetChangeImpact(spec.target, 2)
		if err != nil {
			return nil, nil, err
		}
		norm := *b
		normNode := *b.Node
		normNode.CacheHit = false
		norm.Node = &normNode
		raw, merr := json.Marshal(norm)
		return b.Node, raw, merr
	default:
		return nil, nil, fmt.Errorf("unknown S1 brief kind %q", spec.kind)
	}
}

func hasEditableFuncDecl(path string) bool {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		return false
	}
	for _, decl := range f.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
			return true
		}
	}
	return false
}

func applyRandomGoASTEdit(path string, step int, rng *rand.Rand) error {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}

	var funcs []*ast.FuncDecl
	hasHelper := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		if fn.Name.Name == "s1NoopProbe" {
			hasHelper = true
			continue
		}
		funcs = append(funcs, fn)
	}
	if len(funcs) == 0 {
		return fmt.Errorf("no editable FuncDecl in %s", path)
	}

	targetFn := funcs[rng.Intn(len(funcs))]
	kind := rng.Intn(3)

	switch kind {
	case 0:
		// Statement mutation inside function body: insert/replace `_ = "s1_stmt_<step>"`.
		stmt := &ast.AssignStmt{
			Lhs: []ast.Expr{ast.NewIdent("_")},
			Tok: token.ASSIGN,
			Rhs: []ast.Expr{&ast.BasicLit{
				Kind:  token.STRING,
				Value: strconv.Quote(fmt.Sprintf("s1_stmt_%d", step)),
			}},
		}
		targetFn.Body.List = append([]ast.Stmt{stmt}, targetFn.Body.List...)

	case 1:
		// Docstring / comment mutation on a real function declaration.
		commentText := fmt.Sprintf("// S1 doc edit step %d.", step)
		if targetFn.Doc == nil {
			pos := targetFn.Pos()
			cg := &ast.CommentGroup{
				List: []*ast.Comment{{Slash: pos - 1, Text: commentText}},
			}
			targetFn.Doc = cg
			file.Comments = append(file.Comments, cg)
		} else {
			last := targetFn.Doc.List[len(targetFn.Doc.List)-1]
			if strings.HasPrefix(last.Text, "// S1 doc edit step ") {
				last.Text = commentText
			} else {
				targetFn.Doc.List = append(targetFn.Doc.List, &ast.Comment{
					Slash: last.End(),
					Text:  commentText,
				})
			}
		}

	case 2:
		// Call-edge + helper AST mutation: ensure `s1NoopProbe` exists and invoke it inside targetFn.
		if !hasHelper {
			helper := &ast.FuncDecl{
				Name: ast.NewIdent("s1NoopProbe"),
				Type: &ast.FuncType{
					Params: &ast.FieldList{
						List: []*ast.Field{{
							Names: []*ast.Ident{ast.NewIdent("v")},
							Type:  ast.NewIdent("int"),
						}},
					},
					Results: &ast.FieldList{
						List: []*ast.Field{{Type: ast.NewIdent("int")}},
					},
				},
				Body: &ast.BlockStmt{
					List: []ast.Stmt{&ast.ReturnStmt{
						Results: []ast.Expr{ast.NewIdent("v")},
					}},
				},
			}
			file.Decls = append(file.Decls, helper)
		}
		callStmt := &ast.AssignStmt{
			Lhs: []ast.Expr{ast.NewIdent("_")},
			Tok: token.ASSIGN,
			Rhs: []ast.Expr{&ast.CallExpr{
				Fun: ast.NewIdent("s1NoopProbe"),
				Args: []ast.Expr{&ast.BasicLit{
					Kind:  token.INT,
					Value: strconv.Itoa(step),
				}},
			}},
		}
		targetFn.Body.List = append([]ast.Stmt{callStmt}, targetFn.Body.List...)
	}

	var buf bytes.Buffer
	if err := format.Node(&buf, fset, file); err != nil {
		return fmt.Errorf("format %s: %w", path, err)
	}
	// Verify formatted output parses cleanly before writing to disk.
	if _, err := parser.ParseFile(token.NewFileSet(), path, buf.Bytes(), parser.ParseComments); err != nil {
		return fmt.Errorf("re-parse formatted %s: %w", path, err)
	}
	return os.WriteFile(path, buf.Bytes(), 0o644)
}
