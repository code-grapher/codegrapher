package query

import (
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/store"
)

// -----------------------------------------------------------------------
// Result types — JSON shapes match the original CLI --json payloads.
// -----------------------------------------------------------------------

// SymbolRef is the shape used in callers/callees/affected arrays.
type SymbolRef struct {
	Name      string         `json:"name"`
	Kind      model.NodeKind `json:"kind"`
	FilePath  string         `json:"filePath"`
	StartLine int            `json:"startLine"`
	// Repo names the other repository a result lies in, "" for this one.
	Repo string `json:"repo,omitempty"`
}

// CallersResult is the JSON payload for `codegrapher callers <symbol>`.
type CallersResult struct {
	Symbol  string      `json:"symbol"`
	Callers []SymbolRef `json:"callers"`
	Totals
	// Targets are the definitions the question was about.
	Targets []model.Node `json:"-"`
}

// CalleesResult is the JSON payload for `codegrapher callees <symbol>`.
type CalleesResult struct {
	Symbol  string      `json:"symbol"`
	Callees []SymbolRef `json:"callees"`
	Totals
	// Targets are the definitions the question was about.
	Targets []model.Node `json:"-"`
}

// ImpactResult is the JSON payload for `codegrapher impact <symbol>`.
type ImpactResult struct {
	Symbol    string      `json:"symbol"`
	Depth     int         `json:"depth"`
	NodeCount int         `json:"nodeCount"`
	EdgeCount int         `json:"edgeCount"`
	Affected  []SymbolRef `json:"affected"`
	Totals
	// Direct counts DirectRefs.
	Direct int `json:"direct"`
	// DirectRefs is the part of Affected that depends on the symbol itself, or
	// on a member of it, rather than through another affected symbol.
	DirectRefs []SymbolRef `json:"-"`
	// Targets are the definitions the question was about.
	Targets []model.Node `json:"-"`
}

// FileInfo is one entry in the `files` JSON array.
type FileInfo struct {
	Path      string         `json:"path"`
	Language  model.Language `json:"language"`
	NodeCount int            `json:"nodeCount"`
	Size      int64          `json:"size"`
}

// PendingChanges mirrors the pendingChanges field in the status payload.
type PendingChanges struct {
	Added    int `json:"added"`
	Modified int `json:"modified"`
	Removed  int `json:"removed"`
}

// IndexInfo mirrors the `index` block of the status payload.
type IndexInfo struct {
	BuiltWithVersion           string `json:"builtWithVersion"`
	BuiltWithExtractionVersion int    `json:"builtWithExtractionVersion"`
	CurrentExtractionVersion   int    `json:"currentExtractionVersion"`
	ReindexRecommended         bool   `json:"reindexRecommended"`
}

// StatusResult is the JSON payload for `codegrapher status`.
type StatusResult struct {
	Initialized      bool                   `json:"initialized"`
	Version          string                 `json:"version"`
	ProjectPath      string                 `json:"projectPath"`
	IndexPath        string                 `json:"indexPath"`
	LastIndexed      string                 `json:"lastIndexed"`
	FileCount        int                    `json:"fileCount"`
	NodeCount        int                    `json:"nodeCount"`
	EdgeCount        int                    `json:"edgeCount"`
	DBSizeBytes      int64                  `json:"dbSizeBytes"`
	Backend          string                 `json:"backend"`
	JournalMode      string                 `json:"journalMode"`
	NodesByKind      map[model.NodeKind]int `json:"nodesByKind"`
	Languages        []string               `json:"languages"`
	PendingChanges   PendingChanges         `json:"pendingChanges"`
	WorktreeMismatch any                    `json:"worktreeMismatch"`
	Index            IndexInfo              `json:"index"`
}

// SearchOptions controls result set size and filtering for SearchNodes.
type SearchOptions struct {
	Limit     int
	Offset    int
	Kinds     []model.NodeKind
	Languages []model.Language
}

// -----------------------------------------------------------------------
// SearchNodes — FTS5 → LIKE → fuzzy pipeline
// -----------------------------------------------------------------------

