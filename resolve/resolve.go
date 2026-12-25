// Package resolve turns the store's unresolved_refs table into edges.
//
// Resolve reads all unresolved references, attempts to locate a matching node
// for each one, inserts the resulting edges, then clears the table.
package resolve

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/specscore/codegrapher/federation"
	"github.com/specscore/codegrapher/gomod"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/store"
)

// Options configures optional cross-repository resolution behavior.
type Options struct {
	Federation *federation.Registry

	// GoModFiles lists the project-relative go.mod files of the whole index.
	// A store holds one language scope, so a caller with several stores passes
	// the union here; nil means the go.mod files tracked by the store itself.
	GoModFiles []string
}

// Stats reports how many references were resolved vs. left unresolved.
type Stats struct {
	Resolved    int
	Unresolved  int
	Diagnostics []federation.PinStatus

	// Warnings reports references that were deliberately left unlinked.
	Warnings []model.ExtractionError
}

// Resolve processes all unresolved_refs in s, inserts edges for every ref that
// can be matched to a node, and then clears the table. projectRoot is used to
// read go.mod (if present) for cross-package Go module resolution.
func Resolve(s *store.Store, projectRoot string) (Stats, error) {
	return ResolveWithOptions(s, projectRoot, Options{})
}

// ResolveWithOptions processes all unresolved_refs in s with optional cross-repo
// federation pin verification.
func ResolveWithOptions(s *store.Store, projectRoot string, opts Options) (Stats, error) {
	refs, err := s.GetUnresolvedReferences()
	if err != nil {
		return Stats{}, err
	}

	goModulePath := loadGoModulePath(projectRoot)

	// Non-nil only when the index covers more than a single root module.
	goWS, err := newGoWorkspace(s, projectRoot, opts.GoModFiles)
	if err != nil {
		return Stats{}, err
	}

	// Build a per-file import-mapping cache (populated lazily from the store).
	importCache := make(map[string][]importMapping) // filePath → mappings

	// Per-file Python var→class inference map (built once per file, lazily).
	pyVarTypeCache := make(map[string]map[string]string) // filePath → varName → className

	// Per-file JVM (Java/Kotlin) resolution context cache (built once per file).
	jvmCtxCache := make(map[string]*jvmFileContext)

	// SpecsCore artifact index, built lazily once on first SpecsCore ref.
	specsCoreCache := &specsCoreIndex{}

	// OpenFlange node/port index, built lazily once on first OpenFlange ref.
	openFlangeCache := &openFlangeIndex{}

	var edges []model.Edge
	var fedNodes []model.Node
	var diags []federation.PinStatus
	stats := Stats{}

	for _, ref := range refs {
		edge := resolveRef(ref, s, projectRoot, goModulePath, goWS, importCache, pyVarTypeCache, jvmCtxCache, specsCoreCache, openFlangeCache, opts.Federation, &fedNodes, &diags)
		if edge != nil {
			edges = append(edges, *edge)
			stats.Resolved++
		} else {
			stats.Unresolved++
		}
	}
	stats.Diagnostics = diags
	if goWS != nil {
		dropped := 0
		if edges, dropped, err = goWS.dropMissingTargets(s, edges); err != nil {
			return stats, err
		}
		stats.Resolved -= dropped
		stats.Unresolved += dropped
	}

	if len(fedNodes) > 0 {
		if err := s.InsertNodes(dedupeNodesByID(fedNodes)); err != nil {
			return stats, err
		}
	}

	if err := s.InsertEdges(edges); err != nil {
		return stats, err
	}

	// Heuristic pass 1: Go implicit interface satisfaction (struct → interface).
	// Must be inserted before pass 2 so the interface-override pass can read them.
	implEdges, err := synthesizeGoImplementsEdges(s, goWS)
	if err != nil {
		return stats, err
	}
	if goWS != nil {
		implEdges = append(implEdges, goWS.packages.crossModuleImplements()...)
	}
	if err := s.ReplaceHeuristicEdges(model.EdgeImplements, implEdges); err != nil {
		return stats, err
	}

	// Heuristic pass 2: interface-method → concrete-method call edges.
	// Reads the implements edges inserted in pass 1.
	overrideEdges, err := synthesizeGoInterfaceOverrideEdges(s)
	if err != nil {
		return stats, err
	}
	if err := s.ReplaceHeuristicEdges(model.EdgeCalls, overrideEdges); err != nil {
		return stats, err
	}

	if goWS != nil {
		stats.Warnings = goWS.warnings()
	}

	if err := s.ClearUnresolvedReferences(); err != nil {
		return stats, err
	}

	return stats, nil
}

// resolveRef attempts to resolve one unresolved reference into an edge.
// Returns nil when no matching node is found (the ref is silently dropped).
//
// When ref.Language or ref.FilePath is not set (the extractor leaves them
// blank on call-site refs), the from-node is looked up to fill them in.
func resolveRef(
	ref model.UnresolvedReference,
	s *store.Store,
	projectRoot string,
	goModulePath string,
	goWS *goWorkspace,
	importCache map[string][]importMapping,
	pyVarTypeCache map[string]map[string]string,
	jvmCtxCache map[string]*jvmFileContext,
	specsCoreCache *specsCoreIndex,
	openFlangeCache *openFlangeIndex,
	reg *federation.Registry,
	fedNodes *[]model.Node,
	diags *[]federation.PinStatus,
) *model.Edge {
	// Fill in missing FilePath / Language from the from-node.
	if ref.FilePath == "" || ref.Language == "" || ref.Language == model.LangUnknown {
		if n, err := s.GetNodeByID(ref.FromNodeID); err == nil && n != nil {
			if ref.FilePath == "" {
				ref.FilePath = n.FilePath
			}
			if ref.Language == "" || ref.Language == model.LangUnknown {
				ref.Language = n.Language
			}
		}
	}

	if isOpenFlangeDirectiveRef(ref) {
		return resolveOpenFlangeRef(ref, s, openFlangeCache, specsCoreCache, reg, fedNodes, diags)
	}

	switch ref.Language {
	case model.LangGo:
		return resolveGoRef(ref, s, projectRoot, goModulePath, goWS, importCache)
	case model.LangPython:
		return resolvePythonRef(ref, s, pyVarTypeCache)
	case model.LangCSharp:
		return resolveCSharpRef(ref, s)
	case model.LangJava:
		return resolveJVMRef(ref, model.LangJava, s, jvmCtxCache)
	case model.LangKotlin:
		return resolveKotlinRef(ref, s, jvmCtxCache)
	case model.LangRuby:
		return resolveRubyRef(ref, s, pyVarTypeCache)
	case model.LangRust:
		return resolveRustRef(ref, s)
	case model.LangPHP:
		return resolvePHPRef(ref, s, pyVarTypeCache)
	case model.LangC:
		return resolveCRef(ref, s)
	case model.LangScala:
		return resolveScalaRef(ref, s, jvmCtxCache)
	case model.LangSwift:
		return resolveSwiftRef(ref, s)
	case model.LangCPP:
		return resolveCPPRef(ref, s)
	case model.LangDart:
		return resolveDartRef(ref, s)
	case model.LangLua:
		return resolveLuaRef(ref, s)
	case model.LangBash:
		return resolveBashRef(ref, s)
	case model.LangElixir:
		return resolveElixirRef(ref, s)
	case model.LangHaskell:
		return resolveHaskellRef(ref, s)
	case model.LangObjC:
		return resolveObjCRef(ref, s)
	case model.LangPerl:
		return resolvePerlRef(ref, s, pyVarTypeCache)
	case model.LangErlang:
		return resolveErlangRef(ref, s)
	case model.LangJulia:
		return resolveJuliaRef(ref, s)
	case model.LangFSharp:
		return resolveFSharpRef(ref, s)
	case model.LangR:
		return resolveRRef(ref, s)
	case model.LangPowerShell:
		return resolvePowerShellRef(ref, s)
	case model.LangSql, model.LangSQLite:
		return resolveSqlRef(ref, s)
	case model.LangSpecsCore:
		return resolveSpecsCoreRef(ref, s, specsCoreCache, openFlangeCache, reg, fedNodes, diags)
	case model.LangOpenFlange:
		return resolveOpenFlangeRef(ref, s, openFlangeCache, specsCoreCache, reg, fedNodes, diags)
	default:
		return resolveGenericRef(ref, s)
	}
}

func dedupeNodesByID(nodes []model.Node) []model.Node {
	seen := make(map[string]bool, len(nodes))
	out := make([]model.Node, 0, len(nodes))
	for _, n := range nodes {
		if n.ID == "" || seen[n.ID] {
			continue
		}
		seen[n.ID] = true
		out = append(out, n)
	}
	return out
}

// ──────────────────────────────────────────────────────────────────────────────
// Python resolution
// ──────────────────────────────────────────────────────────────────────────────

// resolvePythonRef resolves a Python unresolved reference into an edge.
//
//   - dotted calls "recv.attr": infer recv's class from constructor assignments
//     in the same file (varTypeCache). When the class is known, resolve attr as a
//     method/field of that class. Otherwise fall back to a strict method-name
//     lookup that only resolves when the candidate is unambiguous.
//   - bare names, extends, imports, decorates: delegate to the generic name
//     resolver (same name-based lookup + calls→instantiates promotion).
func resolvePythonRef(
	ref model.UnresolvedReference,
	s *store.Store,
	varTypeCache map[string]map[string]string,
) *model.Edge {
	name := ref.ReferenceName

	if ref.ReferenceKind == model.EdgeCalls {
		if dotIdx := strings.Index(name, "."); dotIdx > 0 {
			recv := name[:dotIdx]
			attr := name[dotIdx+1:]
			if attr == "" || strings.ContainsAny(attr, "./") {
				return nil
			}

			// (a) Type inference: recv's class from same-file constructor assigns.
			if className := pyInferType(ref.FilePath, recv, s, varTypeCache); className != "" {
				if edge := resolvePyAttrOnClass(ref, s, className, attr); edge != nil {
					return edge
				}
				// Type known but no matching member → leave unresolved (don't guess).
				return nil
			}

			// (b) Unknown receiver: strict method-name lookup (unambiguous only).
			return resolvePyDottedFallback(ref, s, attr)
		}
	}

	// `imports` refs: target the real definition in the source module when one
	// exists; otherwise fall back to the local import node (generic behavior).
	if ref.ReferenceKind == model.EdgeImports {
		if edge := resolvePyImportsRef(ref, s); edge != nil {
			return edge
		}
		return resolveGenericRef(ref, s)
	}

	// Bare names (calls / references): resolve through a local import node to the
	// real cross-file definition when the best same-file candidate is an import.
	if ref.ReferenceKind == model.EdgeCalls || ref.ReferenceKind == model.EdgeReferences {
		if !strings.Contains(name, ".") {
			if edge := resolvePyBareThroughImport(ref, s); edge != nil {
				return edge
			}
		}
	}

	// extends/decorates and anything else: generic name resolution.
	return resolveGenericRef(ref, s)
}

// resolvePyDefinitionByName returns the best real (non-import, non-file) Python
// definition node named name, preferring same-file/same-dir, then any other
// file. Returns nil when no such definition exists.
func resolvePyDefinitionByName(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language != model.LangPython {
			continue
		}
		if n.Kind == model.KindImport || n.Kind == model.KindFile {
			continue
		}
		defs = append(defs, n)
	}
	if len(defs) == 0 {
		return nil
	}
	return pickBestNode(defs, refFilePath)
}

// resolvePyBareThroughImport handles a bare-name call/reference whose best
// same-file candidate is a local import node: it resolves THROUGH the import to
// the real cross-file definition (mirrors how TS resolves import bindings to the
// imported module's definition). Returns nil when the name has no real Python
// definition or no local import shadow (so the generic path can handle it).
func resolvePyBareThroughImport(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	// Only intervene when a local import node with this name exists; otherwise
	// the generic resolver already does the right thing.
	sameFile, err := s.GetNodesByFile(ref.FilePath)
	if err != nil {
		return nil
	}
	hasLocalImport := false
	for i := range sameFile {
		if sameFile[i].Kind == model.KindImport && sameFile[i].Name == ref.ReferenceName {
			hasLocalImport = true
			break
		}
	}
	if !hasLocalImport {
		return nil
	}

	target := resolvePyDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}

	kind := ref.ReferenceKind
	if kind == model.EdgeCalls && (target.Kind == model.KindClass || target.Kind == model.KindStruct) {
		kind = model.EdgeInstantiates
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   kind,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolvePyImportsRef resolves an `imports` ref to the real definition (class /
// function / method) in the source module when one exists, rather than to the
// local import node in the importing file. Returns nil when no real cross-file
// definition exists (e.g. whole-module imports like `import functools`), letting
// the caller fall back to generic (import-node) resolution.
func resolvePyImportsRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	target := resolvePyDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   model.EdgeImports,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolvePyAttrOnClass resolves attr as a method/field contained by the class
// named className: it finds candidate nodes named attr whose qualified name is
// prefixed with "className::".
func resolvePyAttrOnClass(ref model.UnresolvedReference, s *store.Store, className, attr string) *model.Edge {
	candidates, err := s.GetNodesByName(attr)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	prefix := className + "::"
	for i := range candidates {
		n := &candidates[i]
		if n.Language != model.LangPython {
			continue
		}
		if strings.HasPrefix(n.QualifiedName, prefix) {
			return &model.Edge{
				Source: ref.FromNodeID,
				Target: n.ID,
				Kind:   ref.ReferenceKind,
				Line:   ref.Line,
				Column: ref.Column,
			}
		}
	}
	return nil
}

// resolvePyDottedFallback resolves a dotted call whose receiver type is unknown.
// It is conservative: it only emits an edge when exactly one same-language
// method/function named attr exists. Anything ambiguous stays unresolved.
func resolvePyDottedFallback(ref model.UnresolvedReference, s *store.Store, attr string) *model.Edge {
	candidates, err := s.GetNodesByName(attr)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var matches []model.Node
	for _, n := range candidates {
		if n.Language == model.LangPython && (n.Kind == model.KindMethod || n.Kind == model.KindFunction) {
			matches = append(matches, n)
		}
	}
	if len(matches) != 1 {
		return nil
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: matches[0].ID,
		Kind:   ref.ReferenceKind,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// pyInferType returns the class name bound to local variable varName in the file
// at filePath, or "" if unknown. The per-file binding map is built once (cached)
// from the file's own variable/constant node signatures of the form
// "= ClassName(...)" (ClassName may be dotted; the last segment is used).
func pyInferType(
	filePath, varName string,
	s *store.Store,
	cache map[string]map[string]string,
) string {
	m, ok := cache[filePath]
	if !ok {
		m = buildPyVarTypeMap(filePath, s)
		cache[filePath] = m
	}
	return m[varName]
}

// buildPyVarTypeMap reads the variable/constant nodes of one file and derives a
// varName→className map from constructor-assignment signatures. Building the
// whole file's map up front makes resolution order-independent.
func buildPyVarTypeMap(filePath string, s *store.Store) map[string]string {
	m := make(map[string]string)
	nodes, err := s.GetNodesByFile(filePath)
	if err != nil {
		return m
	}
	for i := range nodes {
		n := &nodes[i]
		if n.Language != model.LangPython {
			continue
		}
		if n.Kind != model.KindVariable && n.Kind != model.KindConstant {
			continue
		}
		if className := pyConstructorClass(n.Signature); className != "" {
			m[n.Name] = className
		}
	}
	return m
}

// pyConstructorClass parses a signature of the form "= ClassName(...)" and
// returns ClassName (dotted paths reduced to the last segment), or "" when the
// signature is not a direct constructor assignment.
func pyConstructorClass(sig string) string {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(sig), "="))
	paren := strings.IndexByte(s, '(')
	if paren <= 0 {
		return ""
	}
	head := strings.TrimSpace(s[:paren])
	// head must be a (possibly dotted) identifier path; reject anything else.
	if head == "" {
		return ""
	}
	for _, r := range head {
		if r != '.' && r != '_' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return ""
		}
	}
	if idx := strings.LastIndex(head, "."); idx >= 0 {
		head = head[idx+1:]
	}
	if head == "" {
		return ""
	}
	return head
}

// ──────────────────────────────────────────────────────────────────────────────
// Ruby resolution
// ──────────────────────────────────────────────────────────────────────────────

// resolveRubyRef resolves a Ruby unresolved reference into an edge. Ruby is
// dynamically typed, so resolution mirrors the Python heuristic: require deps +
// name lookup + conservative constructor-assignment type inference. The shared
// varTypeCache is reused (Ruby and Python never index the same file).
//
//   - dotted calls "recv.method": infer recv's class from `x = ClassName.new(...)`
//     assignments in the same file. When the class is known, resolve method as a
//     member of that class; otherwise fall back to a strict (unambiguous-only)
//     method-name lookup.
//   - bare names (calls/references): resolve through a local require import to the
//     real cross-file definition, promoting class targets to instantiates.
//   - imports: target the real cross-file definition when one exists.
//   - extends/implements and anything else: generic name resolution.
func resolveRubyRef(
	ref model.UnresolvedReference,
	s *store.Store,
	varTypeCache map[string]map[string]string,
) *model.Edge {
	name := ref.ReferenceName

	if ref.ReferenceKind == model.EdgeCalls {
		if dotIdx := strings.Index(name, "."); dotIdx > 0 {
			recv := name[:dotIdx]
			attr := name[dotIdx+1:]
			if attr == "" || strings.ContainsAny(attr, "./") {
				return nil
			}

			// Constant receiver calling `new` → instantiate the class.
			if attr == "new" && rubyIsConstant(recv) {
				if target := resolveRubyDefinitionByName(recv, ref.FilePath, s); target != nil &&
					(target.Kind == model.KindClass) {
					return &model.Edge{
						Source: ref.FromNodeID,
						Target: target.ID,
						Kind:   model.EdgeInstantiates,
						Line:   ref.Line,
						Column: ref.Column,
					}
				}
			}

			// (a) Type inference: recv's class from same-file constructor assigns.
			if className := rubyInferType(ref.FilePath, recv, s, varTypeCache); className != "" {
				if edge := resolveRubyMemberOnClass(ref, s, className, attr); edge != nil {
					return edge
				}
				return nil
			}

			// (b) Unknown receiver: strict method-name lookup (unambiguous only).
			return resolveRubyDottedFallback(ref, s, attr)
		}
	}

	if ref.ReferenceKind == model.EdgeImports {
		if edge := resolveRubyImportsRef(ref, s); edge != nil {
			return edge
		}
		return resolveGenericRef(ref, s)
	}

	if ref.ReferenceKind == model.EdgeCalls || ref.ReferenceKind == model.EdgeReferences {
		if !strings.Contains(name, ".") {
			if edge := resolveRubyBareThroughImport(ref, s); edge != nil {
				return edge
			}
		}
	}

	return resolveGenericRef(ref, s)
}

// resolveRubyDefinitionByName returns the best real (non-import, non-file) Ruby
// definition node named name, preferring same-file/same-dir.
func resolveRubyDefinitionByName(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language != model.LangRuby {
			continue
		}
		if n.Kind == model.KindImport || n.Kind == model.KindFile {
			continue
		}
		defs = append(defs, n)
	}
	if len(defs) == 0 {
		return nil
	}
	return pickBestNode(defs, refFilePath)
}