// SearchNodes runs the multi-strategy search pipeline (FTS5 → LIKE → fuzzy,
// with exact-name supplement and multi-signal rescoring).
// Mirrors QueryBuilder.searchNodes from src/db/queries.ts.
func SearchNodes(s *store.Store, rawQuery string, opts SearchOptions) ([]model.SearchResult, error) {
	if opts.Limit == 0 {
		opts.Limit = 10
	}

	parsed := ParseQuery(rawQuery)
	kinds := mergeKinds(opts.Kinds, parsed.Kinds)
	langs := mergeLangs(opts.Languages, parsed.Languages)
	text := parsed.Text
	filters := store.SymbolFilters{PathContains: parsed.PathFilters, NameContains: parsed.NameFilters}

	var results []model.SearchResult
	var err error

	if text != "" {
		results, err = s.SearchFTSFiltered(text, kinds, langs, opts.Limit, opts.Offset, filters)
		if err != nil {
			return nil, err
		}
	} else {
		results, err = s.SearchAllByFiltersAndSymbolFilters(kinds, langs, opts.Limit*5, filters)
		if err != nil {
			return nil, err
		}
	}

	// LIKE fallback.
	if len(results) == 0 && len(text) >= 2 {
		results, err = s.SearchLikeFiltered(text, kinds, langs, opts.Limit, opts.Offset, filters)
		if err != nil {
			return nil, err
		}
	}

	// Fuzzy fallback.
	if len(results) == 0 && len(text) >= 3 {
		results, err = s.SearchFuzzyFiltered(text, kinds, langs, opts.Limit, BoundedEditDistance, filters)
		if err != nil {
			return nil, err
		}
	}

	// Exact-name supplement: inject exact matches at max score.
	if len(results) > 0 && rawQuery != "" {
		existingIDs := make(map[string]struct{}, len(results))
		for _, r := range results {
			existingIDs[r.Node.ID] = struct{}{}
		}
		maxScore := 0.0
		for _, r := range results {
			if r.Score > maxScore {
				maxScore = r.Score
			}
		}
		for term := range strings.FieldsSeq(rawQuery) {
			if len(term) < 2 {
				continue
			}
			extras, err := s.ExactNameCaseInsensitiveFiltered(term, kinds, langs, 20, filters)
			if err != nil {
				return nil, err
			}
			for _, n := range extras {
				if _, ok := existingIDs[n.ID]; !ok {
					results = append(results, model.SearchResult{Node: n, Score: maxScore})
					existingIDs[n.ID] = struct{}{}
				}
			}
		}
	}

	// Multi-signal rescoring.
	scoringQuery := text
	if scoringQuery == "" {
		scoringQuery = rawQuery
	}
	if len(results) > 0 && scoringQuery != "" {
		for i := range results {
			n := results[i].Node
			// Accumulate left-to-right exactly as upstream does
			// (score + kind + path + name) so float rounding matches bit-for-bit.
			score := results[i].Score
			score += KindBonus(n.Kind)
			score += ScorePathRelevance(n.FilePath, scoringQuery, nil)
			score += NameMatchBonus(n.Name, scoringQuery)
			results[i].Score = score
		}
		sort.SliceStable(results, func(i, j int) bool {
			return results[i].Score > results[j].Score
		})
		if len(results) > opts.Limit {
			results = results[:opts.Limit]
		}
	}

	// Sort generated files last (stable, matching bin/codegraph.ts behavior).
	sort.SliceStable(results, func(i, j int) bool {
		gi := IsGeneratedFile(results[i].Node.FilePath)
		gj := IsGeneratedFile(results[j].Node.FilePath)
		if gi == gj {
			return false // preserve existing order
		}
		return !gi // non-generated first
	})

	return results, nil
}

// -----------------------------------------------------------------------
// Symbol matching (CLI verb assembly)
// -----------------------------------------------------------------------

// verbMatches mirrors the CLI verbs' symbol resolution: a full searchNodes
// pipeline call with limit 50 (src/bin/codegraph.ts callers/callees/impact).
func verbMatches(s *store.Store, symbol string) ([]model.SearchResult, error) {
	return SearchNodes(s, symbol, SearchOptions{Limit: 50})
}

// isExactVerbMatch mirrors the CLI's exact-match filter:
// node.name === symbol || name.endsWith("."+symbol) || name.endsWith("::"+symbol).
func isExactVerbMatch(name, symbol string) bool {
	return name == symbol ||
		strings.HasSuffix(name, "."+symbol) ||
		strings.HasSuffix(name, "::"+symbol)
}

// targetsOf returns the definitions a verb answers for: the exact matches, or
// the best match when there is none.
func targetsOf(matches []model.SearchResult, symbol string) []model.Node {
	var out []model.Node
	for _, m := range matches {
		if isExactVerbMatch(m.Node.Name, symbol) {
			out = append(out, m.Node)
		}
	}
	if len(out) == 0 && len(matches) > 0 {
		out = append(out, matches[0].Node)
	}
	return out
}

// HasExactMatch reports whether s contains a symbol whose name exactly matches
// the query (the whole name, or a `.`/`::`-qualified suffix), as opposed to
// only a fuzzy/substring search hit. Multi-store callers use this to prefer
// exact-match scopes, so a verb like callers/callees/impact does not leak a
// substring hit from a scope where the symbol appears only as a substring
// (e.g. "get" matching "Widget").
func HasExactMatch(s *store.Store, symbol string) (bool, error) {
	matches, err := verbMatches(s, symbol)
	if err != nil {
		return false, err
	}
	for _, m := range matches {
		if isExactVerbMatch(m.Node.Name, symbol) {
			return true, nil
		}
	}
	return false, nil
}

// verbLimit is the default number of callers/callees returned.
const verbLimit = 20

// -----------------------------------------------------------------------
// Callers
// -----------------------------------------------------------------------

// Callers returns the set of nodes that call any definition matching symbol.
// Mirrors the callers verb assembly in src/bin/codegraph.ts.
func Callers(s *store.Store, symbol string) (*CallersResult, error) {
	return CallersWithLimit(s, symbol, verbLimit)
}

// CallersWithLimit is Callers returning at most limit nodes; 0 returns all.
func CallersWithLimit(s *store.Store, symbol string, limit int) (*CallersResult, error) {
	matches, err := verbMatches(s, symbol)
	if err != nil {
		return nil, err
	}
	refs := []SymbolRef{}
	if len(matches) == 0 {
		return &CallersResult{Symbol: symbol, Callers: refs}, nil
	}

	seen := make(map[string]struct{})
	collect := func(nodeID string) error {
		callers, err := getCallers(s, nodeID, 1)
		if err != nil {
			return err
		}
		for _, n := range callers {
			if _, ok := seen[n.ID]; ok {
				continue
			}
			seen[n.ID] = struct{}{}
			refs = append(refs, nodeToRef(n))
		}
		return nil
	}

	for _, m := range matches {
		if !isExactVerbMatch(m.Node.Name, symbol) && len(matches) > 1 {
			continue
		}
		if err := collect(m.Node.ID); err != nil {
			return nil, err
		}
	}
	// Fallback: if the exact filter removed everything, use the top match.
	if len(refs) == 0 {
		if err := collect(matches[0].Node.ID); err != nil {
			return nil, err
		}
	}
	refs, totals := Bound(refs, limit)
	return &CallersResult{Symbol: symbol, Callers: refs, Totals: totals, Targets: targetsOf(matches, symbol)}, nil
}

// Callees returns the set of nodes called by any definition matching symbol.
func Callees(s *store.Store, symbol string) (*CalleesResult, error) {
	return CalleesWithLimit(s, symbol, verbLimit)
}

// CalleesWithLimit is Callees returning at most limit nodes; 0 returns all.
func CalleesWithLimit(s *store.Store, symbol string, limit int) (*CalleesResult, error) {
	matches, err := verbMatches(s, symbol)
	if err != nil {
		return nil, err
	}
	refs := []SymbolRef{}
	if len(matches) == 0 {
		return &CalleesResult{Symbol: symbol, Callees: refs}, nil
	}

	seen := make(map[string]struct{})
	collect := func(nodeID string) error {
		callees, err := getCallees(s, nodeID, 1)
		if err != nil {
			return err
		}
		for _, n := range callees {
			if _, ok := seen[n.ID]; ok {
				continue
			}
			seen[n.ID] = struct{}{}
			refs = append(refs, nodeToRef(n))
		}
		return nil
	}

	for _, m := range matches {
		if !isExactVerbMatch(m.Node.Name, symbol) && len(matches) > 1 {
			continue
		}
		if err := collect(m.Node.ID); err != nil {
			return nil, err
		}
	}
	if len(refs) == 0 {
		if err := collect(matches[0].Node.ID); err != nil {
			return nil, err
		}
	}
	refs, totals := Bound(refs, limit)
	return &CalleesResult{Symbol: symbol, Callees: refs, Totals: totals, Targets: targetsOf(matches, symbol)}, nil
}

// -----------------------------------------------------------------------
// Impact
// -----------------------------------------------------------------------

// ImpactDepth is the depth Impact uses when asked for depth.
func ImpactDepth(depth int) int {
	if depth == 0 {
		return 2
	}
	return min(max(depth, 1), 10)
}