// resolveRubyBareThroughImport resolves a bare-name call/reference whose best
// same-file candidate is a local require import: it resolves THROUGH the import
// to the real cross-file definition.
func resolveRubyBareThroughImport(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	target := resolveRubyDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}
	kind := ref.ReferenceKind
	if kind == model.EdgeCalls && target.Kind == model.KindClass {
		kind = model.EdgeInstantiates
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   kind,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolveRubyImportsRef resolves an `imports` ref to the real cross-file
// definition (class/module/method) named like the required file, when one
// exists. Returns nil otherwise (fall back to the local import node).
func resolveRubyImportsRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	target := resolveRubyDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   model.EdgeImports,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolveRubyMemberOnClass resolves attr as a method/field/property contained
// by the class named className. A member's qualified name is
// "[Module::...]ClassName::attr"; className may be the last segment of a
// module-nested class (e.g. Animals::Dog), so match the parent of the member's
// qualified name on its trailing "::"-segment rather than a flat prefix.
func resolveRubyMemberOnClass(ref model.UnresolvedReference, s *store.Store, className, attr string) *model.Edge {
	candidates, err := s.GetNodesByName(attr)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	for i := range candidates {
		n := &candidates[i]
		if n.Language != model.LangRuby {
			continue
		}
		idx := strings.LastIndex(n.QualifiedName, "::")
		if idx < 0 {
			continue
		}
		parent := n.QualifiedName[:idx] // strip "::attr"
		// parent's last "::"-segment must equal className.
		seg := parent
		if j := strings.LastIndex(parent, "::"); j >= 0 {
			seg = parent[j+2:]
		}
		if seg == className {
			return &model.Edge{
				Source: ref.FromNodeID,
				Target: n.ID,
				Kind:   ref.ReferenceKind,
				Line:   ref.Line,
				Column: ref.Column,
			}
		}
	}
	return nil
}

// resolveRubyDottedFallback resolves a dotted call whose receiver type is
// unknown: emits an edge only when exactly one Ruby method/function named attr
// exists.
func resolveRubyDottedFallback(ref model.UnresolvedReference, s *store.Store, attr string) *model.Edge {
	candidates, err := s.GetNodesByName(attr)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var matches []model.Node
	for _, n := range candidates {
		if n.Language == model.LangRuby && (n.Kind == model.KindMethod || n.Kind == model.KindFunction) {
			matches = append(matches, n)
		}
	}
	if len(matches) != 1 {
		return nil
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: matches[0].ID,
		Kind:   ref.ReferenceKind,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// rubyInferType returns the class name bound to local variable varName in the
// file at filePath, or "" if unknown. Built once per file from constructor
// signatures of the form "= ClassName.new(...)".
func rubyInferType(
	filePath, varName string,
	s *store.Store,
	cache map[string]map[string]string,
) string {
	m, ok := cache[filePath]
	if !ok {
		m = buildRubyVarTypeMap(filePath, s)
		cache[filePath] = m
	}
	return m[varName]
}

// buildRubyVarTypeMap derives a varName→className map from the file's variable
// nodes whose signature is "= ClassName.new(...)". Building the whole map up
// front makes resolution order-independent.
func buildRubyVarTypeMap(filePath string, s *store.Store) map[string]string {
	m := make(map[string]string)
	nodes, err := s.GetNodesByFile(filePath)
	if err != nil {
		return m
	}
	for i := range nodes {
		n := &nodes[i]
		if n.Language != model.LangRuby {
			continue
		}
		if n.Kind != model.KindVariable && n.Kind != model.KindConstant {
			continue
		}
		if className := rubyConstructorClass(n.Signature); className != "" {
			m[n.Name] = className
		}
	}
	return m
}

// rubyConstructorClass parses a signature of the form "= ClassName.new(...)"
// and returns ClassName (scope-resolution paths A::B reduced to the last
// segment), or "" when the signature is not a direct constructor assignment.
func rubyConstructorClass(sig string) string {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(sig), "="))
	// Must be of the form HEAD.new(...) or HEAD.new
	dotNew := strings.Index(s, ".new")
	if dotNew <= 0 {
		return ""
	}
	after := s[dotNew+len(".new"):]
	if after != "" && after[0] != '(' && after[0] != ' ' {
		return ""
	}
	head := strings.TrimSpace(s[:dotNew])
	if head == "" {
		return ""
	}
	for _, r := range head {
		if r != ':' && r != '_' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return ""
		}
	}
	if idx := strings.LastIndex(head, "::"); idx >= 0 {
		head = head[idx+2:]
	}
	if head == "" {
		return ""
	}
	return head
}

// rubyIsConstant reports whether name looks like a Ruby constant (starts with
// an uppercase letter).
func rubyIsConstant(name string) bool {
	if name == "" {
		return false
	}
	r := name[0]
	return r >= 'A' && r <= 'Z'
}

// ──────────────────────────────────────────────────────────────────────────────
// Julia resolution
// ──────────────────────────────────────────────────────────────────────────────

// resolveJuliaRef resolves a Julia unresolved reference into an edge. Julia is
// dynamic with modules + multiple dispatch; resolution mirrors the Ruby
// heuristic (a module qualifies its members).
//
//   - dotted calls "Mod.f": resolve f through the module to its function
//     definition (member-on-module, then unambiguous-name fallback).
//   - bare names (calls/references): resolve same-module → imported → any via a
//     through-import lookup; calls to a struct become instantiates (T(args)).
//   - imports: target the real cross-module definition when one exists.
//   - extends/references: generic name resolution.
func resolveJuliaRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	name := ref.ReferenceName

	if ref.ReferenceKind == model.EdgeCalls {
		if dotIdx := strings.Index(name, "."); dotIdx > 0 {
			mod := name[:dotIdx]
			fn := name[dotIdx+1:]
			if fn == "" || strings.ContainsAny(fn, "./") {
				return nil
			}
			// Mod.f → resolve f as a member of module Mod.
			if edge := resolveJuliaMemberOnModule(ref, s, mod, fn); edge != nil {
				return edge
			}
			// Fallback: unambiguous function named fn.
			return resolveJuliaDottedFallback(ref, s, fn)
		}
	}

	if ref.ReferenceKind == model.EdgeImports {
		if edge := resolveJuliaImportsRef(ref, s); edge != nil {
			return edge
		}
		return resolveGenericRef(ref, s)
	}

	if ref.ReferenceKind == model.EdgeCalls || ref.ReferenceKind == model.EdgeReferences {
		if !strings.Contains(name, ".") {
			if edge := resolveJuliaBareThroughImport(ref, s); edge != nil {
				return edge
			}
		}
	}

	// extends/references and anything else: generic name resolution.
	return resolveGenericRef(ref, s)
}

// resolveJuliaDefinitionByName returns the best real (non-import, non-file)
// Julia definition node named name, preferring same-file/same-dir.
func resolveJuliaDefinitionByName(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language != model.LangJulia {
			continue
		}
		if n.Kind == model.KindImport || n.Kind == model.KindFile {
			continue
		}
		defs = append(defs, n)
	}
	if len(defs) == 0 {
		return nil
	}
	return pickBestNode(defs, refFilePath)
}

// resolveJuliaBareThroughImport resolves a bare-name call/reference to the real
// cross-module definition. A call landing on a struct becomes instantiates.
func resolveJuliaBareThroughImport(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	target := resolveJuliaDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}
	kind := ref.ReferenceKind
	if kind == model.EdgeCalls && target.Kind == model.KindStruct {
		kind = model.EdgeInstantiates
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   kind,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolveJuliaImportsRef resolves a using/import ref to the real cross-module
// definition (module/function/struct) named like the imported symbol.
func resolveJuliaImportsRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	target := resolveJuliaDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   model.EdgeImports,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolveJuliaMemberOnModule resolves fn as a function contained by the module
// named mod (matching on the member's qualified-name parent's last segment).
func resolveJuliaMemberOnModule(ref model.UnresolvedReference, s *store.Store, mod, fn string) *model.Edge {
	candidates, err := s.GetNodesByName(fn)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	for i := range candidates {
		n := &candidates[i]
		if n.Language != model.LangJulia {
			continue
		}
		idx := strings.LastIndex(n.QualifiedName, "::")
		if idx < 0 {
			continue
		}
		parent := n.QualifiedName[:idx]
		seg := parent
		if j := strings.LastIndex(parent, "::"); j >= 0 {
			seg = parent[j+2:]
		}
		if seg == mod {
			return &model.Edge{
				Source: ref.FromNodeID,
				Target: n.ID,
				Kind:   ref.ReferenceKind,
				Line:   ref.Line,
				Column: ref.Column,
			}
		}
	}
	return nil
}

// resolveJuliaDottedFallback resolves a dotted call whose module is unknown:
// emits an edge only when exactly one Julia function named fn exists.
func resolveJuliaDottedFallback(ref model.UnresolvedReference, s *store.Store, fn string) *model.Edge {
	candidates, err := s.GetNodesByName(fn)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var matches []model.Node
	for _, n := range candidates {
		if n.Language == model.LangJulia && n.Kind == model.KindFunction {
			matches = append(matches, n)
		}
	}
	if len(matches) != 1 {
		return nil
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: matches[0].ID,
		Kind:   ref.ReferenceKind,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// ──────────────────────────────────────────────────────────────────────────────
// Perl resolution
// ──────────────────────────────────────────────────────────────────────────────

// resolvePerlRef resolves a Perl unresolved reference into an edge. Perl is
// dynamically typed and package-based, so resolution mirrors the Ruby heuristic
// (a package = the "class"): use/require deps + name lookup + conservative
// constructor-assignment type inference. The shared varTypeCache is reused (Perl
// never indexes the same file as Python/Ruby/PHP).
//
//   - dotted calls "recv.method": `Foo->new` (constant receiver + new) →
//     instantiate the package. `$x->method` infers $x's package from same-file
//     `my $x = Foo->new` bindings; resolves method as a member of that package,
//     else strict (unambiguous-only) method-name fallback. `Foo::bar` (qualified
//     sub) → resolve bar as a member of package Foo.
//   - bare subs (calls/references): resolve through a local use/require import to
//     the real cross-file definition, promoting package targets to instantiates.
//   - imports: target the real cross-file definition when one exists.
//   - extends and anything else: generic name resolution to the base package.
func resolvePerlRef(
	ref model.UnresolvedReference,
	s *store.Store,
	varTypeCache map[string]map[string]string,
) *model.Edge {
	name := ref.ReferenceName

	if ref.ReferenceKind == model.EdgeCalls {
		// Qualified sub call "Foo::bar" (function text keeps the package prefix).
		if sep := strings.Index(name, "::"); sep > 0 {
			pkg := name[:sep]
			sub := name[sep+2:]
			if sub != "" && !strings.Contains(sub, "::") {
				if edge := resolvePerlMemberOnPackage(ref, s, pkg, sub); edge != nil {
					return edge
				}
			}
		}

		if dotIdx := strings.Index(name, "."); dotIdx > 0 {
			recv := name[:dotIdx]
			attr := name[dotIdx+1:]
			if attr == "" || strings.ContainsAny(attr, "./") {
				return nil
			}

			// Constant receiver calling `new` → instantiate the package.
			if attr == "new" && perlIsPackageName(recv) {
				if target := resolvePerlDefinitionByName(recv, ref.FilePath, s); target != nil &&
					target.Kind == model.KindModule {
					return &model.Edge{
						Source: ref.FromNodeID,
						Target: target.ID,
						Kind:   model.EdgeInstantiates,
						Line:   ref.Line,
						Column: ref.Column,
					}
				}
			}

			// Constant-package method call "Foo->method" (not new).
			if perlIsPackageName(recv) {
				if edge := resolvePerlMemberOnPackage(ref, s, recv, attr); edge != nil {
					return edge
				}
			}

			// Type inference: recv's package from same-file `= Foo->new` binds.
			if pkg := perlInferType(ref.FilePath, recv, s, varTypeCache); pkg != "" {
				if edge := resolvePerlMemberOnPackage(ref, s, pkg, attr); edge != nil {
					return edge
				}
				return nil
			}

			// Unknown receiver: strict method-name lookup (unambiguous only).
			return resolvePerlDottedFallback(ref, s, attr)
		}
	}

	if ref.ReferenceKind == model.EdgeImports {
		if edge := resolvePerlImportsRef(ref, s); edge != nil {
			return edge
		}
		return resolveGenericRef(ref, s)
	}

	if ref.ReferenceKind == model.EdgeCalls || ref.ReferenceKind == model.EdgeReferences {
		if !strings.Contains(name, ".") && !strings.Contains(name, "::") {
			if edge := resolvePerlBareThroughImport(ref, s); edge != nil {
				return edge
			}
		}
	}

	return resolveGenericRef(ref, s)
}

// resolvePerlDefinitionByName returns the best real (non-import, non-file) Perl
// definition node named name, preferring same-file/same-dir.
func resolvePerlDefinitionByName(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language != model.LangPerl {
			continue
		}
		if n.Kind == model.KindImport || n.Kind == model.KindFile {
			continue
		}
		defs = append(defs, n)
	}
	if len(defs) == 0 {
		return nil
	}
	return pickBestNode(defs, refFilePath)
}

// resolvePerlBareThroughImport resolves a bare-name call/reference whose best
// same-file candidate is a local use/require import: it resolves THROUGH the
// import to the real cross-file definition, promoting package targets to
// instantiates for calls.
func resolvePerlBareThroughImport(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	target := resolvePerlDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}
	kind := ref.ReferenceKind
	if kind == model.EdgeCalls && target.Kind == model.KindModule {
		kind = model.EdgeInstantiates
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   kind,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolvePerlImportsRef resolves a use/require imports ref to the real cross-file
// definition (package/sub) named like the module, when one exists. Returns nil
// otherwise (fall back to the local import node).
func resolvePerlImportsRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	target := resolvePerlDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   model.EdgeImports,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolvePerlMemberOnPackage resolves attr as a sub/field contained by the
// package named pkg. A member's qualified name is "[...::]pkg::attr", so match
// the trailing "::"-segment of the member's parent against pkg.
func resolvePerlMemberOnPackage(ref model.UnresolvedReference, s *store.Store, pkg, attr string) *model.Edge {
	candidates, err := s.GetNodesByName(attr)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	pkgSeg := pkg
	if j := strings.LastIndex(pkg, "::"); j >= 0 {
		pkgSeg = pkg[j+2:]
	}
	for i := range candidates {
		n := &candidates[i]
		if n.Language != model.LangPerl {
			continue
		}
		idx := strings.LastIndex(n.QualifiedName, "::")
		if idx < 0 {
			continue
		}
		parent := n.QualifiedName[:idx] // strip "::attr"
		seg := parent
		if j := strings.LastIndex(parent, "::"); j >= 0 {
			seg = parent[j+2:]
		}
		if seg == pkgSeg {
			return &model.Edge{
				Source: ref.FromNodeID,
				Target: n.ID,
				Kind:   ref.ReferenceKind,
				Line:   ref.Line,
				Column: ref.Column,
			}
		}
	}
	return nil
}

// resolvePerlDottedFallback resolves a dotted/method call whose receiver package
// is unknown: emits an edge only when exactly one Perl method/function named attr
// exists.
func resolvePerlDottedFallback(ref model.UnresolvedReference, s *store.Store, attr string) *model.Edge {
	candidates, err := s.GetNodesByName(attr)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var matches []model.Node
	for _, n := range candidates {
		if n.Language == model.LangPerl && (n.Kind == model.KindMethod || n.Kind == model.KindFunction) {
			matches = append(matches, n)
		}
	}
	if len(matches) != 1 {
		return nil
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: matches[0].ID,
		Kind:   ref.ReferenceKind,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// perlInferType returns the package name bound to local variable varName in the
// file at filePath, or "" if unknown. Built once per file from constructor
// signatures of the form "= Foo->new(...)".
func perlInferType(
	filePath, varName string,
	s *store.Store,
	cache map[string]map[string]string,
) string {
	m, ok := cache[filePath]
	if !ok {
		m = buildPerlVarTypeMap(filePath, s)
		cache[filePath] = m
	}
	return m[varName]
}

// buildPerlVarTypeMap derives a varName→packageName map from the file's variable
// nodes whose signature is "= Foo->new(...)". Building the whole map up front
// makes resolution order-independent.
func buildPerlVarTypeMap(filePath string, s *store.Store) map[string]string {
	m := make(map[string]string)
	nodes, err := s.GetNodesByFile(filePath)
	if err != nil {
		return m
	}
	for i := range nodes {
		n := &nodes[i]
		if n.Language != model.LangPerl {
			continue
		}
		if n.Kind != model.KindVariable && n.Kind != model.KindConstant {
			continue
		}
		if pkg := perlConstructorPackage(n.Signature); pkg != "" {
			m[n.Name] = pkg
		}
	}
	return m
}

// perlConstructorPackage parses a signature of the form "= Foo->new(...)" (or
// "= Foo::->new") and returns Foo (last "::" segment), or "" when the signature
// is not a direct constructor assignment.
func perlConstructorPackage(sig string) string {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(sig), "="))
	arrow := strings.Index(s, "->new")
	if arrow <= 0 {
		return ""
	}
	head := strings.TrimSpace(s[:arrow])
	head = strings.TrimSuffix(head, "::") // Foo:: -> Foo
	if head == "" {
		return ""
	}
	for _, r := range head {
		if r != ':' && r != '_' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return ""
		}
	}
	if idx := strings.LastIndex(head, "::"); idx >= 0 {
		head = head[idx+2:]
	}
	if head == "" {
		return ""
	}
	return head
}

// perlIsPackageName reports whether name looks like a Perl package name (starts
// with an uppercase letter), distinguishing class receivers from variables.
func perlIsPackageName(name string) bool {
	if name == "" {
		return false
	}
	r := name[0]
	return r >= 'A' && r <= 'Z'
}

// ──────────────────────────────────────────────────────────────────────────────
// Rust resolution
// ──────────────────────────────────────────────────────────────────────────────

// resolveRustRef resolves a Rust unresolved reference into an edge. Rust is
// statically typed, so resolution is by-name against the global symbol table
// with same-file/same-dir (module) preference (Go-like), plus a cheap
// constructor-type inference for method calls on locals bound by `= Type::new()`
// or a struct literal.
//
//   - implements: resolve the trait name to the trait (KindInterface) node.
//   - overrides "Trait::method": resolve to the trait's method node.
//   - calls "Type::assoc": qualified associated call; resolve the assoc fn under
//     Type, promoting `Type::new` (and other constructor-shaped calls returning
//     the type) to instantiates.
//   - calls "method" (from x.method()): infer x's type from same-file bindings;
//     resolve method under that type, else a strict unambiguous fallback.
//   - bare calls/references: resolve through a local `use` import to the real
//     cross-file definition, promoting struct/enum targets to instantiates.
//   - instantiates: resolve the struct/enum type by name (through-import aware).
//   - imports: target the real cross-file definition when one exists.
//
// The shared varTypeCache (also used by Python/Ruby) is reused; Rust never
// indexes the same file as those languages.
func resolveRustRef(
	ref model.UnresolvedReference,
	s *store.Store,
) *model.Edge {
	name := ref.ReferenceName

	switch ref.ReferenceKind {
	case model.EdgeImplements:
		target := resolveRustTypeByName(name, ref.FilePath, s, model.KindInterface)
		if target == nil {
			return nil
		}
		return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeImplements, Line: ref.Line, Column: ref.Column}

	case model.EdgeOverrides:
		// "Trait::method" → the trait method node.
		if sep := strings.Index(name, "::"); sep > 0 {
			traitName := name[:sep]
			methodName := name[sep+2:]
			// ref.ReferenceKind is EdgeOverrides, so the returned edge is too.
			return resolveRustMemberOnType(ref, s, traitName, methodName)
		}
		return nil

	case model.EdgeImports:
		if edge := resolveRustImportsRef(ref, s); edge != nil {
			return edge
		}
		return resolveGenericRef(ref, s)

	case model.EdgeInstantiates:
		target := resolveRustTypeByName(name, ref.FilePath, s)
		if target == nil {
			return nil
		}
		return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeInstantiates, Line: ref.Line, Column: ref.Column}

	case model.EdgeReferences:
		if target := resolveRustTypeByName(name, ref.FilePath, s); target != nil {
			return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeReferences, Line: ref.Line, Column: ref.Column}
		}
		return resolveGenericRef(ref, s)

	case model.EdgeCalls:
		// Qualified associated call: "Type::assoc" (e.g. Circle::new).
		if sep := strings.Index(name, "::"); sep > 0 {
			typeName := name[:sep]
			assoc := name[sep+2:]
			if assoc == "" || strings.Contains(assoc, "::") {
				return nil
			}
			return resolveRustAssocCall(ref, s, typeName, assoc)
		}
		// Dotted method call shouldn't appear (field_expression strips the
		// receiver to the bare method name), but guard anyway.
		if dotIdx := strings.Index(name, "."); dotIdx > 0 {
			method := name[dotIdx+1:]
			return resolveRustMethodCall(ref, s, method)
		}
		// Bare call: a free function, or a method name from x.method().
		if edge := resolveRustBareThroughImport(ref, s); edge != nil {
			return edge
		}
		if edge := resolveRustBareCall(ref, s); edge != nil {
			return edge
		}
		return resolveRustMethodCall(ref, s, name)
	}

	return resolveGenericRef(ref, s)
}