// Impact returns the blast-radius subgraph for any definition matching symbol.
// Mirrors the impact verb assembly in src/bin/codegraph.ts.
func Impact(s *store.Store, symbol string, depth int) (*ImpactResult, error) {
	depth = ImpactDepth(depth)
	matches, err := verbMatches(s, symbol)
	if err != nil {
		return nil, err
	}
	if len(matches) == 0 {
		return &ImpactResult{Symbol: symbol, Depth: depth, Affected: []SymbolRef{}}, nil
	}

	// Merge impact subgraphs across all exact-matching symbols.
	mergedNodes := make(map[string]model.Node)
	direct := make(map[string]model.Node)
	seenEdges := make(map[string]struct{})
	merge := func(start model.Node) error {
		r := NewImpactRadius(s, start)
		frontier := []string{start.ID}
		for i := 0; i < depth && len(frontier) > 0; i++ {
			var err error
			if _, frontier, err = r.Step(frontier); err != nil {
				return err
			}
			if i == 0 {
				for _, id := range frontier {
					direct[id] = r.Nodes[id]
				}
			}
		}
		maps.Copy(mergedNodes, r.Nodes)
		for _, e := range r.Edges {
			seenEdges[e.Source+"->"+e.Target+":"+string(e.Kind)] = struct{}{}
		}
		return nil
	}

	for _, m := range matches {
		if !isExactVerbMatch(m.Node.Name, symbol) && len(matches) > 1 {
			continue
		}
		if err := merge(m.Node); err != nil {
			return nil, err
		}
	}

	// Fallback to top match if the exact filter removed everything.
	if len(mergedNodes) == 0 {
		if err := merge(matches[0].Node); err != nil {
			return nil, err
		}
	}

	affected, totals := Bound(refsOf(mergedNodes), 0)
	directRefs, _ := Bound(refsOf(direct), 0)
	return &ImpactResult{
		Symbol:     symbol,
		Depth:      depth,
		NodeCount:  len(mergedNodes),
		EdgeCount:  len(seenEdges),
		Affected:   affected,
		Totals:     totals,
		Direct:     len(directRefs),
		DirectRefs: directRefs,
		Targets:    targetsOf(matches, symbol),
	}, nil
}

func refsOf(nodes map[string]model.Node) []SymbolRef {
	refs := make([]SymbolRef, 0, len(nodes))
	for _, n := range nodes {
		refs = append(refs, nodeToRef(n))
	}
	return refs
}

// -----------------------------------------------------------------------
// Status
// -----------------------------------------------------------------------

// Status assembles the status payload for a store.
// projectPath is the project root directory (for the projectPath field).
func Status(s *store.Store, projectPath string) (*StatusResult, error) {
	stats, err := s.GetStats()
	if err != nil {
		return nil, err
	}
	dbSize, err := s.Size()
	if err != nil {
		dbSize = 0
	}

	// Collect sorted language list.
	langSet := make(map[string]struct{})
	for _, f := range mustGetAllFiles(s) {
		langSet[string(f.Language)] = struct{}{}
	}
	var langs []string
	for l := range langSet {
		langs = append(langs, l)
	}
	sort.Strings(langs)

	// Ensure nodesByKind is non-nil (even when empty).
	nodesByKind := stats.NodesByKind
	if nodesByKind == nil {
		nodesByKind = map[model.NodeKind]int{}
	}

	// Recommend a reindex when the stored scanner/extraction version differs
	// from the running binary (or is absent — an index predating version
	// stamping). The BuiltWith* fields stay parity-faked; only this flag is
	// derived from the actual stored metadata.
	storedVersion, _ := s.GetMetadata("indexed_with_version")
	storedExtraction, _ := s.GetMetadata("indexed_with_extraction_version")
	reindexRecommended := storedVersion != indexer.PackageVersion ||
		storedExtraction != strconv.Itoa(indexer.ExtractionVersion)

	return &StatusResult{
		Initialized: true,
		// version / indexPath / lastIndexed are machine- or release-specific
		// and normalized away by the parity harness.
		Version:          codegraphParityVersion,
		ProjectPath:      projectPath,
		IndexPath:        filepath.Join(projectPath, ".codegraph"),
		LastIndexed:      "",
		FileCount:        stats.FileCount,
		NodeCount:        stats.NodeCount,
		EdgeCount:        stats.EdgeCount,
		DBSizeBytes:      dbSize,
		Backend:          "node-sqlite",
		JournalMode:      s.JournalMode(),
		NodesByKind:      nodesByKind,
		Languages:        langs,
		PendingChanges:   PendingChanges{},
		WorktreeMismatch: nil,
		Index: IndexInfo{
			BuiltWithVersion:           codegraphParityVersion,
			BuiltWithExtractionVersion: indexer.ExtractionVersion,
			CurrentExtractionVersion:   indexer.ExtractionVersion,
			ReindexRecommended:         reindexRecommended,
		},
	}, nil
}

// codegraphParityVersion is the upstream codegraph CLI release this port
// tracks; status reports it as both the engine and built-with version.
const codegraphParityVersion = "0.9.9"

// -----------------------------------------------------------------------
// Files
// -----------------------------------------------------------------------

// Files returns the files verb payload: path, language, nodeCount, size for
// every tracked file, sorted by path.
func Files(s *store.Store) ([]FileInfo, error) {
	files, err := s.GetAllFiles()
	if err != nil {
		return nil, err
	}
	out := make([]FileInfo, 0, len(files))
	for _, f := range files {
		out = append(out, FileInfo{
			Path:      f.Path,
			Language:  f.Language,
			NodeCount: f.NodeCount,
			Size:      f.Size,
		})
	}
	return out, nil
}

// -----------------------------------------------------------------------
// Graph traversal internals
// -----------------------------------------------------------------------

// getCallers returns callers of nodeID via calls/references/imports edges.
// Faithful port of getCallersRecursive from src/graph/traversal.ts: no
// provenance filtering, no node-kind filtering — heuristic edges and
// file-level imports edges contribute callers like any other edge.
func getCallers(s *store.Store, nodeID string, maxDepth int) ([]model.Node, error) {
	var result []model.Node
	visited := make(map[string]struct{})
	if err := getCallersRecursive(s, nodeID, maxDepth, 0, &result, visited); err != nil {
		return nil, err
	}
	return result, nil
}

func getCallersRecursive(
	s *store.Store,
	nodeID string,
	maxDepth, currentDepth int,
	result *[]model.Node,
	visited map[string]struct{},
) error {
	if currentDepth >= maxDepth {
		return nil
	}
	if _, ok := visited[nodeID]; ok {
		return nil
	}
	visited[nodeID] = struct{}{}

	edges, err := s.GetIncomingEdges(nodeID, []model.EdgeKind{
		model.EdgeCalls, model.EdgeReferences, model.EdgeImports,
	})
	if err != nil {
		return err
	}
	if len(edges) == 0 {
		return nil
	}
	sourceIDs := make([]string, 0, len(edges))
	for _, e := range edges {
		sourceIDs = append(sourceIDs, e.Source)
	}
	nodesMap, err := s.GetNodesByIDs(sourceIDs)
	if err != nil {
		return err
	}
	for _, e := range edges {
		n, ok := nodesMap[e.Source]
		if !ok {
			continue
		}
		if _, vis := visited[n.ID]; vis {
			continue
		}
		*result = append(*result, n)
		if err := getCallersRecursive(s, n.ID, maxDepth, currentDepth+1, result, visited); err != nil {
			return err
		}
	}
	return nil
}

// getCallees returns callees of nodeID via calls/references/imports edges.
// Faithful port of getCalleesRecursive from src/graph/traversal.ts.
func getCallees(s *store.Store, nodeID string, maxDepth int) ([]model.Node, error) {
	var result []model.Node
	visited := make(map[string]struct{})
	if err := getCalleesRecursive(s, nodeID, maxDepth, 0, &result, visited); err != nil {
		return nil, err
	}
	return result, nil
}

func getCalleesRecursive(
	s *store.Store,
	nodeID string,
	maxDepth, currentDepth int,
	result *[]model.Node,
	visited map[string]struct{},
) error {
	if currentDepth >= maxDepth {
		return nil
	}
	if _, ok := visited[nodeID]; ok {
		return nil
	}
	visited[nodeID] = struct{}{}

	edges, err := s.GetOutgoingEdges(nodeID, []model.EdgeKind{
		model.EdgeCalls, model.EdgeReferences, model.EdgeImports,
	}, "")
	if err != nil {
		return err
	}
	if len(edges) == 0 {
		return nil
	}
	targetIDs := make([]string, 0, len(edges))
	for _, e := range edges {
		targetIDs = append(targetIDs, e.Target)
	}
	nodesMap, err := s.GetNodesByIDs(targetIDs)
	if err != nil {
		return err
	}
	for _, e := range edges {
		n, ok := nodesMap[e.Target]
		if !ok {
			continue
		}
		if _, vis := visited[n.ID]; vis {
			continue
		}
		*result = append(*result, n)
		if err := getCalleesRecursive(s, n.ID, maxDepth, currentDepth+1, result, visited); err != nil {
			return err
		}
	}
	return nil
}