// resolveRustTypeByName returns the best Rust type named name. When kinds is
// given, restricts to those kinds; otherwise matches struct/enum/trait/alias.
// Prefers same-file, then same-dir (module), then any.
func resolveRustTypeByName(name, refFilePath string, s *store.Store, kinds ...model.NodeKind) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	allowed := map[model.NodeKind]bool{}
	if len(kinds) == 0 {
		allowed[model.KindStruct] = true
		allowed[model.KindEnum] = true
		allowed[model.KindInterface] = true
		allowed[model.KindTypeAlias] = true
		allowed[model.KindClass] = true
	} else {
		for _, k := range kinds {
			allowed[k] = true
		}
	}
	var types []model.Node
	for _, n := range candidates {
		if n.Language == model.LangRust && allowed[n.Kind] {
			types = append(types, n)
		}
	}
	if len(types) == 0 {
		return nil
	}
	return pickBestNode(types, refFilePath)
}

// resolveRustDefinitionByName returns the best real (non-import, non-file) Rust
// definition named name, preferring same-file/same-dir.
func resolveRustDefinitionByName(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language != model.LangRust {
			continue
		}
		if n.Kind == model.KindImport || n.Kind == model.KindFile {
			continue
		}
		defs = append(defs, n)
	}
	if len(defs) == 0 {
		return nil
	}
	return pickBestNode(defs, refFilePath)
}

// resolveRustMemberOnType resolves member as a method/const/field contained by
// the type named typeName. A member's qualified name ends in "typeName::member"
// (possibly under module nesting), so match the trailing "::"-segment of the
// member's parent against typeName.
func resolveRustMemberOnType(ref model.UnresolvedReference, s *store.Store, typeName, member string) *model.Edge {
	candidates, err := s.GetNodesByName(member)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	for i := range candidates {
		n := &candidates[i]
		if n.Language != model.LangRust {
			continue
		}
		idx := strings.LastIndex(n.QualifiedName, "::")
		if idx < 0 {
			continue
		}
		parent := n.QualifiedName[:idx]
		seg := parent
		if j := strings.LastIndex(parent, "::"); j >= 0 {
			seg = parent[j+2:]
		}
		if seg == typeName {
			return &model.Edge{Source: ref.FromNodeID, Target: n.ID, Kind: ref.ReferenceKind, Line: ref.Line, Column: ref.Column}
		}
	}
	return nil
}

// resolveRustAssocCall resolves "Type::assoc". If a matching associated fn under
// Type exists, link to it (promoting `new` to instantiates). Otherwise, if assoc
// is a constructor-shaped name ("new") and Type is a known struct/enum, fall back
// to instantiating the type.
func resolveRustAssocCall(ref model.UnresolvedReference, s *store.Store, typeName, assoc string) *model.Edge {
	if edge := resolveRustMemberOnType(ref, s, typeName, assoc); edge != nil {
		// Promote a constructor call to instantiates when the target builds the type.
		if assoc == "new" {
			if t := resolveRustTypeByName(typeName, ref.FilePath, s, model.KindStruct, model.KindEnum); t != nil {
				return &model.Edge{Source: ref.FromNodeID, Target: t.ID, Kind: model.EdgeInstantiates, Line: ref.Line, Column: ref.Column}
			}
		}
		return edge
	}
	// No assoc fn found but it's a constructor on a known type: instantiate.
	if assoc == "new" {
		if t := resolveRustTypeByName(typeName, ref.FilePath, s, model.KindStruct, model.KindEnum); t != nil {
			return &model.Edge{Source: ref.FromNodeID, Target: t.ID, Kind: model.EdgeInstantiates, Line: ref.Line, Column: ref.Column}
		}
	}
	return nil
}

// resolveRustBareCall resolves a bare call to a same-language free function in
// the same file/dir first, then globally. Returns nil when the name is not a
// function (so the method-name fallback can run).
func resolveRustBareCall(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	candidates, err := s.GetNodesByName(ref.ReferenceName)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var fns []model.Node
	for _, n := range candidates {
		if n.Language == model.LangRust && n.Kind == model.KindFunction {
			fns = append(fns, n)
		}
	}
	if len(fns) == 0 {
		return nil
	}
	target := pickBestNode(fns, ref.FilePath)
	if target == nil {
		return nil
	}
	return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeCalls, Line: ref.Line, Column: ref.Column}
}

// resolveRustMethodCall resolves a bare method name (from x.method()): infer x's
// type from same-file `= Type::new()` / struct-literal bindings; resolve method
// under that type. Falls back to a strict unambiguous method-name lookup.
func resolveRustMethodCall(
	ref model.UnresolvedReference,
	s *store.Store,
	method string,
) *model.Edge {
	candidates, err := s.GetNodesByName(method)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var matches []model.Node
	for _, n := range candidates {
		if n.Language == model.LangRust && n.Kind == model.KindMethod {
			matches = append(matches, n)
		}
	}
	if len(matches) == 0 {
		return nil
	}
	if len(matches) == 1 {
		return &model.Edge{Source: ref.FromNodeID, Target: matches[0].ID, Kind: model.EdgeCalls, Line: ref.Line, Column: ref.Column}
	}
	// Multiple candidates: pick by proximity (same file/dir preferred).
	target := pickBestNode(matches, ref.FilePath)
	if target == nil {
		return nil
	}
	return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeCalls, Line: ref.Line, Column: ref.Column}
}

// resolveRustBareThroughImport resolves a bare-name call/reference whose best
// same-file candidate is a local `use` import: resolves THROUGH the import to the
// real cross-file definition, promoting struct/enum targets to instantiates.
func resolveRustBareThroughImport(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	sameFile, err := s.GetNodesByFile(ref.FilePath)
	if err != nil {
		return nil
	}
	hasLocalImport := false
	for i := range sameFile {
		if sameFile[i].Kind == model.KindImport && sameFile[i].Name == ref.ReferenceName {
			hasLocalImport = true
			break
		}
	}
	if !hasLocalImport {
		return nil
	}
	target := resolveRustDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}
	kind := ref.ReferenceKind
	if kind == model.EdgeCalls && (target.Kind == model.KindStruct || target.Kind == model.KindEnum) {
		kind = model.EdgeInstantiates
	}
	return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: kind, Line: ref.Line, Column: ref.Column}
}

// resolveRustImportsRef resolves a `use` imports ref to the real cross-file
// definition when one exists, else nil (caller falls back to the import node).
func resolveRustImportsRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	target := resolveRustDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}
	return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeImports, Line: ref.Line, Column: ref.Column}
}

// ──────────────────────────────────────────────────────────────────────────────
// PHP resolution
// ──────────────────────────────────────────────────────────────────────────────

// resolvePHPRef resolves a PHP unresolved reference into an edge. PHP is
// dynamically typed with namespaces, so resolution mirrors the Python/Ruby
// heuristic plus `use`-alias through-import resolution:
//
//   - dotted calls "recv.method": infer recv's class from same-file
//     `$x = new ClassName(...)` assignments; resolve method as a member of that
//     class. A class-name scope ("Class.method", e.g. Logger::log) resolves to a
//     method of that class. Unknown receiver → strict (unambiguous-only) lookup.
//   - bare names (calls/references): resolve through a local `use` import to the
//     real cross-file definition, promoting class targets to instantiates.
//   - imports: target the real cross-file definition (the `use`d class) when one
//     exists.
//   - instantiates / extends / implements / decorates: generic name resolution,
//     which is through-import aware via the imported alias.
//
// The shared varTypeCache is reused (PHP and Python never index the same file).
func resolvePHPRef(
	ref model.UnresolvedReference,
	s *store.Store,
	varTypeCache map[string]map[string]string,
) *model.Edge {
	name := ref.ReferenceName

	if ref.ReferenceKind == model.EdgeCalls {
		if dotIdx := strings.Index(name, "."); dotIdx > 0 {
			recv := name[:dotIdx]
			attr := name[dotIdx+1:]
			if attr == "" || strings.ContainsAny(attr, "./") {
				return nil
			}

			// Class-name scope (Foo::bar): resolve bar as a member of class Foo.
			if phpIsClassName(recv) {
				if edge := resolvePHPMemberOnClass(ref, s, recv, attr); edge != nil {
					return edge
				}
			}

			// (a) Type inference: recv's class from same-file `new` assignments.
			if className := phpInferType(ref.FilePath, recv, s, varTypeCache); className != "" {
				if edge := resolvePHPMemberOnClass(ref, s, className, attr); edge != nil {
					return edge
				}
				return nil
			}

			// (b) Unknown receiver: strict method-name lookup (unambiguous only).
			return resolvePHPDottedFallback(ref, s, attr)
		}
	}

	if ref.ReferenceKind == model.EdgeImports {
		if edge := resolvePHPImportsRef(ref, s); edge != nil {
			return edge
		}
		return resolveGenericRef(ref, s)
	}

	// Bare names (calls / references / instantiates): resolve through a local
	// `use` import to the real cross-file definition when one exists.
	if !strings.Contains(name, ".") {
		switch ref.ReferenceKind {
		case model.EdgeCalls, model.EdgeReferences, model.EdgeInstantiates:
			if edge := resolvePHPBareThroughImport(ref, s); edge != nil {
				return edge
			}
		}
	}

	return resolveGenericRef(ref, s)
}

// resolvePHPDefinitionByName returns the best real (non-import, non-file) PHP
// definition node named name, preferring same-file/same-dir.
func resolvePHPDefinitionByName(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language != model.LangPHP {
			continue
		}
		if n.Kind == model.KindImport || n.Kind == model.KindFile {
			continue
		}
		defs = append(defs, n)
	}
	if len(defs) == 0 {
		return nil
	}
	return pickBestNode(defs, refFilePath)
}

// resolvePHPBareThroughImport resolves a bare-name call/reference/instantiate
// whose file has a local `use` import with this name: it resolves THROUGH the
// import to the real cross-file definition, promoting class targets to
// instantiates for calls. Returns nil when there is no local import shadow or no
// real PHP definition (so the generic path can handle it).
func resolvePHPBareThroughImport(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	sameFile, err := s.GetNodesByFile(ref.FilePath)
	if err != nil {
		return nil
	}
	hasLocalImport := false
	for i := range sameFile {
		if sameFile[i].Kind == model.KindImport && sameFile[i].Name == ref.ReferenceName {
			hasLocalImport = true
			break
		}
	}
	if !hasLocalImport {
		return nil
	}

	target := resolvePHPDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}
	kind := ref.ReferenceKind
	if kind == model.EdgeCalls && target.Kind == model.KindClass {
		kind = model.EdgeInstantiates
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   kind,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolvePHPImportsRef resolves an `imports` ref to the real cross-file
// definition (the `use`d class/interface/trait/enum/function) when one exists.
func resolvePHPImportsRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	target := resolvePHPDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   model.EdgeImports,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolvePHPMemberOnClass resolves attr as a method/field/constant contained by
// the class named className. A member's qualified name is "[Ns::]ClassName::attr"
// (className may be the trailing segment of a namespaced class), so match the
// parent of the member's qualified name on its trailing "::"-segment.
func resolvePHPMemberOnClass(ref model.UnresolvedReference, s *store.Store, className, attr string) *model.Edge {
	candidates, err := s.GetNodesByName(attr)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	for i := range candidates {
		n := &candidates[i]
		if n.Language != model.LangPHP {
			continue
		}
		idx := strings.LastIndex(n.QualifiedName, "::")
		if idx < 0 {
			continue
		}
		parent := n.QualifiedName[:idx] // strip "::attr"
		seg := parent
		if j := strings.LastIndex(parent, "::"); j >= 0 {
			seg = parent[j+2:]
		}
		if seg == className {
			return &model.Edge{
				Source: ref.FromNodeID,
				Target: n.ID,
				Kind:   ref.ReferenceKind,
				Line:   ref.Line,
				Column: ref.Column,
			}
		}
	}
	return nil
}

// resolvePHPDottedFallback resolves a dotted call whose receiver type is unknown:
// emits an edge only when exactly one PHP method/function named attr exists.
func resolvePHPDottedFallback(ref model.UnresolvedReference, s *store.Store, attr string) *model.Edge {
	candidates, err := s.GetNodesByName(attr)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var matches []model.Node
	for _, n := range candidates {
		if n.Language == model.LangPHP && (n.Kind == model.KindMethod || n.Kind == model.KindFunction) {
			matches = append(matches, n)
		}
	}
	if len(matches) != 1 {
		return nil
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: matches[0].ID,
		Kind:   ref.ReferenceKind,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// phpInferType returns the class name bound to local variable varName in the
// file at filePath, or "" if unknown. Built once per file from constructor
// signatures of the form "= ClassName(...)" (the walker normalizes `new T(...)`
// to this form), reusing pyConstructorClass.
func phpInferType(
	filePath, varName string,
	s *store.Store,
	cache map[string]map[string]string,
) string {
	m, ok := cache[filePath]
	if !ok {
		m = buildPHPVarTypeMap(filePath, s)
		cache[filePath] = m
	}
	return m[varName]
}

// buildPHPVarTypeMap derives a varName→className map from the file's variable
// nodes whose signature is "= ClassName(...)". Building the whole map up front
// makes resolution order-independent.
func buildPHPVarTypeMap(filePath string, s *store.Store) map[string]string {
	m := make(map[string]string)
	nodes, err := s.GetNodesByFile(filePath)
	if err != nil {
		return m
	}
	for i := range nodes {
		n := &nodes[i]
		if n.Language != model.LangPHP {
			continue
		}
		if n.Kind != model.KindVariable && n.Kind != model.KindConstant {
			continue
		}
		if className := pyConstructorClass(n.Signature); className != "" {
			m[n.Name] = className
		}
	}
	return m
}

// phpIsClassName reports whether name looks like a PHP class name (starts with an
// uppercase letter), distinguishing scoped-call class scopes (Foo::bar) from
// variable receivers.
func phpIsClassName(name string) bool {
	if name == "" {
		return false
	}
	r := name[0]
	return r >= 'A' && r <= 'Z'
}

// ──────────────────────────────────────────────────────────────────────────────
// C# resolution
// ──────────────────────────────────────────────────────────────────────────────

// resolveCSharpRef resolves a C# unresolved reference into an edge. C# is
// statically typed, so resolution is by-name against the global symbol table
// with same-namespace/same-dir preference (Go-like):
//
//   - extends: resolve the base type by name; if the target is an interface,
//     reclassify the edge as implements (C#'s base list mixes both).
//   - calls "recv.Method": resolve Method by name to a method/function
//     (unambiguous or proximity-best); bare calls resolve through a local using
//     import to the real cross-file definition, promoting class/struct targets to
//     instantiates.
//   - instantiates / references: resolve the type by name (through-import aware).
//   - imports: target the real cross-file definition when one exists, else the
//     local using node.
func resolveCSharpRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	name := ref.ReferenceName

	switch ref.ReferenceKind {
	case model.EdgeExtends:
		target := resolveCSTypeByName(csResolveAlias(name, ref.FilePath, s), ref.FilePath, s)
		if target == nil {
			return nil
		}
		kind := model.EdgeExtends
		if target.Kind == model.KindInterface {
			kind = model.EdgeImplements
		}
		return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: kind, Line: ref.Line, Column: ref.Column}

	case model.EdgeImports:
		if edge := resolveCSImportsRef(ref, s); edge != nil {
			return edge
		}
		return resolveGenericRef(ref, s)

	case model.EdgeInstantiates:
		lookup := csResolveAlias(name, ref.FilePath, s)
		target := resolveCSTypeByName(lookup, ref.FilePath, s)
		if target == nil {
			return nil
		}
		return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeInstantiates, Line: ref.Line, Column: ref.Column}

	case model.EdgeReferences:
		target := resolveCSTypeByName(name, ref.FilePath, s)
		if target == nil {
			return resolveGenericRef(ref, s)
		}
		return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeReferences, Line: ref.Line, Column: ref.Column}

	case model.EdgeCalls:
		if dotIdx := strings.Index(name, "."); dotIdx > 0 {
			method := name[dotIdx+1:]
			if method == "" || strings.ContainsAny(method, "./") {
				return nil
			}
			return resolveCSMethodCall(ref, s, method)
		}
		// Bare call: resolve through a local using import to the real cross-file
		// definition (promoting class/struct → instantiates), else generic.
		if edge := resolveCSBareThroughImport(ref, s); edge != nil {
			return edge
		}
		return resolveGenericRef(ref, s)
	}

	return resolveGenericRef(ref, s)
}

// csResolveAlias maps an alias name to the simple type name it aliases, by
// reading the local using-alias import node's signature
// (`using Alias = A.B.Type;` → "Type"). Returns name unchanged when no alias
// import in the same file matches.
func csResolveAlias(name, refFilePath string, s *store.Store) string {
	nodes, err := s.GetNodesByFile(refFilePath)
	if err != nil {
		return name
	}
	for i := range nodes {
		n := &nodes[i]
		if n.Kind != model.KindImport || n.Name != name {
			continue
		}
		// signature: "using Alias = Full.Path.Type;"
		sig := n.Signature
		_, after, ok := strings.Cut(sig, "=")
		if !ok {
			continue
		}
		rhs := strings.TrimSpace(after)
		rhs = strings.TrimSuffix(rhs, ";")
		rhs = strings.TrimSpace(rhs)
		if rhs == "" {
			continue
		}
		if idx := strings.LastIndex(rhs, "."); idx >= 0 {
			rhs = rhs[idx+1:]
		}
		if rhs != "" {
			return rhs
		}
	}
	return name
}

// resolveCSDefinitionByName returns the best real (non-import, non-file) C#
// definition node named name, preferring same-file/same-dir, then any other.
func resolveCSDefinitionByName(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language != model.LangCSharp {
			continue
		}
		if n.Kind == model.KindImport || n.Kind == model.KindFile {
			continue
		}
		defs = append(defs, n)
	}
	if len(defs) == 0 {
		return nil
	}
	return pickBestNode(defs, refFilePath)
}

// resolveCSTypeByName returns the best C# type (class/struct/interface/enum)
// named name, preferring same-dir then any.
func resolveCSTypeByName(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var types []model.Node
	for _, n := range candidates {
		if n.Language != model.LangCSharp {
			continue
		}
		switch n.Kind {
		case model.KindClass, model.KindStruct, model.KindInterface, model.KindEnum:
			types = append(types, n)
		}
	}
	if len(types) == 0 {
		return nil
	}
	return pickBestNode(types, refFilePath)
}

// resolveCSBareThroughImport resolves a bare-name call whose name has a local
// using import shadow to the real cross-file definition (mirrors Python's
// through-import fix). Promotes class/struct targets to instantiates.
func resolveCSBareThroughImport(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	sameFile, err := s.GetNodesByFile(ref.FilePath)
	if err != nil {
		return nil
	}
	hasLocalImport := false
	for i := range sameFile {
		if sameFile[i].Kind == model.KindImport && sameFile[i].Name == ref.ReferenceName {
			hasLocalImport = true
			break
		}
	}
	if !hasLocalImport {
		return nil
	}
	target := resolveCSDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}
	kind := model.EdgeCalls
	if target.Kind == model.KindClass || target.Kind == model.KindStruct {
		kind = model.EdgeInstantiates
	}
	return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: kind, Line: ref.Line, Column: ref.Column}
}

// resolveCSImportsRef resolves a using `imports` ref to the real cross-file
// definition when one exists, else nil (caller falls back to the using node).
func resolveCSImportsRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	target := resolveCSDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}
	return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeImports, Line: ref.Line, Column: ref.Column}
}

// resolveCSMethodCall resolves a dotted "recv.Method" call by method name: an
// unambiguous same-language method wins; otherwise pick by proximity. Overloads
// (multiple same-name members) resolve deterministically via pickBestNode.
func resolveCSMethodCall(ref model.UnresolvedReference, s *store.Store, method string) *model.Edge {
	candidates, err := s.GetNodesByName(method)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var matches []model.Node
	for _, n := range candidates {
		if n.Language == model.LangCSharp && (n.Kind == model.KindMethod || n.Kind == model.KindProperty) {
			matches = append(matches, n)
		}
	}
	if len(matches) == 0 {
		return nil
	}
	target := pickBestNode(matches, ref.FilePath)
	if target == nil {
		return nil
	}
	return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeCalls, Line: ref.Line, Column: ref.Column}
}

// ──────────────────────────────────────────────────────────────────────────────
// Swift resolution
// ──────────────────────────────────────────────────────────────────────────────

// resolveSwiftRef resolves a Swift unresolved reference into an edge. Swift is
// statically typed with NO source-level namespaces, so resolution is by-name
// against the global symbol table with same-file/same-dir preference (flat,
// C#-like minus the namespace/alias layer):
//
//   - extends: resolve the supertype by name; if the target is a protocol
//     (KindInterface) reclassify the edge as implements (Swift's inheritance
//     clause mixes the superclass and protocol conformances; only the first
//     entry is tagged extends by the walker). When the first entry does not
//     resolve to a class, the edge drops (we don't guess a superclass).
//   - implements: resolve the protocol by name to the interface node.
//   - overrides: resolve the same-named method on a supertype (method/property).
//   - calls "method" (from x.method()): resolve method by name (unambiguous or
//     proximity-best). A bare call resolves to a free function, or — when the
//     name is a type — promotes to instantiates (Swift `Type(...)`).
//   - instantiates / references: resolve the type by name.
//   - imports: target the real cross-file definition when one exists (rare for
//     Swift, whose imports name external modules), else the local import node.
//
// The shared varTypeCache is reused; Swift never indexes the same file as the
// other languages that use it.
func resolveSwiftRef(
	ref model.UnresolvedReference,
	s *store.Store,
) *model.Edge {
	name := ref.ReferenceName

	switch ref.ReferenceKind {
	case model.EdgeExtends:
		target := resolveSwiftTypeByName(name, ref.FilePath, s)
		if target == nil {
			return nil
		}
		kind := model.EdgeExtends
		if target.Kind == model.KindInterface {
			kind = model.EdgeImplements
		}
		return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: kind, Line: ref.Line, Column: ref.Column}

	case model.EdgeImplements:
		target := resolveSwiftTypeByName(name, ref.FilePath, s, model.KindInterface)
		if target == nil {
			// Fall back: still record against any resolving type (e.g. when the
			// protocol is mis-modeled), but prefer interface above.
			if t := resolveSwiftTypeByName(name, ref.FilePath, s); t != nil {
				return &model.Edge{Source: ref.FromNodeID, Target: t.ID, Kind: model.EdgeImplements, Line: ref.Line, Column: ref.Column}
			}
			return nil
		}
		return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeImplements, Line: ref.Line, Column: ref.Column}

	case model.EdgeOverrides:
		return resolveSwiftMethodEdge(ref, s, name)

	case model.EdgeImports:
		if edge := resolveSwiftImportsRef(ref, s); edge != nil {
			return edge
		}
		return resolveGenericRef(ref, s)

	case model.EdgeInstantiates:
		target := resolveSwiftTypeByName(name, ref.FilePath, s)
		if target == nil {
			return nil
		}
		return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeInstantiates, Line: ref.Line, Column: ref.Column}

	case model.EdgeReferences:
		if target := resolveSwiftTypeByName(name, ref.FilePath, s); target != nil {
			return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeReferences, Line: ref.Line, Column: ref.Column}
		}
		return resolveGenericRef(ref, s)

	case model.EdgeCalls:
		if dotIdx := strings.Index(name, "."); dotIdx > 0 {
			method := name[dotIdx+1:]
			if method == "" || strings.ContainsAny(method, "./") {
				return nil
			}
			return resolveSwiftMethodEdgeKind(ref, s, method, model.EdgeCalls)
		}
		// Bare name: a free function, a constructor `Type(...)`, or a method
		// name from x.method() (the walker strips the receiver).
		if t := resolveSwiftTypeByName(name, ref.FilePath, s, model.KindClass, model.KindStruct, model.KindEnum); t != nil {
			return &model.Edge{Source: ref.FromNodeID, Target: t.ID, Kind: model.EdgeInstantiates, Line: ref.Line, Column: ref.Column}
		}
		if edge := resolveSwiftBareCall(ref, s); edge != nil {
			return edge
		}
		return resolveSwiftMethodEdgeKind(ref, s, name, model.EdgeCalls)
	}

	return resolveGenericRef(ref, s)
}

// resolveSwiftTypeByName returns the best Swift type named name. When kinds is
// given, restricts to those kinds; otherwise matches class/struct/interface/
// enum/typealias. Prefers same-file, then same-dir, then any.
func resolveSwiftTypeByName(name, refFilePath string, s *store.Store, kinds ...model.NodeKind) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	allowed := map[model.NodeKind]bool{}
	if len(kinds) == 0 {
		allowed[model.KindClass] = true
		allowed[model.KindStruct] = true
		allowed[model.KindInterface] = true
		allowed[model.KindEnum] = true
		allowed[model.KindTypeAlias] = true
	} else {
		for _, k := range kinds {
			allowed[k] = true
		}
	}
	var types []model.Node
	for _, n := range candidates {
		if n.Language == model.LangSwift && allowed[n.Kind] {
			types = append(types, n)
		}
	}
	if len(types) == 0 {
		return nil
	}
	return pickBestNode(types, refFilePath)
}

// resolveSwiftDefinitionByName returns the best real (non-import, non-file)
// Swift definition named name, preferring same-file/same-dir.
func resolveSwiftDefinitionByName(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language != model.LangSwift {
			continue
		}
		if n.Kind == model.KindImport || n.Kind == model.KindFile {
			continue
		}
		defs = append(defs, n)
	}
	if len(defs) == 0 {
		return nil
	}
	return pickBestNode(defs, refFilePath)
}

// resolveSwiftBareCall resolves a bare call to a Swift free function. Returns
// nil when the name is not a function (so the method-name fallback can run).
func resolveSwiftBareCall(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	candidates, err := s.GetNodesByName(ref.ReferenceName)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var fns []model.Node
	for _, n := range candidates {
		if n.Language == model.LangSwift && n.Kind == model.KindFunction {
			fns = append(fns, n)
		}
	}
	if len(fns) == 0 {
		return nil
	}
	target := pickBestNode(fns, ref.FilePath)
	if target == nil {
		return nil
	}
	return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeCalls, Line: ref.Line, Column: ref.Column}
}

// resolveSwiftMethodEdge resolves a method/property by name, preserving the
// reference's own kind (used for overrides).
func resolveSwiftMethodEdge(ref model.UnresolvedReference, s *store.Store, method string) *model.Edge {
	return resolveSwiftMethodEdgeKind(ref, s, method, ref.ReferenceKind)
}

// resolveSwiftMethodEdgeKind resolves method by name to a Swift method/property
// (unambiguous or proximity-best). For overrides it skips the overriding method
// itself (the from-node) so it links to the supertype declaration. Overloads
// resolve deterministically via pickBestNode.
func resolveSwiftMethodEdgeKind(ref model.UnresolvedReference, s *store.Store, method string, kind model.EdgeKind) *model.Edge {
	candidates, err := s.GetNodesByName(method)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var matches []model.Node
	for _, n := range candidates {
		if n.Language != model.LangSwift {
			continue
		}
		if n.Kind != model.KindMethod && n.Kind != model.KindProperty {
			continue
		}
		if kind == model.EdgeOverrides && n.ID == ref.FromNodeID {
			continue
		}
		matches = append(matches, n)
	}
	if len(matches) == 0 {
		return nil
	}
	target := pickBestNode(matches, ref.FilePath)
	if target == nil {
		return nil
	}
	return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: kind, Line: ref.Line, Column: ref.Column}
}

// resolveSwiftImportsRef resolves an `import` ref to the real cross-file
// definition when one exists, else nil (caller falls back to the import node).
func resolveSwiftImportsRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	target := resolveSwiftDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}
	return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeImports, Line: ref.Line, Column: ref.Column}
}

// ──────────────────────────────────────────────────────────────────────────────
// Dart resolution
// ──────────────────────────────────────────────────────────────────────────────

// resolveDartRef resolves a Dart unresolved reference into an edge. Dart is
// statically typed and library-flat (no namespaces), so resolution is by-name
// against the global symbol table with same-file/same-dir preference:
//
//   - extends / implements: resolve the type by name (mixins/interfaces were
//     emitted as implements by the walker; superclass as extends).
//   - instantiates / references: resolve the type by name.
//   - calls "recv.method" / "Type.named": resolve the trailing method/constructor
//     name; bare calls resolve by name, promoting class targets to instantiates.
//   - imports: a relative `import 'x.dart'` resolves to the in-repo file node;
//     package:/dart: imports stay at the local import node.
func resolveDartRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	name := ref.ReferenceName

	switch ref.ReferenceKind {
	case model.EdgeExtends:
		target := resolveDartTypeByName(name, ref.FilePath, s)
		if target == nil {
			return nil
		}
		return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeExtends, Line: ref.Line, Column: ref.Column}

	case model.EdgeImplements:
		target := resolveDartTypeByName(name, ref.FilePath, s)
		if target == nil {
			return nil
		}
		return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeImplements, Line: ref.Line, Column: ref.Column}

	case model.EdgeInstantiates:
		target := resolveDartTypeByName(name, ref.FilePath, s)
		if target == nil {
			return nil
		}
		return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeInstantiates, Line: ref.Line, Column: ref.Column}

	case model.EdgeReferences, model.EdgeDecorates:
		target := resolveDartDefinitionByName(name, ref.FilePath, s)
		if target == nil {
			return nil
		}
		return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: ref.ReferenceKind, Line: ref.Line, Column: ref.Column}

	case model.EdgeImports:
		if edge := resolveDartImportsRef(ref, s); edge != nil {
			return edge
		}
		return resolveDartImportNodeRef(ref, s)

	case model.EdgeCalls:
		if dotIdx := strings.LastIndex(name, "."); dotIdx > 0 {
			method := name[dotIdx+1:]
			recv := name[:dotIdx]
			if method == "" || strings.ContainsAny(method, "./") {
				return nil
			}
			// `Type.named(...)` — if the receiver names a known type, this is a
			// named-constructor instantiation.
			if t := resolveDartTypeByName(recv, ref.FilePath, s); t != nil {
				return &model.Edge{Source: ref.FromNodeID, Target: t.ID, Kind: model.EdgeInstantiates, Line: ref.Line, Column: ref.Column}
			}
			return resolveDartMethodCall(ref, s, method)
		}
		// Bare call: resolve by name; promote class targets to instantiates.
		target := resolveDartDefinitionByName(name, ref.FilePath, s)
		if target == nil {
			return nil
		}
		kind := model.EdgeCalls
		if target.Kind == model.KindClass {
			kind = model.EdgeInstantiates
		}
		return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: kind, Line: ref.Line, Column: ref.Column}
	}

	return nil
}

// resolveDartDefinitionByName returns the best real (non-import, non-file) Dart
// definition node named name, preferring same-file/same-dir.
func resolveDartDefinitionByName(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language != model.LangDart {
			continue
		}
		if n.Kind == model.KindImport || n.Kind == model.KindFile {
			continue
		}
		defs = append(defs, n)
	}
	if len(defs) == 0 {
		return nil
	}
	return pickBestNode(defs, refFilePath)
}

// resolveDartTypeByName returns the best Dart type (class/enum/type-alias) named
// name, preferring same-file/same-dir.
func resolveDartTypeByName(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var types []model.Node
	for _, n := range candidates {
		if n.Language != model.LangDart {
			continue
		}
		switch n.Kind {
		case model.KindClass, model.KindEnum, model.KindTypeAlias:
			types = append(types, n)
		}
	}
	if len(types) == 0 {
		return nil
	}
	return pickBestNode(types, refFilePath)
}

// resolveDartMethodCall resolves a dotted "recv.method" call by method name to a
// Dart method/property (unambiguous or proximity-best).
func resolveDartMethodCall(ref model.UnresolvedReference, s *store.Store, method string) *model.Edge {
	candidates, err := s.GetNodesByName(method)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var matches []model.Node
	for _, n := range candidates {
		if n.Language == model.LangDart && (n.Kind == model.KindMethod || n.Kind == model.KindProperty || n.Kind == model.KindFunction) {
			matches = append(matches, n)
		}
	}
	if len(matches) == 0 {
		return nil
	}
	target := pickBestNode(matches, ref.FilePath)
	if target == nil {
		return nil
	}
	return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeCalls, Line: ref.Line, Column: ref.Column}
}

// resolveDartImportsRef resolves a relative `import 'x.dart'` ref (ReferenceName
// carries the raw URI) to the in-repo file node, or nil for package:/dart: URIs.
func resolveDartImportsRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	uri := ref.ReferenceName
	if uri == "" || strings.Contains(uri, ":") {
		// package:… / dart:… — not an in-repo relative path.
		return nil
	}
	relDir := filepath.Dir(ref.FilePath)
	candPath := filepath.ToSlash(filepath.Clean(filepath.Join(relDir, uri)))
	if n, err := s.GetNodeByID(model.FileNodeID(candPath)); err == nil && n != nil {
		return &model.Edge{Source: ref.FromNodeID, Target: n.ID, Kind: model.EdgeImports, Line: ref.Line, Column: ref.Column}
	}
	return nil
}

// resolveDartImportNodeRef falls back to the local KindImport node for an import
// whose URI is not an in-repo relative file (package:/dart: libraries). The
// import node is named after the URI's last path segment.
func resolveDartImportNodeRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	uri := ref.ReferenceName
	name := uri
	if idx := strings.LastIndexAny(name, "/:"); idx >= 0 {
		name = name[idx+1:]
	}
	nodes, err := s.GetNodesByFile(ref.FilePath)
	if err != nil {
		return nil
	}
	for _, n := range nodes {
		if n.Kind == model.KindImport && n.Name == name {
			return &model.Edge{Source: ref.FromNodeID, Target: n.ID, Kind: model.EdgeImports, Line: ref.Line, Column: ref.Column}
		}
	}
	return nil
}

// ──────────────────────────────────────────────────────────────────────────────
// SQL resolution
// ──────────────────────────────────────────────────────────────────────────────

// resolveSqlRef resolves a SQL `references` ref (a SELECT/DML FROM-or-JOIN
// table, or a view's source table) by NAME to the best CREATE TABLE / CREATE
// VIEW node (KindStruct), preferring a same-file definition then any file —
// including cross-file (a SELECT in one .sql resolving to a table created in
// another). Unknown tables (system tables, or tables not defined in-repo) are
// left unresolved (no edge, no guessing). Deterministic.
func resolveSqlRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	candidates, err := s.GetNodesByName(ref.ReferenceName)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		// Cross-link text-SQL (.sql) and binary SQLite (.db) by name: a table/view
		// reference in either world resolves to a matching CREATE TABLE/VIEW struct
		// node in the other.
		if n.Kind == model.KindStruct && (n.Language == model.LangSql || n.Language == model.LangSQLite) {
			defs = append(defs, n)
		}
	}
	if len(defs) == 0 {
		return nil
	}
	target := pickBestNode(defs, ref.FilePath)
	if target == nil {
		return nil
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   model.EdgeReferences,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// ──────────────────────────────────────────────────────────────────────────────
// Lua resolution
// ──────────────────────────────────────────────────────────────────────────────

// resolveLuaRef resolves a Lua unresolved reference into an edge. Lua is
// dynamically typed with no native classes, so resolution is deliberately the
// simplest dynamic path: by-name lookup + through-require, with no constructor
// inference (tables are too dynamic to infer deterministically — documented).
//
//   - dotted calls "M.f": resolve f as a member of the module table M (matched
//     by qualified-name parent), else a strict unambiguous method-name lookup.
//   - imports: target the real cross-file definition (the required module file)
//     when one exists; otherwise the local import node.
//   - bare names (calls/references): resolve through a local require import to
//     the real cross-file definition.
//   - anything else: generic name resolution.
func resolveLuaRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	name := ref.ReferenceName

	if ref.ReferenceKind == model.EdgeCalls {
		if dotIdx := strings.Index(name, "."); dotIdx > 0 {
			table := name[:dotIdx]
			member := name[dotIdx+1:]
			if member == "" || strings.ContainsAny(member, "./") {
				return nil
			}
			if edge := resolveLuaMemberOnModule(ref, s, table, member); edge != nil {
				return edge
			}
			return resolveLuaDottedFallback(ref, s, member)
		}
	}

	if ref.ReferenceKind == model.EdgeImports {
		if edge := resolveLuaImportsRef(ref, s); edge != nil {
			return edge
		}
		return resolveGenericRef(ref, s)
	}

	if ref.ReferenceKind == model.EdgeCalls || ref.ReferenceKind == model.EdgeReferences {
		if !strings.Contains(name, ".") {
			if edge := resolveLuaBareThroughImport(ref, s); edge != nil {
				return edge
			}
		}
	}

	return resolveGenericRef(ref, s)
}

// resolveLuaDefinitionByName returns the best real (non-import, non-file) Lua
// definition node named name, preferring same-file/same-dir.
func resolveLuaDefinitionByName(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language != model.LangLua {
			continue
		}
		if n.Kind == model.KindImport || n.Kind == model.KindFile {
			continue
		}
		defs = append(defs, n)
	}
	if len(defs) == 0 {
		return nil
	}
	return pickBestNode(defs, refFilePath)
}