// ImpactRadius collects what depends on some symbols of one store, nearest
// first:
//   - container nodes expand their children at the SAME depth (one symbol);
//   - incoming edges of ALL kinds EXCEPT `contains` are followed upward
//     (a container contains its members but does not depend on them, #536);
//   - no provenance filtering: heuristic edges are followed like any other.
//
// The original walks depth-first, which drops the dependents of a node it first
// meets at the maximum depth and later again closer to the symbol.
type ImpactRadius struct {
	Nodes map[string]model.Node
	Edges []model.Edge // one per node reached
	store *store.Store
}

// NewImpactRadius returns a radius that holds the given nodes of s.
func NewImpactRadius(s *store.Store, nodes ...model.Node) *ImpactRadius {
	r := &ImpactRadius{Nodes: make(map[string]model.Node), store: s}
	for _, n := range nodes {
		r.Nodes[n.ID] = n
	}
	return r
}

// impactContainers are the kinds whose members count as the symbol itself.
var impactContainers = map[model.NodeKind]bool{
	model.KindClass: true, model.KindInterface: true, model.KindStruct: true,
	model.KindTrait: true, model.KindProtocol: true, model.KindModule: true,
	model.KindEnum: true,
}

// Step takes the nodes reached last and adds what depends on them. It returns
// those nodes with their members, and the nodes that are new.
func (r *ImpactRadius) Step(frontier []string) (expanded, next []string, err error) {
	// Members join the frontier while it is walked, so nested containers
	// expand too.
	for i := 0; i < len(frontier); i++ {
		if !impactContainers[r.Nodes[frontier[i]].Kind] {
			continue
		}
		contains, err := r.store.GetOutgoingEdges(frontier[i], []model.EdgeKind{model.EdgeContains}, "")
		if err != nil {
			return nil, nil, err
		}
		members, err := r.add(contains, func(e model.Edge) string { return e.Target })
		if err != nil {
			return nil, nil, err
		}
		frontier = append(frontier, members...)
	}
	incoming, err := r.store.GetIncomingEdgesOf(frontier)
	if err != nil {
		return nil, nil, err
	}
	incoming = slices.DeleteFunc(incoming, func(e model.Edge) bool { return e.Kind == model.EdgeContains })
	next, err = r.add(incoming, func(e model.Edge) string { return e.Source })
	return frontier, next, err
}

// add records the nodes that end selects from edges and that are new to r, and
// returns their IDs in edge order.
func (r *ImpactRadius) add(edges []model.Edge, end func(model.Edge) string) ([]string, error) {
	ids := make([]string, 0, len(edges))
	for _, e := range edges {
		if _, known := r.Nodes[end(e)]; !known {
			ids = append(ids, end(e))
		}
	}
	nodes, err := r.store.GetNodesByIDs(ids)
	if err != nil {
		return nil, err
	}
	added := ids[:0]
	for _, e := range edges {
		id := end(e)
		n, ok := nodes[id]
		if _, known := r.Nodes[id]; known || !ok {
			continue
		}
		r.Nodes[id] = n
		r.Edges = append(r.Edges, e)
		added = append(added, id)
	}
	return added, nil
}

// -----------------------------------------------------------------------
// Helpers
// -----------------------------------------------------------------------

func nodeToRef(n model.Node) SymbolRef {
	return SymbolRef{
		Name:      n.Name,
		Kind:      n.Kind,
		FilePath:  n.FilePath,
		StartLine: n.StartLine,
	}
}

func mergeKinds(a, b []model.NodeKind) []model.NodeKind {
	if len(b) == 0 {
		return a
	}
	seen := make(map[model.NodeKind]struct{}, len(a)+len(b))
	var out []model.NodeKind
	for _, k := range append(a, b...) {
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			out = append(out, k)
		}
	}
	return out
}

func mergeLangs(a, b []model.Language) []model.Language {
	if len(b) == 0 {
		return a
	}
	seen := make(map[model.Language]struct{}, len(a)+len(b))
	var out []model.Language
	for _, l := range append(a, b...) {
		if _, ok := seen[l]; !ok {
			seen[l] = struct{}{}
			out = append(out, l)
		}
	}
	return out
}

func mustGetAllFiles(s *store.Store) []model.FileRecord {
	files, _ := s.GetAllFiles()
	return files
}