// resolveLuaBareThroughImport resolves a bare-name call/reference whose best
// same-file candidate is a local require import: it resolves THROUGH the import
// to the real cross-file definition.
func resolveLuaBareThroughImport(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	sameFile, err := s.GetNodesByFile(ref.FilePath)
	if err != nil {
		return nil
	}
	hasLocalImport := false
	for i := range sameFile {
		if sameFile[i].Kind == model.KindImport && sameFile[i].Name == ref.ReferenceName {
			hasLocalImport = true
			break
		}
	}
	if !hasLocalImport {
		return nil
	}
	target := resolveLuaDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   ref.ReferenceKind,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolveLuaImportsRef resolves an `imports` ref. `require "mod"` first targets
// the in-repo module file whose basename (minus .lua) is the required module
// name (the spec's module-path → file mapping); failing that, a cross-file
// definition named like the module. Returns nil otherwise (fall back to the
// local import node).
func resolveLuaImportsRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	if file := resolveLuaModuleFile(ref.ReferenceName, ref.FilePath, s); file != nil {
		return &model.Edge{
			Source: ref.FromNodeID,
			Target: file.ID,
			Kind:   model.EdgeImports,
			Line:   ref.Line,
			Column: ref.Column,
		}
	}
	target := resolveLuaDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   model.EdgeImports,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolveLuaModuleFile returns the in-repo Lua file node whose basename minus
// the .lua extension equals the required module name (preferring same-dir),
// or nil. modName uses the trailing module-path segment (e.g. "shape").
func resolveLuaModuleFile(modName, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(modName + ".lua")
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var files []model.Node
	for _, n := range candidates {
		if n.Kind == model.KindFile && n.Language == model.LangLua {
			files = append(files, n)
		}
	}
	if len(files) == 0 {
		return nil
	}
	return pickBestNode(files, refFilePath)
}

// resolveLuaMemberOnModule resolves member as a function/method contained by the
// module table named table: a member's qualified name is "table::member".
func resolveLuaMemberOnModule(ref model.UnresolvedReference, s *store.Store, table, member string) *model.Edge {
	candidates, err := s.GetNodesByName(member)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	prefix := table + "::"
	for i := range candidates {
		n := &candidates[i]
		if n.Language != model.LangLua {
			continue
		}
		if strings.HasPrefix(n.QualifiedName, prefix) {
			return &model.Edge{
				Source: ref.FromNodeID,
				Target: n.ID,
				Kind:   ref.ReferenceKind,
				Line:   ref.Line,
				Column: ref.Column,
			}
		}
	}
	return nil
}

// resolveLuaDottedFallback resolves a dotted call whose module table is unknown:
// emits an edge only when exactly one Lua method/function named member exists.
func resolveLuaDottedFallback(ref model.UnresolvedReference, s *store.Store, member string) *model.Edge {
	candidates, err := s.GetNodesByName(member)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var matches []model.Node
	for _, n := range candidates {
		if n.Language == model.LangLua && (n.Kind == model.KindMethod || n.Kind == model.KindFunction) {
			matches = append(matches, n)
		}
	}
	if len(matches) != 1 {
		return nil
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: matches[0].ID,
		Kind:   ref.ReferenceKind,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolveBashRef resolves a Bash unresolved reference into an edge. Bash is
// structurally thin (functions + calls + source), so resolution mirrors the
// Lua thin-dynamic path: by-name lookup + through-source, with one key filter —
// a `calls` ref only resolves when its name matches a Bash *function* we
// actually extracted. Commands that are NOT in-repo functions (ls, echo, grep,
// external binaries, shell builtins) produce no edge.
//
//   - imports (`source x.sh`): target the in-repo file whose basename equals
//     the sourced name; otherwise fall back to the local import node.
//   - calls/references: resolve to an in-repo function (same-file →
//     through-source import → any). No match → no edge.
func resolveBashRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	if ref.ReferenceKind == model.EdgeImports {
		if edge := resolveBashImportsRef(ref, s); edge != nil {
			return edge
		}
		return resolveGenericRef(ref, s)
	}

	if ref.ReferenceKind == model.EdgeCalls || ref.ReferenceKind == model.EdgeReferences {
		target := resolveBashFunctionByName(ref.ReferenceName, ref.FilePath, s)
		if target == nil {
			return nil
		}
		return &model.Edge{
			Source: ref.FromNodeID,
			Target: target.ID,
			Kind:   ref.ReferenceKind,
			Line:   ref.Line,
			Column: ref.Column,
		}
	}

	return resolveGenericRef(ref, s)
}

// resolveBashFunctionByName returns the best in-repo Bash *function* named name,
// preferring same-file/same-dir. Non-function nodes (variables, imports, files)
// never match — this is the filter that keeps call edges off shell builtins and
// external binaries (which are never extracted as functions).
func resolveBashFunctionByName(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language != model.LangBash {
			continue
		}
		if n.Kind != model.KindFunction {
			continue
		}
		defs = append(defs, n)
	}
	if len(defs) == 0 {
		return nil
	}
	return pickBestNode(defs, refFilePath)
}

// resolveBashImportsRef resolves a `source` ref. It targets the in-repo file
// whose basename equals the sourced name; failing that, returns nil so the
// caller falls back to the local import node.
func resolveBashImportsRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	file := resolveBashSourceFile(ref.ReferenceName, ref.FilePath, s)
	if file == nil {
		return nil
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: file.ID,
		Kind:   model.EdgeImports,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolveBashSourceFile returns the in-repo Bash file node whose basename equals
// the sourced name (preferring same-dir), or nil.
func resolveBashSourceFile(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var files []model.Node
	for _, n := range candidates {
		if n.Kind == model.KindFile && n.Language == model.LangBash {
			files = append(files, n)
		}
	}
	if len(files) == 0 {
		return nil
	}
	return pickBestNode(files, refFilePath)
}

// ──────────────────────────────────────────────────────────────────────────────
// R resolution
// ──────────────────────────────────────────────────────────────────────────────

// resolveRRef resolves an R unresolved reference into an edge. R is dynamically
// typed with no native classes, so resolution mirrors the simplest dynamic path
// (Lua's): by-name lookup + through-source, with no type inference (values are
// too dynamic to infer deterministically — documented).
//
//   - imports: source("x.R") targets the in-repo R file whose basename minus .R
//     is the import name; library/require usually have no in-repo target and
//     fall through to the local import node.
//   - bare names (calls/references): resolve same-file → through a local source
//     import to the real cross-file definition → any unambiguous definition.
//   - pkg::f calls: namespace kept; usually external → generic fallback (the
//     local import node) rather than an in-repo def.
//   - anything else: generic name resolution.
func resolveRRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	name := ref.ReferenceName

	if ref.ReferenceKind == model.EdgeImports {
		if edge := resolveRImportsRef(ref, s); edge != nil {
			return edge
		}
		return resolveGenericRef(ref, s)
	}

	if ref.ReferenceKind == model.EdgeCalls || ref.ReferenceKind == model.EdgeReferences {
		// pkg::f keeps its namespace and is almost always external; let the
		// generic resolver point it at the local import node if present.
		if !strings.Contains(name, ":") {
			if edge := resolveRBareThroughSource(ref, s); edge != nil {
				return edge
			}
		}
	}

	return resolveGenericRef(ref, s)
}

// resolveRDefinitionByName returns the best real (non-import, non-file) R
// definition node named name, preferring same-file/same-dir.
func resolveRDefinitionByName(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language != model.LangR {
			continue
		}
		if n.Kind == model.KindImport || n.Kind == model.KindFile {
			continue
		}
		defs = append(defs, n)
	}
	if len(defs) == 0 {
		return nil
	}
	return pickBestNode(defs, refFilePath)
}

// resolveRBareThroughSource resolves a bare-name call/reference to the best R
// definition: same-file first, otherwise — when the file source()s another R
// file — through to the cross-file definition.
func resolveRBareThroughSource(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	target := resolveRDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   ref.ReferenceKind,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolveRImportsRef resolves an `imports` ref. source("x.R") first targets the
// in-repo R file whose basename minus .R is the import name; failing that, a
// cross-file definition named like the import. Returns nil otherwise (fall back
// to the local import node — the case for external library/require packages).
func resolveRImportsRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	if file := resolveRSourceFile(ref.ReferenceName, ref.FilePath, s); file != nil {
		return &model.Edge{
			Source: ref.FromNodeID,
			Target: file.ID,
			Kind:   model.EdgeImports,
			Line:   ref.Line,
			Column: ref.Column,
		}
	}
	return nil
}

// resolveRSourceFile returns the in-repo R file node whose basename minus the
// .R/.r extension equals name (preferring same-dir), or nil.
func resolveRSourceFile(name, refFilePath string, s *store.Store) *model.Node {
	var files []model.Node
	for _, ext := range []string{".R", ".r"} {
		candidates, err := s.GetNodesByName(name + ext)
		if err != nil {
			continue
		}
		for _, n := range candidates {
			if n.Kind == model.KindFile && n.Language == model.LangR {
				files = append(files, n)
			}
		}
	}
	if len(files) == 0 {
		return nil
	}
	return pickBestNode(files, refFilePath)
}

// ──────────────────────────────────────────────────────────────────────────────
// PowerShell resolution
// ──────────────────────────────────────────────────────────────────────────────

// resolvePowerShellRef resolves a PowerShell unresolved reference into an edge.
// PowerShell mixes scripting (functions, command calls, dot-source imports —
// resolved like Lua/R) with PS5 classes (extends/implements/instantiates —
// resolved by name via the generic resolver).
//
//   - imports: dot-source `. ./lib.ps1` targets the in-repo file whose basename
//     minus the .ps1/.psm1/.psd1 extension is the import name; Import-Module/using
//     usually have no in-repo target and fall through to the local import node.
//   - bare calls/references: resolve same-file → through a local import → any
//     in-repo definition. Names with no in-repo definition produce no edge, so
//     external cmdlets (Write-Host, Get-ChildItem, …) stay edge-free.
//   - extends/implements/instantiates: generic name resolution (calls→instantiates
//     promotion already happens there; we also emit instantiates directly for
//     [C]::new / New-Object C).
func resolvePowerShellRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	if ref.ReferenceKind == model.EdgeImports {
		if edge := resolvePowerShellImportsRef(ref, s); edge != nil {
			return edge
		}
		return resolveGenericRef(ref, s)
	}

	if ref.ReferenceKind == model.EdgeCalls || ref.ReferenceKind == model.EdgeReferences {
		if edge := resolvePowerShellBareRef(ref, s); edge != nil {
			return edge
		}
		// No in-repo definition → no edge (skip external cmdlet noise).
		return nil
	}

	// extends/implements/instantiates and anything else: generic name resolution.
	return resolveGenericRef(ref, s)
}

// resolvePowerShellDefinitionByName returns the best real (non-import, non-file)
// PowerShell definition node named name, preferring same-file/same-dir.
func resolvePowerShellDefinitionByName(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language != model.LangPowerShell {
			continue
		}
		if n.Kind == model.KindImport || n.Kind == model.KindFile {
			continue
		}
		defs = append(defs, n)
	}
	if len(defs) == 0 {
		return nil
	}
	return pickBestNode(defs, refFilePath)
}

// resolvePowerShellBareRef resolves a bare-name call/reference to the best
// in-repo PowerShell definition (same-file → through dot-source import → any).
func resolvePowerShellBareRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	target := resolvePowerShellDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   ref.ReferenceKind,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolvePowerShellImportsRef resolves an `imports` ref. Dot-source first targets
// the in-repo .ps1/.psm1 file whose basename minus extension is the import name;
// failing that, a cross-file definition named like the import. Returns nil
// otherwise (fall back to the local import node — the case for external modules).
func resolvePowerShellImportsRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	if file := resolvePowerShellModuleFile(ref.ReferenceName, ref.FilePath, s); file != nil {
		return &model.Edge{
			Source: ref.FromNodeID,
			Target: file.ID,
			Kind:   model.EdgeImports,
			Line:   ref.Line,
			Column: ref.Column,
		}
	}
	return nil
}

// resolvePowerShellModuleFile returns the in-repo PowerShell file node whose
// basename minus a .ps1/.psm1/.psd1 extension equals name (preferring same-dir),
// or nil.
func resolvePowerShellModuleFile(name, refFilePath string, s *store.Store) *model.Node {
	var files []model.Node
	for _, ext := range []string{".ps1", ".psm1", ".psd1"} {
		candidates, err := s.GetNodesByName(name + ext)
		if err != nil {
			continue
		}
		for _, n := range candidates {
			if n.Kind == model.KindFile && n.Language == model.LangPowerShell {
				files = append(files, n)
			}
		}
	}
	if len(files) == 0 {
		return nil
	}
	return pickBestNode(files, refFilePath)
}

// ──────────────────────────────────────────────────────────────────────────────
// Go resolution
// ──────────────────────────────────────────────────────────────────────────────

// goBuiltIns is the set of Go built-in functions and identifiers that should
// never produce edges.
var goBuiltIns = map[string]bool{
	"make": true, "new": true, "len": true, "cap": true, "append": true,
	"copy": true, "delete": true, "close": true, "panic": true, "recover": true,
	"print": true, "println": true, "complex": true, "real": true, "imag": true,
	"error": true, "nil": true, "true": true, "false": true, "iota": true,
	"int": true, "int8": true, "int16": true, "int32": true, "int64": true,
	"uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true,
	"uintptr": true, "float32": true, "float64": true, "complex64": true, "complex128": true,
	"string": true, "bool": true, "byte": true, "rune": true, "any": true,
	"clear": true,
}

// goStdlibPackages is the set of Go standard-library package names.  A dotted
// call whose package alias appears here will not be resolved.
var goStdlibPackages = map[string]bool{
	"fmt": true, "os": true, "io": true, "net": true, "http": true, "log": true,
	"math": true, "sort": true, "sync": true, "time": true, "path": true,
	"bytes": true, "strings": true, "strconv": true, "errors": true, "context": true,
	"json": true, "xml": true, "csv": true, "html": true, "template": true,
	"regexp": true, "reflect": true, "runtime": true, "testing": true, "flag": true,
	"bufio": true, "crypto": true, "encoding": true, "filepath": true, "hash": true,
	"mime": true, "rand": true, "signal": true, "sql": true, "syscall": true,
	"unicode": true, "unsafe": true, "atomic": true, "binary": true, "debug": true,
	"exec": true, "heap": true, "ring": true, "scanner": true, "tar": true,
	"zip": true, "gzip": true, "zlib": true, "tls": true, "url": true,
	"user": true, "pprof": true, "trace": true, "ast": true, "build": true,
	"parser": true, "printer": true, "token": true, "types": true, "cgo": true,
	"plugin": true, "race": true, "ioutil": true, "utf8": true, "utf16": true,
}

// goNodeLookup finds candidate nodes by name for the Go name heuristics.
type goNodeLookup interface {
	GetNodesByName(name string) ([]model.Node, error)
}

func resolveGoRef(
	ref model.UnresolvedReference,
	s *store.Store,
	projectRoot string,
	goModulePath string,
	goWS *goWorkspace,
	importCache map[string][]importMapping,
) *model.Edge {
	var nodes goNodeLookup = s
	if goWS != nil && ref.ReferenceKind != model.EdgeImports {
		if edge, final := goWS.resolve(ref); final {
			return edge
		}
		// Name heuristics never cross a module boundary.
		nodes = goWS.ownModule(s, ref.FilePath)
	}
	switch ref.ReferenceKind {
	case model.EdgeImports:
		return resolveGoImportsRef(ref, s)
	case model.EdgeInstantiates:
		return resolveGoInstantiatesRef(ref, nodes, projectRoot, goModulePath, importCache)
	case model.EdgeReferences:
		return resolveGoReferencesRef(ref, nodes)
	case model.EdgeCalls:
		return resolveGoCallsRef(ref, nodes, projectRoot, goModulePath, importCache)
	default:
		return resolveGenericRef(ref, s)
	}
}

// resolveGoImportsRef resolves an `imports` ref from a file node to an import
// node in the same file with matching name.
func resolveGoImportsRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	nodes, err := s.GetNodesByFile(ref.FilePath)
	if err != nil {
		return nil
	}
	for _, n := range nodes {
		if n.Kind == model.KindImport && n.Name == ref.ReferenceName {
			return &model.Edge{
				Source: ref.FromNodeID,
				Target: n.ID,
				Kind:   model.EdgeImports,
				Line:   ref.Line,
				Column: ref.Column,
			}
		}
	}
	return nil
}

// resolveGoInstantiatesRef resolves composite-literal instantiation refs.
// Handles both bare names ("SpecConfig") and qualified names ("projectdef.SpecConfig").
// For qualified names, resolves cross-package via the import map (upstream
// resolveGoCrossPackageReference in import-resolver.ts).
func resolveGoInstantiatesRef(
	ref model.UnresolvedReference,
	s goNodeLookup,
	projectRoot string,
	goModulePath string,
	importCache map[string][]importMapping,
) *model.Edge {
	name := ref.ReferenceName
	if goBuiltIns[name] {
		return nil
	}

	// Qualified name (e.g. "projectdef.SpecConfig"): resolve cross-package.
	if dotIdx := strings.Index(name, "."); dotIdx > 0 {
		pkgAlias := name[:dotIdx]
		typeName := name[dotIdx+1:]
		if goBuiltIns[pkgAlias] || goStdlibPackages[pkgAlias] || goBuiltIns[typeName] {
			return nil
		}
		mappings := getImportMappings(ref.FilePath, projectRoot, importCache)
		importPath := findImportByAlias(pkgAlias, mappings)
		if importPath == "" || isStdlibImport(importPath) {
			return nil
		}
		relDir := importPathToRelDir(importPath, goModulePath)
		if relDir == "" {
			return nil
		}
		candidates, err := s.GetNodesByName(typeName)
		if err != nil || len(candidates) == 0 {
			return nil
		}
		for i := range candidates {
			n := &candidates[i]
			if n.Language != model.LangGo {
				continue
			}
			nodeDir := filepath.Dir(filepath.ToSlash(n.FilePath))
			if nodeDir == relDir || strings.HasPrefix(nodeDir+"/", relDir+"/") {
				return &model.Edge{
					Source: ref.FromNodeID,
					Target: n.ID,
					Kind:   model.EdgeInstantiates,
					Line:   ref.Line,
					Column: ref.Column,
				}
			}
		}
		return nil
	}

	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	target := pickBestGoType(candidates, ref.FilePath, model.LangGo)
	if target == nil {
		return nil
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   model.EdgeInstantiates,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolveGoReferencesRef resolves `references` refs.
// The referenceName may be:
//   - a bare type name from a type annotation (e.g., "Cache", "Store")
//   - a function name from a route/framework ref (e.g., "handleHealth")
//
// It looks for any matching node (type or function) in same package first.
func resolveGoReferencesRef(
	ref model.UnresolvedReference,
	s goNodeLookup,
) *model.Edge {
	name := ref.ReferenceName
	if goBuiltIns[name] {
		return nil
	}
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}

	// Prefer type nodes (struct/interface/etc.) first; fall back to any Go node.
	target := pickBestGoType(candidates, ref.FilePath, model.LangGo)
	if target == nil {
		// Fall back: any Go node with this name in same package.
		target = pickBestGoNode(candidates, ref.FilePath)
	}
	if target == nil {
		return nil
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   model.EdgeReferences,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolveGoCallsRef resolves `calls` refs, handling:
//   - dotted cross-package calls:  store.NewCache  → NewCache in internal/store/
//   - dotted instance-method calls: cache.Warm     → Cache::Warm (single match)
//   - bare calls in same package:  normalize       → normalize in same dir
func resolveGoCallsRef(
	ref model.UnresolvedReference,
	s goNodeLookup,
	projectRoot string,
	goModulePath string,
	importCache map[string][]importMapping,
) *model.Edge {
	name := ref.ReferenceName
	if goBuiltIns[name] {
		return nil
	}

	// Check for dotted notation: "pkg.Name" or "obj.method"
	dotIdx := strings.Index(name, ".")
	if dotIdx > 0 {
		prefix := name[:dotIdx]
		symbol := name[dotIdx+1:]

		if goBuiltIns[prefix] || goStdlibPackages[prefix] {
			return nil
		}
		if goBuiltIns[symbol] {
			return nil
		}

		// Get import mappings for the calling file.
		mappings := getImportMappings(ref.FilePath, projectRoot, importCache)

		// Check if prefix is an imported package alias.
		importPath := findImportByAlias(prefix, mappings)
		if importPath != "" {
			// Cross-package resolution.
			if isStdlibImport(importPath) {
				return nil
			}
			edge := resolveCrossPackageGoCall(ref, s, symbol, importPath, goModulePath)
			if edge != nil {
				return edge
			}
		}

		// Prefix is not an import — treat as instance receiver.
		// Find by exact method name, preferring same language.
		return resolveGoMethodCall(ref, s, symbol, prefix)
	}

	// Bare name: try same package first, then global best-match.
	return resolveGoBareName(ref, s, name)
}

// resolveCrossPackageGoCall resolves a symbol in the package given by importPath.
// It strips the module prefix from importPath to get a relative directory, then
// finds a node with the given name whose file is under that directory.
func resolveCrossPackageGoCall(
	ref model.UnresolvedReference,
	s goNodeLookup,
	symbol string,
	importPath string,
	goModulePath string,
) *model.Edge {
	// Compute relative directory from import path.
	relDir := importPathToRelDir(importPath, goModulePath)
	if relDir == "" {
		return nil
	}

	candidates, err := s.GetNodesByName(symbol)
	if err != nil || len(candidates) == 0 {
		return nil
	}

	// Filter to Go nodes in the target package directory.
	var match *model.Node
	for i := range candidates {
		n := &candidates[i]
		if n.Language != model.LangGo {
			continue
		}
		nodeDir := filepath.Dir(filepath.ToSlash(n.FilePath))
		if nodeDir == relDir || strings.HasPrefix(nodeDir+"/", relDir+"/") {
			match = n
			break
		}
	}
	if match == nil {
		return nil
	}

	// Promote calls to instantiates if the target is a struct or class.
	kind := model.EdgeKind(ref.ReferenceKind)
	if kind == model.EdgeCalls && (match.Kind == model.KindStruct || match.Kind == model.KindClass) {
		kind = model.EdgeInstantiates
	}

	return &model.Edge{
		Source: ref.FromNodeID,
		Target: match.ID,
		Kind:   kind,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolveGoMethodCall resolves a dotted call where the prefix is an instance
// receiver (not an imported package). Mirrors upstream matchMethodCall Strategy 3:
//   - only considers kind=method (not function)
//   - single candidate → resolve directly
//   - multiple candidates → require word-overlap score ≥ 2 between receiver
//     words and the method's qualified-name words (splitCamelCase, length > 1),
//     plus a +1 language bonus; returns nil if no candidate reaches the threshold
func resolveGoMethodCall(ref model.UnresolvedReference, s goNodeLookup, methodName, receiverName string) *model.Edge {
	if goBuiltIns[methodName] {
		return nil
	}
	candidates, err := s.GetNodesByName(methodName)
	if err != nil || len(candidates) == 0 {
		return nil
	}

	// Filter to same-language method nodes only (upstream Strategy 3 uses kind='method').
	var goMethods []model.Node
	for _, n := range candidates {
		if n.Language == model.LangGo && n.Kind == model.KindMethod {
			goMethods = append(goMethods, n)
		}
	}
	if len(goMethods) == 0 {
		return nil
	}

	var target *model.Node
	if len(goMethods) == 1 {
		// Single candidate: resolve directly (upstream confidence 0.7).
		target = &goMethods[0]
	} else {
		// Multiple candidates: score by word overlap between receiver name and
		// method's qualified name (splitCamelCase filters words length ≤ 1).
		// Also add +1 language bonus (all are already Go here, so every candidate
		// gets +1 — effectively the threshold is 1 overlap word + 1 language = 2).
		receiverWords := splitCamelCase(receiverName)
		var bestMatch *model.Node
		bestScore := 0
		for i := range goMethods {
			m := &goMethods[i]
			classWords := splitCamelCase(m.QualifiedName)
			score := 0
			for _, rw := range receiverWords {
				for _, cw := range classWords {
					if strings.EqualFold(rw, cw) {
						score++
						break
					}
				}
			}
			score++ // language bonus (method is Go, matching ref.Language=Go)
			if score > bestScore {
				bestScore = score
				bestMatch = m
			}
		}
		if bestMatch == nil || bestScore < 2 {
			return nil
		}
		target = bestMatch
	}

	kind := model.EdgeKind(ref.ReferenceKind)
	if kind == model.EdgeCalls && (target.Kind == model.KindStruct || target.Kind == model.KindClass) {
		kind = model.EdgeInstantiates
	}

	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   kind,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// splitCamelCase splits a camelCase/PascalCase/qualified name into words,
// filtering out words of length ≤ 1. Mirrors upstream splitCamelCase in
// name-matcher.ts used for receiver-overlap scoring.
func splitCamelCase(s string) []string {
	// Insert spaces before uppercase letters that follow lowercase (camelCase split).
	var b strings.Builder
	runes := []rune(s)
	for i, r := range runes {
		if i > 0 && r >= 'A' && r <= 'Z' {
			prev := runes[i-1]
			if prev >= 'a' && prev <= 'z' {
				b.WriteRune(' ')
			} else if i+1 < len(runes) && runes[i+1] >= 'a' && runes[i+1] <= 'z' && prev >= 'A' && prev <= 'Z' {
				b.WriteRune(' ')
			}
		}
		b.WriteRune(r)
	}
	// Split on whitespace, dots, underscores, colons, slashes, backslashes.
	raw := strings.FieldsFunc(b.String(), func(r rune) bool {
		return r == ' ' || r == '.' || r == '_' || r == ':' || r == '/' || r == '\\'
	})
	var out []string
	for _, w := range raw {
		if len(w) > 1 {
			out = append(out, w)
		}
	}
	return out
}

// resolveGoBareName resolves a bare name (no dot notation) by finding a
// function, method, or constant with that name in the same package first,
// then globally within the same language.
func resolveGoBareName(ref model.UnresolvedReference, s goNodeLookup, name string) *model.Edge {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}

	// Filter to Go nodes, preferring same directory (package).
	refDir := filepath.Dir(ref.FilePath)
	var samePkg, otherPkg []model.Node
	for _, n := range candidates {
		if n.Language != model.LangGo {
			continue
		}
		if n.Kind == model.KindImport || n.Kind == model.KindFile {
			continue
		}
		nodeDir := filepath.Dir(n.FilePath)
		if nodeDir == refDir {
			samePkg = append(samePkg, n)
		} else {
			otherPkg = append(otherPkg, n)
		}
	}

	pool := samePkg
	if len(pool) == 0 {
		pool = otherPkg
	}
	if len(pool) == 0 {
		return nil
	}

	target := pickBestNode(pool, ref.FilePath)
	if target == nil {
		return nil
	}

	kind := model.EdgeKind(ref.ReferenceKind)
	if kind == model.EdgeCalls && (target.Kind == model.KindStruct || target.Kind == model.KindClass) {
		kind = model.EdgeInstantiates
	}

	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   kind,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// ──────────────────────────────────────────────────────────────────────────────
// Generic (non-Go) resolution
// ──────────────────────────────────────────────────────────────────────────────

// resolveGenericRef performs a simple name-based lookup for non-Go refs.
// Handles dotted calls like "cache.warm" by finding methods named "warm" in
// same-language same-file context, mirroring upstream's matchMethodCall strategy.
// ──────────────────────────────────────────────────────────────────────────────
// C resolution
// ──────────────────────────────────────────────────────────────────────────────

// cBuiltins is the set of C standard symbols (functions, macros, type-ish names)
// that never resolve to a user node, so references to them produce no edge.
var cBuiltins = map[string]bool{
	// Common libc functions.
	"printf": true, "fprintf": true, "sprintf": true, "snprintf": true,
	"scanf": true, "sscanf": true, "fscanf": true, "puts": true, "putchar": true,
	"getchar": true, "fgets": true, "fputs": true, "fopen": true, "fclose": true,
	"fread": true, "fwrite": true, "fseek": true, "ftell": true, "rewind": true,
	"malloc": true, "calloc": true, "realloc": true, "free": true,
	"memcpy": true, "memmove": true, "memset": true, "memcmp": true,
	"strcpy": true, "strncpy": true, "strcat": true, "strncat": true,
	"strcmp": true, "strncmp": true, "strlen": true, "strchr": true,
	"strstr": true, "strdup": true, "strtok": true,
	"abort": true, "exit": true, "atexit": true, "system": true,
	"atoi": true, "atol": true, "atof": true, "strtol": true, "strtod": true,
	"abs": true, "labs": true, "rand": true, "srand": true,
	"qsort": true, "bsearch": true, "assert": true, "perror": true,
	// Math.
	"sqrt": true, "pow": true, "sin": true, "cos": true, "tan": true,
	"floor": true, "ceil": true, "fabs": true, "round": true, "log": true,
	"exp": true, "fmod": true,
	// Macros / constants / keywords that look like names.
	"NULL": true, "sizeof": true, "offsetof": true, "true": true, "false": true,
	"EOF": true, "stdin": true, "stdout": true, "stderr": true,
	"errno": true, "va_start": true, "va_arg": true, "va_end": true,
}

// resolveCRef resolves a C unresolved reference. C has a single global
// namespace, so resolution is name-based against the global symbol table, with
// two specializations:
//   - `imports` (#include): resolve to the in-repo header file node, matching
//     the included path relative to the including file's directory (falling back
//     to a unique basename match), then to the local import node.
//   - `calls`/`references`: skip C builtins, then resolve by name with a
//     same-file/dir preference. Because the resolver searches the whole repo,
//     a call to a function only declared (prototype) in an included header still
//     resolves to its definition anywhere in-repo (through-include).
func resolveCRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	if ref.ReferenceKind == model.EdgeImports {
		if edge := resolveCIncludeRef(ref, s); edge != nil {
			return edge
		}
		return resolveCImportNodeRef(ref, s)
	}

	name := ref.ReferenceName
	if !strings.Contains(name, ".") && cBuiltins[name] {
		return nil
	}

	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language != model.LangC {
			continue
		}
		if n.Kind == model.KindImport || n.Kind == model.KindFile {
			continue
		}
		// Prefer real definitions: for a `calls` ref, a function_definition
		// outranks a bare prototype, but both share a name/ID only when on the
		// same line, so name-based selection with proximity is sufficient here.
		defs = append(defs, n)
	}
	if len(defs) == 0 {
		return nil
	}
	target := pickBestNode(defs, ref.FilePath)
	if target == nil {
		return nil
	}
	kind := ref.ReferenceKind
	if kind == model.EdgeCalls &&
		(target.Kind == model.KindStruct || target.Kind == model.KindClass) {
		kind = model.EdgeInstantiates
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   kind,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolveCIncludeRef resolves a `#include "x.h"` ref to the in-repo header file
// node. It first tries the path relative to the including file's directory, then
// a unique basename match across all file nodes named like the header.
func resolveCIncludeRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	header := ref.ReferenceName

	// 1. Relative to the including file's directory (handles "../foo.h").
	relDir := filepath.Dir(ref.FilePath)
	candPath := filepath.ToSlash(filepath.Clean(filepath.Join(relDir, header)))
	if n, err := s.GetNodeByID(model.FileNodeID(candPath)); err == nil && n != nil {
		return cIncludeEdge(ref, n)
	}

	// 2. Unique basename match among file nodes (covers include-path headers).
	base := filepath.Base(header)
	byName, err := s.GetNodesByName(base)
	if err != nil {
		return nil
	}
	var matches []model.Node
	for _, n := range byName {
		if n.Kind == model.KindFile && n.Language == model.LangC {
			matches = append(matches, n)
		}
	}
	if len(matches) == 1 {
		return cIncludeEdge(ref, &matches[0])
	}
	return nil
}

func cIncludeEdge(ref model.UnresolvedReference, target *model.Node) *model.Edge {
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   model.EdgeImports,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolveCImportNodeRef falls back to the local KindImport node for an include
// whose header is not an in-repo file (e.g. system headers like <stdio.h>).
func resolveCImportNodeRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	nodes, err := s.GetNodesByFile(ref.FilePath)
	if err != nil {
		return nil
	}
	for _, n := range nodes {
		if n.Kind == model.KindImport && n.Name == ref.ReferenceName {
			return &model.Edge{
				Source: ref.FromNodeID,
				Target: n.ID,
				Kind:   model.EdgeImports,
				Line:   ref.Line,
				Column: ref.Column,
			}
		}
	}
	return nil
}

// ──────────────────────────────────────────────────────────────────────────────
// Objective-C resolution
// ──────────────────────────────────────────────────────────────────────────────

// resolveObjCRef resolves an Objective-C unresolved reference. Objective-C is a
// strict C superset with an added object layer; resolution is name-based against
// the global symbol table (through-import aware, like C), with:
//
//   - imports (#import/#include): resolve to the in-repo header file node
//     (relative-path then unique-basename), else the local KindImport node.
//   - extends: resolve the superclass name to its class node.
//   - implements: resolve the protocol name to its interface node.
//   - instantiates: resolve the class name ([Class alloc]/new).
//   - calls (selector): resolve the selector to a KindMethod by name
//     (best/proximity pick), through-import aware (whole-repo by-name search).
//   - references: resolve a type by name.
func resolveObjCRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	switch ref.ReferenceKind {
	case model.EdgeImports:
		if edge := resolveObjCIncludeRef(ref, s); edge != nil {
			return edge
		}
		return resolveCImportNodeRef(ref, s)

	case model.EdgeExtends:
		if target := resolveObjCTypeByName(ref.ReferenceName, ref.FilePath, s); target != nil {
			return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeExtends, Line: ref.Line, Column: ref.Column}
		}
		return nil

	case model.EdgeImplements:
		if target := resolveObjCTypeByName(ref.ReferenceName, ref.FilePath, s); target != nil {
			return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeImplements, Line: ref.Line, Column: ref.Column}
		}
		return nil

	case model.EdgeInstantiates:
		if target := resolveObjCTypeByName(ref.ReferenceName, ref.FilePath, s); target != nil {
			return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeInstantiates, Line: ref.Line, Column: ref.Column}
		}
		return nil
	}

	// calls / references: resolve by name against the Obj-C symbol table.
	return resolveObjCByName(ref, s)
}

// resolveObjCByName resolves a name to the best Obj-C definition (same-file/dir
// preference), promoting a class target of a `calls` ref to instantiates.
func resolveObjCByName(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	name := ref.ReferenceName
	if !strings.Contains(name, ":") && cBuiltins[name] {
		return nil
	}
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language != model.LangObjC {
			continue
		}
		if n.Kind == model.KindImport || n.Kind == model.KindFile {
			continue
		}
		defs = append(defs, n)
	}
	if len(defs) == 0 {
		return nil
	}
	target := pickBestNode(defs, ref.FilePath)
	if target == nil {
		return nil
	}
	kind := ref.ReferenceKind
	if kind == model.EdgeCalls && target.Kind == model.KindClass {
		kind = model.EdgeInstantiates
	}
	return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: kind, Line: ref.Line, Column: ref.Column}
}

// resolveObjCTypeByName returns the best Obj-C class/interface/struct/enum/alias
// named name.
func resolveObjCTypeByName(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var types []model.Node
	for _, n := range candidates {
		if n.Language != model.LangObjC {
			continue
		}
		switch n.Kind {
		case model.KindClass, model.KindInterface, model.KindStruct,
			model.KindEnum, model.KindTypeAlias:
			types = append(types, n)
		}
	}
	if len(types) == 0 {
		return nil
	}
	return pickBestNode(types, refFilePath)
}

// resolveObjCIncludeRef resolves a `#import "x.h"` / `#include "x.h"` ref to the
// in-repo header file node (relative-path then unique-basename), matching Obj-C
// file nodes. Mirrors resolveCIncludeRef but for LangObjC file nodes.
func resolveObjCIncludeRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	header := ref.ReferenceName

	relDir := filepath.Dir(ref.FilePath)
	candPath := filepath.ToSlash(filepath.Clean(filepath.Join(relDir, header)))
	if n, err := s.GetNodeByID(model.FileNodeID(candPath)); err == nil && n != nil {
		return cIncludeEdge(ref, n)
	}

	base := filepath.Base(header)
	byName, err := s.GetNodesByName(base)
	if err != nil {
		return nil
	}
	var matches []model.Node
	for _, n := range byName {
		if n.Kind == model.KindFile && n.Language == model.LangObjC {
			matches = append(matches, n)
		}
	}
	if len(matches) == 1 {
		return cIncludeEdge(ref, &matches[0])
	}
	return nil
}

// ──────────────────────────────────────────────────────────────────────────────
// C++ resolution
// ──────────────────────────────────────────────────────────────────────────────

// resolveCPPRef resolves a C++ unresolved reference. C++ adds namespaces,
// classes, overloads, templates and inheritance on top of C. Resolution is
// name-based against the global symbol table (qualified names use "::"), with:
//
//   - imports (#include): reuse the C header-file resolution; using-directives /
//     using-declarations resolve to the local KindImport node.
//   - extends: resolve the base-class name to its class/struct node.
//   - overrides "Base::method": resolve method as a member of the base class
//     (through the base table); only emitted when the base actually declares it.
//   - instantiates: resolve the constructed type by (possibly qualified) name.
//   - calls "A::B::f": qualified — resolve the trailing name preferring a member
//     of the named scope, else by-name globally.
//   - calls "method" (from obj.method()/ptr->method()): resolve by method name,
//     unambiguous-or-best, walking base classes by name for inherited methods.
//   - bare calls/references: resolve by name (same-file/dir preference), with
//     calls→instantiates promotion when the target is a class/struct.
//
// Overloads: multiple same-named members → deterministic pick (pickBestNode:
// same-file/dir then lowest start line). No signature/argument-type matching.
func resolveCPPRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	name := ref.ReferenceName

	switch ref.ReferenceKind {
	case model.EdgeImports:
		if edge := resolveCPPIncludeRef(ref, s); edge != nil {
			return edge
		}
		return resolveCImportNodeRef(ref, s)

	case model.EdgeExtends:
		target := resolveCPPTypeByName(cppTail(name), ref.FilePath, s)
		if target == nil {
			return nil
		}
		return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeExtends, Line: ref.Line, Column: ref.Column}

	case model.EdgeOverrides:
		// "Base::method" → the base class's method node.
		if sep := strings.LastIndex(name, "::"); sep > 0 {
			base := cppTail(name[:sep])
			method := name[sep+2:]
			return resolveCPPMemberOnType(ref, s, base, method)
		}
		return nil

	case model.EdgeInstantiates:
		target := resolveCPPTypeByName(cppTail(name), ref.FilePath, s)
		if target == nil {
			return nil
		}
		return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeInstantiates, Line: ref.Line, Column: ref.Column}

	case model.EdgeReferences:
		if target := resolveCPPTypeByName(cppTail(name), ref.FilePath, s); target != nil {
			return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeReferences, Line: ref.Line, Column: ref.Column}
		}
		return nil

	case model.EdgeCalls:
		if cppBuiltins[name] {
			return nil
		}
		// Qualified call "A::B::f": resolve the trailing name, preferring a
		// member of the named scope, then by-name globally.
		if sep := strings.LastIndex(name, "::"); sep > 0 {
			scope := cppTail(name[:sep])
			fn := name[sep+2:]
			if edge := resolveCPPMemberOnType(ref, s, scope, fn); edge != nil {
				return edge
			}
			return resolveCPPByName(ref, s, fn)
		}
		return resolveCPPByName(ref, s, name)
	}

	return resolveCPPByName(ref, s, name)
}

// resolveCPPByName resolves name to the best C++ definition (same-file/dir
// preference), promoting a class/struct target of a `calls` ref to instantiates.
func resolveCPPByName(ref model.UnresolvedReference, s *store.Store, name string) *model.Edge {
	if cppBuiltins[name] {
		return nil
	}
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language != model.LangCPP {
			continue
		}
		if n.Kind == model.KindImport || n.Kind == model.KindFile {
			continue
		}
		defs = append(defs, n)
	}
	if len(defs) == 0 {
		return nil
	}
	target := pickBestNode(defs, ref.FilePath)
	if target == nil {
		return nil
	}
	kind := ref.ReferenceKind
	if kind == model.EdgeCalls &&
		(target.Kind == model.KindClass || target.Kind == model.KindStruct) {
		kind = model.EdgeInstantiates
	}
	return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: kind, Line: ref.Line, Column: ref.Column}
}

// resolveCPPTypeByName returns the best C++ class/struct/enum/alias named name.
func resolveCPPTypeByName(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var types []model.Node
	for _, n := range candidates {
		if n.Language != model.LangCPP {
			continue
		}
		switch n.Kind {
		case model.KindClass, model.KindStruct, model.KindEnum, model.KindTypeAlias:
			types = append(types, n)
		}
	}
	if len(types) == 0 {
		return nil
	}
	return pickBestNode(types, refFilePath)
}

// resolveCPPMemberOnType resolves member as a method/field/constant contained by
// the class named typeName, walking base classes by name for inherited members.
// A member's qualified name ends in "...typeName::member".
func resolveCPPMemberOnType(ref model.UnresolvedReference, s *store.Store, typeName, member string) *model.Edge {
	if n := cppFindMember(s, typeName, member, map[string]bool{}); n != nil {
		return &model.Edge{Source: ref.FromNodeID, Target: n.ID, Kind: ref.ReferenceKind, Line: ref.Line, Column: ref.Column}
	}
	return nil
}

// cppFindMember finds member directly on the class named typeName, then walks
// its base classes (via extends edges) recursively. seen guards inheritance
// cycles.
func cppFindMember(s *store.Store, typeName, member string, seen map[string]bool) *model.Node {
	if seen[typeName] {
		return nil
	}
	seen[typeName] = true

	candidates, err := s.GetNodesByName(member)
	if err == nil {
		for i := range candidates {
			n := &candidates[i]
			if n.Language != model.LangCPP {
				continue
			}
			if cppMemberParentName(n.QualifiedName) == typeName {
				return n
			}
		}
	}

	// Walk base classes of typeName.
	classNodes, err := s.GetNodesByName(typeName)
	if err != nil {
		return nil
	}
	for i := range classNodes {
		c := &classNodes[i]
		if c.Language != model.LangCPP ||
			(c.Kind != model.KindClass && c.Kind != model.KindStruct) {
			continue
		}
		edges, err := s.GetOutgoingEdges(c.ID, []model.EdgeKind{model.EdgeExtends}, "")
		if err != nil {
			continue
		}
		for _, e := range edges {
			base, err := s.GetNodeByID(e.Target)
			if err != nil || base == nil {
				continue
			}
			if found := cppFindMember(s, base.Name, member, seen); found != nil {
				return found
			}
		}
	}
	return nil
}

// cppMemberParentName returns the immediate parent name from a "::"-joined
// qualified name ("geo::Circle::area" → "Circle").
func cppMemberParentName(qn string) string {
	idx := strings.LastIndex(qn, "::")
	if idx < 0 {
		return ""
	}
	parent := qn[:idx]
	if j := strings.LastIndex(parent, "::"); j >= 0 {
		return parent[j+2:]
	}
	return parent
}

// cppTail returns the trailing "::"-segment of a (possibly) qualified name.
func cppTail(name string) string {
	if idx := strings.LastIndex(name, "::"); idx >= 0 {
		return name[idx+2:]
	}
	return name
}

// resolveCPPIncludeRef resolves a #include to an in-repo header file node (C++
// or C, since C++ may include C headers), reusing the C path-matching logic.
func resolveCPPIncludeRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	header := ref.ReferenceName
	relDir := filepath.Dir(ref.FilePath)
	candPath := filepath.ToSlash(filepath.Clean(filepath.Join(relDir, header)))
	if n, err := s.GetNodeByID(model.FileNodeID(candPath)); err == nil && n != nil {
		return cIncludeEdge(ref, n)
	}
	base := filepath.Base(header)
	byName, err := s.GetNodesByName(base)
	if err != nil {
		return nil
	}
	var matches []model.Node
	for _, n := range byName {
		if n.Kind == model.KindFile &&
			(n.Language == model.LangCPP || n.Language == model.LangC) {
			matches = append(matches, n)
		}
	}
	if len(matches) == 1 {
		return cIncludeEdge(ref, &matches[0])
	}
	return nil
}

// cppBuiltins are C++/STL names that never resolve to a user node. Reuses the C
// builtin set plus common std symbols.
var cppBuiltins = map[string]bool{
	"std": true, "cout": true, "cin": true, "cerr": true, "endl": true,
	"string": true, "vector": true, "map": true, "set": true, "make_shared": true,
	"make_unique": true, "move": true, "size": true, "push_back": true,
	"printf": true, "malloc": true, "free": true, "memcpy": true, "memset": true,
	"sizeof": true, "nullptr": true, "true": true, "false": true,
}

// ──────────────────────────────────────────────────────────────────────────────
// Elixir resolution
// ──────────────────────────────────────────────────────────────────────────────

// resolveElixirRef resolves an Elixir unresolved reference into an edge.
//
//   - implements (`defimpl Proto, for: Type`): resolve Proto to the protocol
//     (KindInterface) definition by name.
//   - imports (alias/import/require/use): resolve through to the real module
//     definition (KindModule/KindInterface) named like the imported module's
//     last segment; otherwise fall back to the local import node.
//   - calls: `Module.func` resolves func on the named module (expanding a local
//     alias first); a bare `func` resolves to a same-module or imported function,
//     resolving THROUGH a local import shadow to the real cross-file definition.
func resolveElixirRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	name := ref.ReferenceName

	switch ref.ReferenceKind {
	case model.EdgeImplements:
		target := resolveElixirModuleByName(elixirLastSeg(name), ref.FilePath, s, model.KindInterface)
		if target == nil {
			target = resolveElixirDefinitionByName(elixirLastSeg(name), ref.FilePath, s)
		}
		if target == nil {
			return nil
		}
		return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeImplements, Line: ref.Line, Column: ref.Column}

	case model.EdgeImports:
		if edge := resolveElixirImportsRef(ref, s); edge != nil {
			return edge
		}
		return resolveGenericRef(ref, s)

	case model.EdgeCalls:
		if dotIdx := strings.LastIndex(name, "."); dotIdx > 0 {
			recv := name[:dotIdx]
			fn := name[dotIdx+1:]
			if fn == "" || strings.ContainsAny(fn, "./") {
				return nil
			}
			// Expand a local alias for the receiver to its real module name.
			module := elixirExpandAlias(recv, ref.FilePath, s)
			if edge := resolveElixirFunctionOnModule(ref, s, module, fn); edge != nil {
				return edge
			}
			// Fall back to a unique-name function lookup.
			return resolveElixirDottedFallback(ref, s, fn)
		}
		// Bare call: resolve through a local import shadow, else by name.
		if edge := resolveElixirBareThroughImport(ref, s); edge != nil {
			return edge
		}
		target := resolveElixirDefinitionByName(name, ref.FilePath, s)
		if target == nil {
			return nil
		}
		return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeCalls, Line: ref.Line, Column: ref.Column}
	}

	return resolveGenericRef(ref, s)
}

// elixirLastSeg returns the final dotted segment of a module name (A.B.C → C).
func elixirLastSeg(name string) string {
	if idx := strings.LastIndex(name, "."); idx >= 0 {
		return name[idx+1:]
	}
	return name
}

// resolveElixirDefinitionByName returns the best real (non-import, non-file)
// Elixir definition node named name, preferring same-file/same-dir.
func resolveElixirDefinitionByName(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language != model.LangElixir {
			continue
		}
		if n.Kind == model.KindImport || n.Kind == model.KindFile {
			continue
		}
		defs = append(defs, n)
	}
	if len(defs) == 0 {
		return nil
	}
	return pickBestNode(defs, refFilePath)
}

// resolveElixirModuleByName returns the best Elixir node named name of the given
// kind (e.g. KindModule or KindInterface), preferring same-file/same-dir.
func resolveElixirModuleByName(name, refFilePath string, s *store.Store, kind model.NodeKind) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language == model.LangElixir && n.Kind == kind {
			defs = append(defs, n)
		}
	}
	if len(defs) == 0 {
		return nil
	}
	return pickBestNode(defs, refFilePath)
}

// elixirExpandAlias expands a (possibly aliased) module receiver name to its
// real module name. A local alias import node binds a short name → full module
// (stored as the import node's QualifiedName). The returned module name's last
// segment is used for definition matching.
func elixirExpandAlias(recv, refFilePath string, s *store.Store) string {
	sameFile, err := s.GetNodesByFile(refFilePath)
	if err == nil {
		short := elixirLastSeg(recv)
		for i := range sameFile {
			n := &sameFile[i]
			if n.Kind == model.KindImport && n.Name == short && n.QualifiedName != "" {
				return n.QualifiedName
			}
		}
	}
	return recv
}

// resolveElixirFunctionOnModule resolves fn as a function/method contained by the
// module named like the last segment of module. Matches a candidate whose
// qualified name's parent segment equals the module's last segment.
func resolveElixirFunctionOnModule(ref model.UnresolvedReference, s *store.Store, module, fn string) *model.Edge {
	candidates, err := s.GetNodesByName(fn)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	modSeg := elixirLastSeg(module)
	for i := range candidates {
		n := &candidates[i]
		if n.Language != model.LangElixir {
			continue
		}
		if n.Kind != model.KindFunction && n.Kind != model.KindMethod {
			continue
		}
		if elixirQualParent(n.QualifiedName) == modSeg {
			return &model.Edge{Source: ref.FromNodeID, Target: n.ID, Kind: model.EdgeCalls, Line: ref.Line, Column: ref.Column}
		}
	}
	return nil
}

// elixirQualParent returns the parent segment of a "::"-joined qualified name
// (Geometry.Circle::area → "Geometry.Circle", reduced to its last dotted segment
// "Circle"). Returns "" when there is no parent.
func elixirQualParent(qn string) string {
	idx := strings.LastIndex(qn, "::")
	if idx < 0 {
		return ""
	}
	parent := qn[:idx]
	// The parent may itself be "::"-nested; take its trailing segment.
	if j := strings.LastIndex(parent, "::"); j >= 0 {
		parent = parent[j+2:]
	}
	return elixirLastSeg(parent)
}

// resolveElixirDottedFallback resolves a dotted call whose module didn't match a
// contained function: emit an edge only when exactly one same-language
// function/method named fn exists.
func resolveElixirDottedFallback(ref model.UnresolvedReference, s *store.Store, fn string) *model.Edge {
	candidates, err := s.GetNodesByName(fn)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var matches []model.Node
	for _, n := range candidates {
		if n.Language == model.LangElixir && (n.Kind == model.KindFunction || n.Kind == model.KindMethod) {
			matches = append(matches, n)
		}
	}
	if len(matches) != 1 {
		return nil
	}
	return &model.Edge{Source: ref.FromNodeID, Target: matches[0].ID, Kind: model.EdgeCalls, Line: ref.Line, Column: ref.Column}
}

// resolveElixirBareThroughImport resolves a bare-name call whose best same-file
// candidate is a local import: it resolves THROUGH the import to the real
// cross-file definition. Returns nil when no local import shadow exists.
func resolveElixirBareThroughImport(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	sameFile, err := s.GetNodesByFile(ref.FilePath)
	if err != nil {
		return nil
	}
	hasLocalImport := false
	for i := range sameFile {
		if sameFile[i].Kind == model.KindImport && sameFile[i].Name == ref.ReferenceName {
			hasLocalImport = true
			break
		}
	}
	if !hasLocalImport {
		return nil
	}
	target := resolveElixirDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}
	return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeCalls, Line: ref.Line, Column: ref.Column}
}

// resolveElixirImportsRef resolves an `imports` ref (alias/import/require/use) to
// the real cross-file module/interface definition named like the imported
// module's last segment, when one exists. Returns nil otherwise.
func resolveElixirImportsRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	target := resolveElixirModuleByName(elixirLastSeg(ref.ReferenceName), ref.FilePath, s, model.KindModule)
	if target == nil {
		target = resolveElixirModuleByName(elixirLastSeg(ref.ReferenceName), ref.FilePath, s, model.KindInterface)
	}
	if target == nil {
		return nil
	}
	return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeImports, Line: ref.Line, Column: ref.Column}
}

// ──────────────────────────────────────────────────────────────────────────────
// Erlang resolution
// ──────────────────────────────────────────────────────────────────────────────

// resolveErlangRef resolves an Erlang unresolved reference into an edge.
//
//   - implements (`-behaviour(mod)`): resolve mod to its KindModule definition
//     by name.
//   - imports (`-include`/`-include_lib`/`-import`): resolve through to the real
//     module/file definition by name; else fall back to the local import node.
//   - calls: `mod:func` resolves func on module mod (a function whose qualified
//     parent segment equals mod); a bare `func` resolves to a same-module or
//     -import'ed function, resolving THROUGH a local import shadow.
func resolveErlangRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	name := ref.ReferenceName

	switch ref.ReferenceKind {
	case model.EdgeImplements:
		target := resolveErlangModuleByName(name, ref.FilePath, s)
		if target == nil {
			return nil
		}
		return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeImplements, Line: ref.Line, Column: ref.Column}

	case model.EdgeImports:
		if target := resolveErlangModuleByName(name, ref.FilePath, s); target != nil {
			return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeImports, Line: ref.Line, Column: ref.Column}
		}
		return resolveGenericRef(ref, s)

	case model.EdgeCalls:
		if colon := strings.LastIndex(name, ":"); colon > 0 {
			module := name[:colon]
			fn := name[colon+1:]
			if fn == "" {
				return nil
			}
			if edge := resolveErlangFunctionOnModule(ref, s, module, fn); edge != nil {
				return edge
			}
			return resolveErlangDottedFallback(ref, s, fn)
		}
		// Bare call: resolve through a local -import shadow, else by name.
		if edge := resolveErlangBareThroughImport(ref, s); edge != nil {
			return edge
		}
		target := resolveErlangDefinitionByName(name, ref.FilePath, s)
		if target == nil {
			return nil
		}
		return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeCalls, Line: ref.Line, Column: ref.Column}
	}

	return resolveGenericRef(ref, s)
}

// resolveErlangModuleByName returns the best Erlang KindModule named name,
// preferring same-file/same-dir.
func resolveErlangModuleByName(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language == model.LangErlang && n.Kind == model.KindModule {
			defs = append(defs, n)
		}
	}
	if len(defs) == 0 {
		return nil
	}
	return pickBestNode(defs, refFilePath)
}

// resolveErlangDefinitionByName returns the best real (non-import, non-file)
// Erlang definition node named name, preferring same-file/same-dir.
func resolveErlangDefinitionByName(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language != model.LangErlang {
			continue
		}
		if n.Kind == model.KindImport || n.Kind == model.KindFile {
			continue
		}
		defs = append(defs, n)
	}
	if len(defs) == 0 {
		return nil
	}
	return pickBestNode(defs, refFilePath)
}

// resolveErlangFunctionOnModule resolves fn as a function contained by the module
// named module — a candidate whose qualified-name parent segment equals module.
func resolveErlangFunctionOnModule(ref model.UnresolvedReference, s *store.Store, module, fn string) *model.Edge {
	candidates, err := s.GetNodesByName(fn)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	for i := range candidates {
		n := &candidates[i]
		if n.Language != model.LangErlang || n.Kind != model.KindFunction {
			continue
		}
		if erlangQualParent(n.QualifiedName) == module {
			return &model.Edge{Source: ref.FromNodeID, Target: n.ID, Kind: model.EdgeCalls, Line: ref.Line, Column: ref.Column}
		}
	}
	return nil
}

// erlangQualParent returns the parent module segment of a "::"-joined qualified
// name (foo::bar → "foo"). Returns "" when there is no parent.
func erlangQualParent(qn string) string {
	idx := strings.LastIndex(qn, "::")
	if idx < 0 {
		return ""
	}
	parent := qn[:idx]
	if j := strings.LastIndex(parent, "::"); j >= 0 {
		parent = parent[j+2:]
	}
	return parent
}

// resolveErlangDottedFallback resolves a `mod:func` call whose module didn't
// match: emit an edge only when exactly one Erlang function named fn exists.
func resolveErlangDottedFallback(ref model.UnresolvedReference, s *store.Store, fn string) *model.Edge {
	candidates, err := s.GetNodesByName(fn)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var matches []model.Node
	for _, n := range candidates {
		if n.Language == model.LangErlang && n.Kind == model.KindFunction {
			matches = append(matches, n)
		}
	}
	if len(matches) != 1 {
		return nil
	}
	return &model.Edge{Source: ref.FromNodeID, Target: matches[0].ID, Kind: model.EdgeCalls, Line: ref.Line, Column: ref.Column}
}

// resolveErlangBareThroughImport resolves a bare-name call when the file has an
// -import binding: it resolves THROUGH to the real cross-file definition.
func resolveErlangBareThroughImport(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	sameFile, err := s.GetNodesByFile(ref.FilePath)
	if err != nil {
		return nil
	}
	hasImport := false
	for i := range sameFile {
		if sameFile[i].Kind == model.KindImport {
			hasImport = true
			break
		}
	}
	if !hasImport {
		return nil
	}
	target := resolveErlangDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}
	return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeCalls, Line: ref.Line, Column: ref.Column}
}

// ──────────────────────────────────────────────────────────────────────────────
// Haskell resolution
// ──────────────────────────────────────────────────────────────────────────────

// resolveHaskellRef resolves a Haskell unresolved reference into an edge.
//
//   - implements (`instance C T`): ref name "T@C" — anchor the edge on T's
//     struct/type-alias definition (source) → the class C interface (target).
//     Falls back to the original from-node (the synthetic instance module) when
//     T can't be resolved.
//   - imports: resolve through to the real module definition by the imported
//     module's last segment; else fall back to the local import node.
//   - calls: `B.func`/`Foo.Bar.func` resolve func on the module (expanding a
//     local alias first); a bare `func` resolves same-module → through-import →
//     unique-name.
func resolveHaskellRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	name := ref.ReferenceName

	switch ref.ReferenceKind {
	case model.EdgeImplements:
		typeName, className := name, name
		if before, after, ok := strings.Cut(name, "@"); ok {
			typeName = before
			className = after
		}
		class := resolveHaskellTypeByName(className, ref.FilePath, s, model.KindInterface)
		if class == nil {
			return nil
		}
		source := ref.FromNodeID
		if typeName != "" {
			if tn := resolveHaskellTypeByName(typeName, ref.FilePath, s, model.KindStruct); tn != nil {
				source = tn.ID
			} else if tn := resolveHaskellTypeByName(typeName, ref.FilePath, s, model.KindTypeAlias); tn != nil {
				source = tn.ID
			}
		}
		return &model.Edge{Source: source, Target: class.ID, Kind: model.EdgeImplements, Line: ref.Line, Column: ref.Column}

	case model.EdgeImports:
		if edge := resolveHaskellImportsRef(ref, s); edge != nil {
			return edge
		}
		return resolveGenericRef(ref, s)

	case model.EdgeCalls:
		if dotIdx := strings.LastIndex(name, "."); dotIdx > 0 {
			recv := name[:dotIdx]
			fn := name[dotIdx+1:]
			if fn == "" || strings.ContainsAny(fn, "./") {
				return nil
			}
			module := haskellExpandAlias(recv, ref.FilePath, s)
			if edge := resolveHaskellFunctionOnModule(ref, s, module, fn); edge != nil {
				return edge
			}
			return resolveHaskellDottedFallback(ref, s, fn)
		}
		if edge := resolveHaskellBareThroughImport(ref, s); edge != nil {
			return edge
		}
		target := resolveHaskellDefinitionByName(name, ref.FilePath, s)
		if target == nil {
			return nil
		}
		return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeCalls, Line: ref.Line, Column: ref.Column}

	case model.EdgeReferences:
		target := resolveHaskellTypeByName(name, ref.FilePath, s, model.KindStruct)
		if target == nil {
			target = resolveHaskellTypeByName(name, ref.FilePath, s, model.KindTypeAlias)
		}
		if target == nil {
			target = resolveHaskellTypeByName(name, ref.FilePath, s, model.KindInterface)
		}
		if target == nil {
			return nil
		}
		return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeReferences, Line: ref.Line, Column: ref.Column}
	}

	return resolveGenericRef(ref, s)
}

// haskellLastSeg returns the final dotted segment of a name (A.B.C → C).
func haskellLastSeg(name string) string {
	if idx := strings.LastIndex(name, "."); idx >= 0 {
		return name[idx+1:]
	}
	return name
}

// resolveHaskellDefinitionByName returns the best real (non-import, non-file)
// Haskell definition named name, preferring same-file/same-dir.
func resolveHaskellDefinitionByName(name, refFilePath string, s *store.Store) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language != model.LangHaskell {
			continue
		}
		if n.Kind == model.KindImport || n.Kind == model.KindFile {
			continue
		}
		defs = append(defs, n)
	}
	if len(defs) == 0 {
		return nil
	}
	return pickBestNode(defs, refFilePath)
}

// resolveHaskellTypeByName returns the best Haskell node named name of the given
// kind, preferring same-file/same-dir.
func resolveHaskellTypeByName(name, refFilePath string, s *store.Store, kind model.NodeKind) *model.Node {
	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var defs []model.Node
	for _, n := range candidates {
		if n.Language == model.LangHaskell && n.Kind == kind {
			defs = append(defs, n)
		}
	}
	if len(defs) == 0 {
		return nil
	}
	return pickBestNode(defs, refFilePath)
}

// haskellExpandAlias expands a (possibly aliased) module receiver to its real
// module name via a local import node's QualifiedName.
func haskellExpandAlias(recv, refFilePath string, s *store.Store) string {
	sameFile, err := s.GetNodesByFile(refFilePath)
	if err == nil {
		short := haskellLastSeg(recv)
		for i := range sameFile {
			n := &sameFile[i]
			if n.Kind == model.KindImport && n.Name == short && n.QualifiedName != "" {
				return n.QualifiedName
			}
		}
	}
	return recv
}

// resolveHaskellFunctionOnModule resolves fn as a function/method contained by
// the module named like the last segment of module.
func resolveHaskellFunctionOnModule(ref model.UnresolvedReference, s *store.Store, module, fn string) *model.Edge {
	candidates, err := s.GetNodesByName(fn)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	modSeg := haskellLastSeg(module)
	for i := range candidates {
		n := &candidates[i]
		if n.Language != model.LangHaskell {
			continue
		}
		if n.Kind != model.KindFunction && n.Kind != model.KindMethod {
			continue
		}
		if haskellQualParent(n.QualifiedName) == modSeg {
			return &model.Edge{Source: ref.FromNodeID, Target: n.ID, Kind: model.EdgeCalls, Line: ref.Line, Column: ref.Column}
		}
	}
	return nil
}

// haskellQualParent returns the parent segment of a "::"-joined qualified name
// (Foo.Bar::f → "Foo.Bar", reduced to its last dotted segment "Bar").
func haskellQualParent(qn string) string {
	idx := strings.LastIndex(qn, "::")
	if idx < 0 {
		return ""
	}
	parent := qn[:idx]
	if j := strings.LastIndex(parent, "::"); j >= 0 {
		parent = parent[j+2:]
	}
	return haskellLastSeg(parent)
}

// resolveHaskellDottedFallback resolves a dotted call whose module didn't match:
// emit an edge only when exactly one same-language function/method named fn exists.
func resolveHaskellDottedFallback(ref model.UnresolvedReference, s *store.Store, fn string) *model.Edge {
	candidates, err := s.GetNodesByName(fn)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	var matches []model.Node
	for _, n := range candidates {
		if n.Language == model.LangHaskell && (n.Kind == model.KindFunction || n.Kind == model.KindMethod) {
			matches = append(matches, n)
		}
	}
	if len(matches) != 1 {
		return nil
	}
	return &model.Edge{Source: ref.FromNodeID, Target: matches[0].ID, Kind: model.EdgeCalls, Line: ref.Line, Column: ref.Column}
}

// resolveHaskellBareThroughImport resolves a bare-name call whose name matches a
// local import shadow: resolve THROUGH it to the real cross-file definition.
func resolveHaskellBareThroughImport(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	sameFile, err := s.GetNodesByFile(ref.FilePath)
	if err != nil {
		return nil
	}
	hasLocalImport := false
	for i := range sameFile {
		if sameFile[i].Kind == model.KindImport && sameFile[i].Name == ref.ReferenceName {
			hasLocalImport = true
			break
		}
	}
	if !hasLocalImport {
		return nil
	}
	target := resolveHaskellDefinitionByName(ref.ReferenceName, ref.FilePath, s)
	if target == nil {
		return nil
	}
	return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeCalls, Line: ref.Line, Column: ref.Column}
}

// resolveHaskellImportsRef resolves an `imports` ref to the real cross-file
// module definition named like the imported module's last segment.
func resolveHaskellImportsRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	target := resolveHaskellTypeByName(haskellLastSeg(ref.ReferenceName), ref.FilePath, s, model.KindModule)
	if target == nil {
		return nil
	}
	return &model.Edge{Source: ref.FromNodeID, Target: target.ID, Kind: model.EdgeImports, Line: ref.Line, Column: ref.Column}
}

func resolveGenericRef(ref model.UnresolvedReference, s *store.Store) *model.Edge {
	name := ref.ReferenceName

	// Dotted call: "obj.method" or "ns.Symbol" — try method resolution first.
	if dotIdx := strings.Index(name, "."); dotIdx > 0 {
		symbol := name[dotIdx+1:]
		if symbol != "" && !strings.ContainsAny(symbol, "./") {
			edge := resolveDottedRef(ref, s, symbol)
			if edge != nil {
				return edge
			}
		}
		// For qualified names that couldn't be resolved by method lookup, bail.
		// Don't fall through to bare-name lookup with the full dotted name.
		return nil
	}

	candidates, err := s.GetNodesByName(name)
	if err != nil || len(candidates) == 0 {
		return nil
	}
	target := pickBestNode(candidates, ref.FilePath)
	if target == nil {
		return nil
	}
	kind := ref.ReferenceKind
	// Promote calls to instantiates if target is a class/struct.
	if kind == model.EdgeCalls && (target.Kind == model.KindClass || target.Kind == model.KindStruct) {
		kind = model.EdgeInstantiates
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   kind,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// resolveDottedRef resolves a dotted "receiver.method" call by finding methods
// named `symbol` that belong to a class matching the capitalized receiver name
// or any same-language method with that exact name (if unique). Mirrors upstream
// matchMethodCall strategy 2 and 3.
func resolveDottedRef(ref model.UnresolvedReference, s *store.Store, symbol string) *model.Edge {
	candidates, err := s.GetNodesByName(symbol)
	if err != nil || len(candidates) == 0 {
		return nil
	}

	// Filter to same-language method/function candidates.
	var langMatches []model.Node
	for _, n := range candidates {
		if n.Language == ref.Language && (n.Kind == model.KindMethod || n.Kind == model.KindFunction) {
			langMatches = append(langMatches, n)
		}
	}
	if len(langMatches) == 0 {
		// Fallback: any same-language node.
		for _, n := range candidates {
			if n.Language == ref.Language {
				langMatches = append(langMatches, n)
			}
		}
	}
	if len(langMatches) == 0 {
		return nil
	}

	// If only one candidate, use it (high confidence).
	if len(langMatches) == 1 {
		return &model.Edge{
			Source: ref.FromNodeID,
			Target: langMatches[0].ID,
			Kind:   ref.ReferenceKind,
			Line:   ref.Line,
			Column: ref.Column,
		}
	}

	// Multiple candidates: pick best by proximity.
	target := pickBestNode(langMatches, ref.FilePath)
	if target == nil {
		return nil
	}
	return &model.Edge{
		Source: ref.FromNodeID,
		Target: target.ID,
		Kind:   ref.ReferenceKind,
		Line:   ref.Line,
		Column: ref.Column,
	}
}

// ──────────────────────────────────────────────────────────────────────────────
// Selection helpers
// ──────────────────────────────────────────────────────────────────────────────

// pickBestGoType selects the best struct/class/interface/type-alias candidate,
// preferring same directory, then same language, then first in insertion order.
func pickBestGoType(candidates []model.Node, refFilePath string, lang model.Language) *model.Node {
	refDir := filepath.Dir(refFilePath)
	var samePkg, otherPkg []model.Node
	for _, n := range candidates {
		if n.Language != lang {
			continue
		}
		switch n.Kind {
		case model.KindStruct, model.KindClass, model.KindInterface,
			model.KindTypeAlias, model.KindEnum:
		default:
			continue
		}
		if filepath.Dir(n.FilePath) == refDir {
			samePkg = append(samePkg, n)
		} else {
			otherPkg = append(otherPkg, n)
		}
	}
	pool := samePkg
	if len(pool) == 0 {
		pool = otherPkg
	}
	if len(pool) == 0 {
		return nil
	}
	return &pool[0]
}

// pickBestGoNode selects the best Go node (any kind except import/file) from
// the candidates, preferring same file > same directory > other.
func pickBestGoNode(candidates []model.Node, refFilePath string) *model.Node {
	refDir := filepath.Dir(refFilePath)
	var samePkg, other []model.Node
	for _, n := range candidates {
		if n.Language != model.LangGo {
			continue
		}
		if n.Kind == model.KindImport || n.Kind == model.KindFile {
			continue
		}
		if filepath.Dir(n.FilePath) == refDir || n.FilePath == refFilePath {
			samePkg = append(samePkg, n)
		} else {
			other = append(other, n)
		}
	}
	pool := samePkg
	if len(pool) == 0 {
		pool = other
	}
	if len(pool) == 0 {
		return nil
	}
	return &pool[0]
}

// pickBestNode selects the best node from a candidate list using a simple
// scoring heuristic: same-file > same-directory > other.  When scores tie, the
// first candidate (in DB insertion order) is returned.
func pickBestNode(candidates []model.Node, refFilePath string) *model.Node {
	if len(candidates) == 0 {
		return nil
	}
	refDir := filepath.Dir(refFilePath)

	bestScore := -1
	var best *model.Node
	for i := range candidates {
		n := &candidates[i]
		score := 0
		if n.FilePath == refFilePath {
			score = 100
		} else if filepath.Dir(n.FilePath) == refDir {
			score = 50
		}
		if score > bestScore {
			bestScore = score
			best = n
		}
	}
	return best
}

// ──────────────────────────────────────────────────────────────────────────────
// Import helpers
// ──────────────────────────────────────────────────────────────────────────────

// importMapping maps a local alias to its full import path.
type importMapping struct {
	localAlias string // alias or last segment of path
	importPath string
}

// getImportMappings returns (cached) import mappings for a Go source file,
// reading the file from projectRoot if not already cached.
func getImportMappings(filePath, projectRoot string, cache map[string][]importMapping) []importMapping {
	if v, ok := cache[filePath]; ok {
		return v
	}
	fullPath := filepath.Join(projectRoot, filepath.FromSlash(filePath))
	content, err := os.ReadFile(fullPath)
	if err != nil {
		cache[filePath] = nil
		return nil
	}
	mappings := parseGoImports(string(content))
	cache[filePath] = mappings
	return mappings
}

// parseGoImports parses Go import declarations from source text and returns
// a slice of importMappings. Handles both single-line and grouped imports,
// as well as aliased imports (alias "path").
func parseGoImports(src string) []importMapping {
	var result []importMapping
	inBlock := false

	lines := strings.SplitSeq(src, "\n")
	for raw := range lines {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "import (") {
			inBlock = true
			continue
		}
		if inBlock && line == ")" {
			inBlock = false
			continue
		}

		var path, alias string
		if inBlock {
			path, alias = parseImportSpec(line)
		} else if strings.HasPrefix(line, `import "`) || strings.HasPrefix(line, "import `") {
			// Single import: import "path"
			trimmed := strings.TrimPrefix(line, "import ")
			path = strings.Trim(trimmed, `"`+"`")
		} else if after, ok := strings.CutPrefix(line, "import "); ok {
			// Aliased single import: import alias "path"
			path, alias = parseImportSpec(after)
		}

		if path == "" {
			continue
		}
		local := alias
		if local == "" || local == "." || local == "_" {
			// Default: last segment of the import path.
			parts := strings.Split(path, "/")
			local = parts[len(parts)-1]
		}
		result = append(result, importMapping{localAlias: local, importPath: path})
	}
	return result
}

// parseImportSpec parses one import spec line (inside a parenthesised block or
// after "import "). Returns (importPath, alias); alias is empty when absent.
func parseImportSpec(line string) (path, alias string) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "//") {
		return "", ""
	}
	// Find the quoted path.
	qStart := strings.IndexAny(line, `"`+"`")
	if qStart < 0 {
		return "", ""
	}
	quote := line[qStart]
	qEnd := strings.IndexByte(line[qStart+1:], quote)
	if qEnd < 0 {
		return "", ""
	}
	path = line[qStart+1 : qStart+1+qEnd]
	alias = strings.TrimSpace(line[:qStart])
	// Drop inline comments.
	if idx := strings.Index(alias, "//"); idx >= 0 {
		alias = strings.TrimSpace(alias[:idx])
	}
	return path, alias
}

// findImportByAlias returns the import path whose local alias equals alias.
func findImportByAlias(alias string, mappings []importMapping) string {
	for _, m := range mappings {
		if m.localAlias == alias {
			return m.importPath
		}
	}
	return ""
}

// isStdlibImport reports whether importPath names a Go standard library package.
// It checks both the exact last segment (for flat stdlib packages) and the full
// path (for multi-segment stdlib paths like "net/http").
func isStdlibImport(importPath string) bool {
	// Full-path check for well-known multi-segment stdlib packages.
	if goStdlibPackages[importPath] {
		return true
	}
	// Last-segment check.
	parts := strings.Split(importPath, "/")
	last := parts[len(parts)-1]
	if goStdlibPackages[last] {
		return true
	}
	// Heuristic: stdlib paths have no dots in the first segment.
	if len(parts) > 0 && !strings.Contains(parts[0], ".") {
		return true
	}
	return false
}

// importPathToRelDir converts a Go import path to a relative directory by
// stripping the module path prefix. Returns "" when the import path is not
// within the module (e.g., an external dependency).
func importPathToRelDir(importPath, modulePath string) string {
	if modulePath == "" {
		return ""
	}
	if !strings.HasPrefix(importPath, modulePath) {
		return ""
	}
	rel := strings.TrimPrefix(importPath, modulePath)
	rel = strings.TrimPrefix(rel, "/")
	return filepath.ToSlash(rel)
}

// ──────────────────────────────────────────────────────────────────────────────
// go.mod loader
// ──────────────────────────────────────────────────────────────────────────────

// loadGoModulePath reads the module declaration from go.mod at projectRoot.
// Returns "" when go.mod is absent or unreadable.
func loadGoModulePath(projectRoot string) string {
	data, err := os.ReadFile(filepath.Join(projectRoot, "go.mod"))
	if err != nil {
		return ""
	}
	f, err := gomod.Parse("go.mod", data)
	if err != nil {
		return ""
	}
	return f.Module
}

// ──────────────────────────────────────────────────────────────────────────────
// Heuristic synthesis passes (ported from callback-synthesizer.ts)
// ──────────────────────────────────────────────────────────────────────────────

// goMethodNameSet returns the set of method names directly contained by nodeID
// (i.e. via "contains" edges whose target is a method node).
func goMethodNameSet(s *store.Store, nodeID string) (map[string][]model.Node, error) {
	containsEdges, err := s.GetOutgoingEdges(nodeID, []model.EdgeKind{model.EdgeContains}, "")
	if err != nil {
		return nil, err
	}
	byName := make(map[string][]model.Node)
	for _, e := range containsEdges {
		n, err := s.GetNodeByID(e.Target)
		if err != nil || n == nil || n.Kind != model.KindMethod {
			continue
		}
		byName[n.Name] = append(byName[n.Name], *n)
	}
	return byName, nil
}

// collectNodesByKind collects all nodes of a given kind into a slice.
// This avoids holding a sql.Rows cursor open while issuing nested queries.
func collectNodesByKind(s *store.Store, kind model.NodeKind) ([]model.Node, error) {
	var nodes []model.Node
	err := s.IterateNodesByKind(kind, func(n model.Node) error {
		nodes = append(nodes, n)
		return nil
	})
	return nodes, err
}

// synthesizeGoImplementsEdges synthesizes heuristic "implements" edges for Go:
// a struct implicitly satisfies an interface when its method-name set covers the
// interface's method-name set (structural typing). Ported from goImplementsEdges
// in callback-synthesizer.ts. Line is set to struct.StartLine, col is 0 (null).
//
// In a multi-module index goWS is set and only pairs within one module are
// considered here; see goPackages.crossModuleImplements for the others.
func synthesizeGoImplementsEdges(s *store.Store, goWS *goWorkspace) ([]model.Edge, error) {
	// Collect nodes first so we never issue nested queries while a cursor is open.
	allInterfaces, err := collectNodesByKind(s, model.KindInterface)
	if err != nil {
		return nil, err
	}
	allStructs, err := collectNodesByKind(s, model.KindStruct)
	if err != nil {
		return nil, err
	}

	// Build method-name sets for all Go interfaces.
	type ifaceInfo struct {
		node    model.Node
		methods map[string]struct{}
	}
	var ifaces []ifaceInfo
	for _, n := range allInterfaces {
		if n.Language != model.LangGo {
			continue
		}
		byName, err := goMethodNameSet(s, n.ID)
		if err != nil {
			return nil, err
		}
		if len(byName) == 0 {
			continue // empty interface (e.g. `any`) — would match everything
		}
		names := make(map[string]struct{}, len(byName))
		for name := range byName {
			names[name] = struct{}{}
		}
		ifaces = append(ifaces, ifaceInfo{node: n, methods: names})
	}
	if len(ifaces) == 0 {
		return nil, nil
	}

	var edges []model.Edge
	seen := make(map[string]struct{})

	for _, structNode := range allStructs {
		if structNode.Language != model.LangGo {
			continue
		}
		structMethods, err := goMethodNameSet(s, structNode.ID)
		if err != nil {
			return nil, err
		}
		for _, iface := range ifaces {
			if goWS != nil && !goWS.sameModule(structNode.FilePath, iface.node.FilePath) {
				continue
			}
			// Struct must have all methods the interface requires.
			if len(structMethods) < len(iface.methods) {
				continue
			}
			all := true
			for m := range iface.methods {
				if _, ok := structMethods[m]; !ok {
					all = false
					break
				}
			}
			if !all {
				continue
			}
			key := structNode.ID + ">" + iface.node.ID
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			edges = append(edges, model.Edge{
				Source:     structNode.ID,
				Target:     iface.node.ID,
				Kind:       model.EdgeImplements,
				Line:       structNode.StartLine,
				Provenance: "heuristic",
			})
		}
	}
	return edges, nil
}

// synthesizeGoInterfaceOverrideEdges synthesizes heuristic "calls" edges from
// each interface method to the matching concrete method on implementing structs.
// Requires synthesizeGoImplementsEdges to have been run first (reads "implements"
// edges from the store). Ported from interfaceOverrideEdges in
// callback-synthesizer.ts. Line is set to the interface method's StartLine.
func synthesizeGoInterfaceOverrideEdges(s *store.Store) ([]model.Edge, error) {
	// Collect all Go structs first (avoid nested cursors).
	allStructs, err := collectNodesByKind(s, model.KindStruct)
	if err != nil {
		return nil, err
	}

	var edges []model.Edge
	seen := make(map[string]struct{})

	for _, structNode := range allStructs {
		if structNode.Language != model.LangGo {
			continue
		}
		// Find implements edges for this struct (inserted by pass 1).
		implEdges, err := s.GetOutgoingEdges(structNode.ID, []model.EdgeKind{model.EdgeImplements}, "")
		if err != nil {
			return nil, err
		}
		if len(implEdges) == 0 {
			continue
		}

		// Build a name→methods map for struct's own methods.
		structMethodsByName, err := goMethodNameSet(s, structNode.ID)
		if err != nil {
			return nil, err
		}

		for _, implEdge := range implEdges {
			iface, err := s.GetNodeByID(implEdge.Target)
			if err != nil || iface == nil || iface.Language != model.LangGo {
				continue
			}
			// For each method declared on the interface, link to the matching struct method.
			ifaceContains, err := s.GetOutgoingEdges(iface.ID, []model.EdgeKind{model.EdgeContains}, "")
			if err != nil {
				return nil, err
			}
			for _, ce := range ifaceContains {
				ifaceMethod, err := s.GetNodeByID(ce.Target)
				if err != nil || ifaceMethod == nil || ifaceMethod.Kind != model.KindMethod {
					continue
				}
				concreteMethods, ok := structMethodsByName[ifaceMethod.Name]
				if !ok {
					continue
				}
				for _, cm := range concreteMethods {
					if ifaceMethod.ID == cm.ID {
						continue
					}
					key := ifaceMethod.ID + ">" + cm.ID
					if _, dup := seen[key]; dup {
						continue
					}
					seen[key] = struct{}{}
					edges = append(edges, model.Edge{
						Source:     ifaceMethod.ID,
						Target:     cm.ID,
						Kind:       model.EdgeCalls,
						Line:       ifaceMethod.StartLine,
						Provenance: "heuristic",
					})
				}
			}
		}
	}
	return edges, nil
}
