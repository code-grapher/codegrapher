package intelligence

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/specscore/codegrapher/federation"
	"github.com/specscore/codegrapher/internal/extract"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/openflange"
	"github.com/specscore/codegrapher/query"
	"github.com/specscore/codegrapher/resolve"
	"github.com/specscore/codegrapher/store"
	"github.com/specscore/specscore-cli/pkg/projectdef"
	"github.com/specscore/specscore-cli/pkg/sourceref"
)

// Option configures a Compiler instance.
type Option func(*Compiler)

// WithProjectRoot sets the repository root used for reading source excerpts and
// verifying on-disk file content hashes.
func WithProjectRoot(root string) Option {
	return func(c *Compiler) { c.projectRoot = root }
}

// WithCache overrides the default in-memory cache.
func WithCache(cache Cache) Option {
	return func(c *Compiler) { c.cache = cache }
}

// WithSharingScope sets the reuse scope for compiled nodes (defaults to ScopeRepository).
func WithSharingScope(scope SharingScope) Option {
	return func(c *Compiler) { c.sharingScope = NormalizeSharingScope(scope) }
}

// WithExtraStores adds additional scope stores (e.g. OpenFlange / SpecsCore / TS)
// so multi-scope repositories compile cross-language intelligence seamlessly.
func WithExtraStores(stores ...*store.Store) Option {
	return func(c *Compiler) {
		for _, s := range stores {
			if s != nil {
				c.stores = append(c.stores, s)
			}
		}
	}
}

// WithHashResolver overrides file-hash lookup for tests.
func WithHashResolver(fn func(filePath string) string) Option {
	return func(c *Compiler) { c.hashResolver = fn }
}

// WithNowFunc injects the clock (Unix milliseconds).
func WithNowFunc(fn func() int64) Option {
	return func(c *Compiler) { c.now = fn }
}

// WithBuildTags records active build tags in the snapshot freshness digest so
// tag-dependent compilations never share cache entries falsely.
func WithBuildTags(tags ...string) Option {
	return func(c *Compiler) {
		for _, t := range tags {
			if trimmed := strings.TrimSpace(t); trimmed != "" {
				c.buildTags = append(c.buildTags, trimmed)
			}
		}
		sort.Strings(c.buildTags)
	}
}

// WithFederationRegistry attaches an explicit offline pin-verified repository
// registry (--repos / CODEGRAPH_REPOS) for cross-repo impact and contract analysis.
func WithFederationRegistry(reg *federation.Registry) Option {
	return func(c *Compiler) { c.federation = reg }
}

// WithCacheable makes the compiler cache a brief only if cacheable returns true
// once the brief has been read. A brief from an incomplete index must not outlive
// the repair of that index.
func WithCacheable(cacheable func() bool) Option {
	return func(c *Compiler) { c.cacheable = cacheable }
}

func (c *Compiler) remember(key string, entry *CachedEntry) {
	if c.cacheable == nil || c.cacheable() {
		_ = c.cache.Put(key, entry)
	}
}

// Compiler lazily builds and caches progressive intelligence briefs over one or
// more CodeGrapher SQLite stores.
type Compiler struct {
	stores       []*store.Store
	projectRoot  string
	cache        Cache
	cacheable    func() bool
	sharingScope SharingScope
	buildTags    []string
	federation   *federation.Registry
	hashResolver func(filePath string) string
	now          func() int64
}

// NewCompiler creates a Compiler bound to a primary store.Store.
func NewCompiler(s *store.Store, opts ...Option) *Compiler {
	c := &Compiler{
		cache:        NewMemoryCache(),
		sharingScope: ScopeRepository,
		now:          func() int64 { return time.Now().UnixMilli() },
	}
	if s != nil {
		c.stores = append(c.stores, s)
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	if c.cache == nil {
		c.cache = NewMemoryCache()
	}
	c.sharingScope = NormalizeSharingScope(c.sharingScope)
	return c
}

// NewMultiStoreCompiler creates a Compiler spanning all supplied scope stores.
func NewMultiStoreCompiler(stores []*store.Store, opts ...Option) *Compiler {
	var primary *store.Store
	var extra []*store.Store
	for _, s := range stores {
		if s == nil {
			continue
		}
		if primary == nil {
			primary = s
		} else {
			extra = append(extra, s)
		}
	}
	allOpts := append([]Option{WithExtraStores(extra...)}, opts...)
	return NewCompiler(primary, allOpts...)
}

// CacheStats returns hit, miss, and invalidation statistics for this compiler's cache.
func (c *Compiler) CacheStats() CacheStats {
	return c.cache.Stats()
}

// GetSymbolBrief compiles or retrieves a cached brief for symbol.
func (c *Compiler) GetSymbolBrief(symbol string) (*SymbolBrief, error) {
	if strings.TrimSpace(symbol) == "" {
		return nil, fmt.Errorf("intelligence: symbol must not be empty")
	}
	target, err := c.findBestSymbol(symbol)
	if err != nil {
		return nil, err
	}
	if target == nil {
		return nil, fmt.Errorf("intelligence: symbol %q not found", symbol)
	}
	return c.getSymbolBriefForNode(target, symbol, true)
}

func (c *Compiler) getSymbolBriefForNode(target *model.Node, requestLabel string, recordLedger bool) (*SymbolBrief, error) {
	if target == nil {
		return nil, fmt.Errorf("intelligence: nil target node")
	}
	cacheKey := "symbol:" + target.ID
	obs := c.beginObservation(recordLedger)
	if cached, ok := c.lookupCachedWithObs(cacheKey, &obs); ok {
		var brief SymbolBrief
		if err := json.Unmarshal(cached.Payload, &brief); err == nil {
			brief.Node = cached.Node
			c.finishObservation(&obs, cacheKey, cached, true)
			return &brief, nil
		}
	}

	callers, callees, extraNodes, uncertainty, err := c.collectDirectNeighbors(*target)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	openFlangeLinks, err := c.crossStoreOpenFlangeLinks(*target)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	targetEvidence, err := c.evidenceForNode(*target)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}

	var linkedSpecs, linkedFlows, linkedMeaning, typesTouched []NodeRef
	for _, n := range extraNodes {
		ref := toNodeRef(n)
		switch {
		case isSpecKind(n.Kind):
			linkedSpecs = append(linkedSpecs, ref)
		case isOpenFlangeKind(n.Kind):
			linkedFlows = append(linkedFlows, ref)
		case isMeaningOrModelKind(n.Kind):
			linkedMeaning = append(linkedMeaning, ref)
		case isTypeKind(n.Kind):
			typesTouched = append(typesTouched, ref)
		}
	}
	for _, n := range openFlangeLinks {
		linkedFlows = appendUniqueRef(linkedFlows, toNodeRef(n))
	}

	depFiles := map[string]struct{}{target.FilePath: {}}
	depNodeIDs := []string{target.ID}
	expandIDs := make([]string, 0, len(callers)+len(callees)+len(linkedFlows)+len(linkedSpecs))

	evidence := []EvidenceRef{targetEvidence}
	for _, cr := range callers {
		depFiles[cr.FilePath] = struct{}{}
		depNodeIDs = append(depNodeIDs, cr.ID)
		expandIDs = append(expandIDs, cr.ID)
	}
	for _, ce := range callees {
		depFiles[ce.FilePath] = struct{}{}
		depNodeIDs = append(depNodeIDs, ce.ID)
		expandIDs = append(expandIDs, ce.ID)
	}
	for _, lf := range linkedFlows {
		depFiles[lf.FilePath] = struct{}{}
		depNodeIDs = append(depNodeIDs, lf.ID)
		expandIDs = append(expandIDs, lf.ID)
	}
	for _, ls := range linkedSpecs {
		depFiles[ls.FilePath] = struct{}{}
		depNodeIDs = append(depNodeIDs, ls.ID)
		expandIDs = append(expandIDs, ls.ID)
	}
	for _, lm := range linkedMeaning {
		depFiles[lm.FilePath] = struct{}{}
		depNodeIDs = append(depNodeIDs, lm.ID)
	}
	for _, tt := range typesTouched {
		depFiles[tt.FilePath] = struct{}{}
		depNodeIDs = append(depNodeIDs, tt.ID)
		expandIDs = append(expandIDs, tt.ID)
	}

	if len(callers) == 0 && len(callees) == 0 {
		uncertainty = append(uncertainty, "No static callers or callees resolved in graph; dynamic dispatch or reflection may exist.")
	}
	if len(linkedSpecs) == 0 {
		uncertainty = append(uncertainty, "No explicit specscore: link attached to this symbol; behavioral intent is unverified.")
	}

	excerpt := c.readLineExcerpt(target.FilePath, target.StartLine, min(target.EndLine, target.StartLine+19))
	depHashes, depList, indexStale, err := c.resolveDependencyHashes(depFiles)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	snap := c.computeSnapshotDigest()
	digest := computeFreshnessDigest("GetSymbolBrief", target.ID, snap, depHashes, depNodeIDs)
	if indexStale {
		uncertainty = append(uncertainty, "Disk content differs from index for one or more dependency files; re-index required before relying on or caching this brief.")
	}

	summary := fmt.Sprintf("%s %s (%s:%d-%d) — %d callers, %d callees, %d linked flows, %d linked specs",
		target.Kind, target.Name, target.FilePath, target.StartLine, target.EndLine,
		len(callers), len(callees), len(linkedFlows), len(linkedSpecs))

	sections := []ContextSection{
		{
			Title:        "Symbol Definition",
			Layer:        LayerDeterministicGraph,
			Authority:    AuthorityDeterministic,
			Provenance:   string(target.Language),
			Summary:      firstNonEmpty(target.Signature, target.QualifiedName),
			EvidenceRefs: []EvidenceRef{targetEvidence},
		},
	}
	if len(linkedSpecs) > 0 || len(linkedFlows) > 0 || len(linkedMeaning) > 0 {
		var specItems []string
		for _, ls := range linkedSpecs {
			specItems = append(specItems, "spec: "+ls.Name+" ("+ls.FilePath+")")
		}
		for _, lf := range linkedFlows {
			specItems = append(specItems, "openflange: "+lf.QualifiedName+" ("+lf.FilePath+")")
		}
		for _, lm := range linkedMeaning {
			specItems = append(specItems, "meaning/model: "+lm.QualifiedName)
		}
		sections = append(sections, ContextSection{
			Title:      "Authoritative Specs & Contracts",
			Layer:      LayerAuthoritativeSpec,
			Authority:  AuthorityAuthoritative,
			Provenance: "specscore+openflange+semantic",
			Summary:    fmt.Sprintf("%d authoritative links", len(specItems)),
			Items:      specItems,
		})
	}

	node := &IntelligenceNode{
		ID:               "intel:symbol:" + target.ID,
		Operation:        "GetSymbolBrief",
		Target:           requestLabel,
		Layer:            LayerDerivedIntelligence,
		Authority:        AuthorityDerived,
		Provenance:       "codegrapher_compiler",
		SharingScope:     c.sharingScope,
		SnapshotDigest:   snap,
		FreshnessDigest:  digest,
		DependencyFiles:  depList,
		DependencyHashes: depHashes,
		CompilerVersion:  CompilerVersion,
		Summary:          summary,
		Sections:         sections,
		EvidenceRefs:     evidence,
		UncertaintyNotes: dedupeStrings(uncertainty),
		ExpandableIDs:    dedupeStrings(expandIDs),
		CacheHit:         false,
		IndexStale:       indexStale,
		CompiledAtMs:     c.now(),
	}

	brief := &SymbolBrief{
		Node:          node,
		Symbol:        toNodeRef(*target),
		Docstring:     target.Docstring,
		Callers:       callers,
		Callees:       callees,
		TypesTouched:  typesTouched,
		LinkedSpecs:   linkedSpecs,
		LinkedFlows:   linkedFlows,
		LinkedMeaning: linkedMeaning,
		SourceExcerpt: excerpt,
	}
	finalizeNodeSize(node, brief)
	entry, err := c.buildCachedEntry(cacheKey, "GetSymbolBrief", node, brief)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	if !indexStale && entry != nil {
		c.remember(cacheKey, entry)
	}
	c.finishObservation(&obs, cacheKey, entry, true)
	return brief, nil
}

// GetComponentBrief compiles or retrieves a cached brief for a package/directory component.
func (c *Compiler) GetComponentBrief(componentPath string) (*ComponentBrief, error) {
	prefix := strings.Trim(filepath.ToSlash(strings.TrimSpace(componentPath)), "/")
	cacheKey := "component:" + prefix
	obs := c.beginObservation(true)
	if cached, ok := c.lookupCachedWithObs(cacheKey, &obs); ok {
		var brief ComponentBrief
		if err := json.Unmarshal(cached.Payload, &brief); err == nil {
			brief.Node = cached.Node
			c.finishObservation(&obs, cacheKey, cached, true)
			return &brief, nil
		}
	}

	nodes, edges, files, err := c.snapshotAll()
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	byID := make(map[string]model.Node, len(nodes))
	for _, n := range nodes {
		byID[n.ID] = n
	}

	inComponent := func(fp string) bool {
		fp = filepath.ToSlash(fp)
		if prefix == "" || prefix == "." {
			return !strings.Contains(fp, "/")
		}
		return filepath.ToSlash(filepath.Dir(fp)) == prefix || strings.HasPrefix(fp, prefix+"/")
	}

	compFiles := map[string]struct{}{}
	for _, f := range files {
		if inComponent(f.Path) {
			compFiles[f.Path] = struct{}{}
		}
	}

	var compNodes []model.Node
	var exported, pipes, specs []NodeRef
	internalCount := 0
	for _, n := range nodes {
		if !inComponent(n.FilePath) {
			continue
		}
		compFiles[n.FilePath] = struct{}{}
		compNodes = append(compNodes, n)
		if n.Kind == model.KindFile {
			continue
		}
		if n.IsExported {
			exported = append(exported, toNodeRef(n))
		} else {
			internalCount++
		}
		if isOpenFlangeKind(n.Kind) {
			pipes = append(pipes, toNodeRef(n))
		}
		if isSpecKind(n.Kind) {
			specs = append(specs, toNodeRef(n))
		}
	}
	if len(compFiles) == 0 && len(compNodes) == 0 {
		return nil, fmt.Errorf("intelligence: component %q has no indexed files", componentPath)
	}

	compNodeIDs := make(map[string]bool, len(compNodes))
	for _, n := range compNodes {
		compNodeIDs[n.ID] = true
	}

	inboundSet := map[string]struct{}{}
	outboundSet := map[string]struct{}{}
	depFiles := map[string]struct{}{}
	for fp := range compFiles {
		depFiles[fp] = struct{}{}
	}
	depNodeIDs := make([]string, 0, len(compNodes))
	for _, n := range compNodes {
		depNodeIDs = append(depNodeIDs, n.ID)
	}

	for _, e := range edges {
		if e.Kind == model.EdgeContains {
			continue
		}
		srcIn := compNodeIDs[e.Source]
		dstIn := compNodeIDs[e.Target]
		if srcIn && !dstIn {
			if dst, ok := byID[e.Target]; ok {
				dir := filepath.ToSlash(filepath.Dir(dst.FilePath))
				outboundSet[dir] = struct{}{}
				depFiles[dst.FilePath] = struct{}{}
				depNodeIDs = append(depNodeIDs, dst.ID)
			}
		} else if !srcIn && dstIn {
			if src, ok := byID[e.Source]; ok {
				dir := filepath.ToSlash(filepath.Dir(src.FilePath))
				inboundSet[dir] = struct{}{}
				depFiles[src.FilePath] = struct{}{}
				depNodeIDs = append(depNodeIDs, src.ID)
			}
		}
	}

	inbound := sortedKeys(inboundSet)
	outbound := sortedKeys(outboundSet)
	sortNodeRefs(exported)
	if len(exported) > 25 {
		exported = exported[:25]
	}
	expandIDs := make([]string, 0, len(exported)+len(pipes))
	for _, r := range exported {
		expandIDs = append(expandIDs, r.ID)
	}
	for _, p := range pipes {
		expandIDs = append(expandIDs, p.ID)
	}

	depHashes, depList, indexStale, err := c.resolveDependencyHashes(depFiles)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	snap := c.computeSnapshotDigest()
	digest := computeFreshnessDigest("GetComponentBrief", prefix, snap, depHashes, depNodeIDs)

	compUncertainty := []string{"Component boundaries are derived from directory/package layout and static import/call edges."}
	if indexStale {
		compUncertainty = append(compUncertainty, "Disk content differs from index for one or more dependency files; re-index required before relying on or caching this brief.")
	}

	var evidence []EvidenceRef
	for i, n := range compNodes {
		if i >= 12 {
			break
		}
		ref, err := c.evidenceForNode(n)
		if err != nil {
			c.finishObservation(&obs, cacheKey, nil, false)
			return nil, err
		}
		evidence = append(evidence, ref)
	}

	summary := fmt.Sprintf("component %q: %d files, %d symbols (%d exported, %d internal), %d inbound deps, %d outbound deps",
		prefix, len(compFiles), len(compNodes), len(exported), internalCount, len(inbound), len(outbound))

	node := &IntelligenceNode{
		ID:               "intel:component:" + prefix,
		Operation:        "GetComponentBrief",
		Target:           prefix,
		Layer:            LayerDerivedIntelligence,
		Authority:        AuthorityDerived,
		Provenance:       "codegrapher_compiler",
		SharingScope:     c.sharingScope,
		SnapshotDigest:   snap,
		FreshnessDigest:  digest,
		DependencyFiles:  depList,
		DependencyHashes: depHashes,
		CompilerVersion:  CompilerVersion,
		Summary:          summary,
		EvidenceRefs:     evidence,
		UncertaintyNotes: compUncertainty,
		ExpandableIDs:    dedupeStrings(expandIDs),
		IndexStale:       indexStale,
		CompiledAtMs:     c.now(),
	}

	brief := &ComponentBrief{
		Node:            node,
		Component:       prefix,
		FileCount:       len(compFiles),
		SymbolCount:     len(compNodes),
		ExportedSymbols: exported,
		InternalCount:   internalCount,
		InboundDeps:     inbound,
		OutboundDeps:    outbound,
		OpenFlangePipes: pipes,
		SpecLinks:       specs,
	}
	finalizeNodeSize(node, brief)
	entry, err := c.buildCachedEntry(cacheKey, "GetComponentBrief", node, brief)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	if !indexStale && entry != nil {
		c.remember(cacheKey, entry)
	}
	c.finishObservation(&obs, cacheKey, entry, true)
	return brief, nil
}

// GetArchitectureBrief compiles or retrieves a repository-wide architecture brief.
func (c *Compiler) GetArchitectureBrief() (*ArchitectureBrief, error) {
	const cacheKey = "architecture:root"
	obs := c.beginObservation(true)
	if cached, ok := c.lookupCachedWithObs(cacheKey, &obs); ok {
		var brief ArchitectureBrief
		if err := json.Unmarshal(cached.Payload, &brief); err == nil {
			brief.Node = cached.Node
			c.finishObservation(&obs, cacheKey, cached, true)
			return &brief, nil
		}
	}

	nodes, edges, files, err := c.snapshotAll()
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	langs := map[string]int{}
	depFiles := map[string]struct{}{}
	for _, f := range files {
		langs[string(f.Language)]++
		depFiles[f.Path] = struct{}{}
	}

	byID := make(map[string]model.Node, len(nodes))
	for _, n := range nodes {
		byID[n.ID] = n
	}

	type compAcc struct {
		langs    map[string]struct{}
		files    map[string]struct{}
		symbols  int
		exported int
		inbound  map[string]struct{}
		outbound map[string]struct{}
	}
	comps := map[string]*compAcc{}
	getComp := func(dir string) *compAcc {
		if c, ok := comps[dir]; ok {
			return c
		}
		acc := &compAcc{
			langs:    map[string]struct{}{},
			files:    map[string]struct{}{},
			inbound:  map[string]struct{}{},
			outbound: map[string]struct{}{},
		}
		comps[dir] = acc
		return acc
	}

	var entries, flows, features, meanings []NodeRef
	for _, n := range nodes {
		dir := topComponentDir(n.FilePath)
		acc := getComp(dir)
		acc.files[n.FilePath] = struct{}{}
		if n.Language != "" {
			acc.langs[string(n.Language)] = struct{}{}
		}
		if n.Kind != model.KindFile {
			acc.symbols++
		}
		if n.IsExported {
			acc.exported++
		}
		switch {
		case n.Name == "main" || n.Kind == model.KindRoute:
			entries = append(entries, toNodeRef(n))
		case n.Kind == model.KindFlow || n.Kind == model.KindFlowPipe:
			flows = append(flows, toNodeRef(n))
		case n.Kind == model.KindFeature:
			features = append(features, toNodeRef(n))
		case n.Kind == model.KindMeaningGraph || n.Kind == model.KindModelModule:
			meanings = append(meanings, toNodeRef(n))
		}
	}

	for _, e := range edges {
		if e.Kind == model.EdgeContains {
			continue
		}
		src, ok1 := byID[e.Source]
		dst, ok2 := byID[e.Target]
		if !ok1 || !ok2 {
			continue
		}
		sDir := topComponentDir(src.FilePath)
		dDir := topComponentDir(dst.FilePath)
		if sDir != dDir {
			getComp(sDir).outbound[dDir] = struct{}{}
			getComp(dDir).inbound[sDir] = struct{}{}
		}
	}

	compNames := make([]string, 0, len(comps))
	for k := range comps {
		compNames = append(compNames, k)
	}
	sort.Strings(compNames)

	summaries := make([]ComponentSummary, 0, len(compNames))
	var expandIDs []string
	for _, name := range compNames {
		acc := comps[name]
		summaries = append(summaries, ComponentSummary{
			Path:          name,
			Languages:     sortedKeys(acc.langs),
			FileCount:     len(acc.files),
			SymbolCount:   acc.symbols,
			ExportedCount: acc.exported,
			InboundCount:  len(acc.inbound),
			OutboundCount: len(acc.outbound),
		})
		expandIDs = append(expandIDs, "component:"+name)
	}
	sort.Slice(summaries, func(i, j int) bool {
		if summaries[i].SymbolCount != summaries[j].SymbolCount {
			return summaries[i].SymbolCount > summaries[j].SymbolCount
		}
		return summaries[i].Path < summaries[j].Path
	})
	if len(summaries) > 30 {
		summaries = summaries[:30]
	}
	sortNodeRefs(entries)
	if len(entries) > 15 {
		entries = entries[:15]
	}
	sortNodeRefs(flows)
	sortNodeRefs(features)
	sortNodeRefs(meanings)

	depHashes, _, indexStale, err := c.resolveDependencyHashes(depFiles)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	snap := c.computeSnapshotDigest()
	digest := computeFreshnessDigest("GetArchitectureBrief", "root", snap, depHashes, nil)

	archUncertainty := []string{"Derived from indexed files and static edges; runtime dynamic plugins or external services are excluded unless declared."}
	if indexStale {
		archUncertainty = append(archUncertainty, "Disk content differs from index for one or more dependency files; re-index required before relying on or caching this brief.")
	}

	summary := fmt.Sprintf("architecture: %d files, %d symbols, %d edges across %d top-level components (%d OpenFlange flows/pipes, %d SpecsCore features)",
		len(files), len(nodes), len(edges), len(compNames), len(flows), len(features))

	node := &IntelligenceNode{
		ID:               "intel:architecture:root",
		Operation:        "GetArchitectureBrief",
		Target:           "root",
		Layer:            LayerDerivedIntelligence,
		Authority:        AuthorityDerived,
		Provenance:       "codegrapher_compiler",
		SharingScope:     c.sharingScope,
		SnapshotDigest:   snap,
		FreshnessDigest:  digest,
		DependencyHashes: depHashes,
		CompilerVersion:  CompilerVersion,
		Summary:          summary,
		EvidenceRefs:     sampleFileEvidence(files, 10),
		UncertaintyNotes: archUncertainty,
		ExpandableIDs:    expandIDs,
		IndexStale:       indexStale,
		CompiledAtMs:     c.now(),
	}

	brief := &ArchitectureBrief{
		Node:            node,
		TotalFiles:      len(files),
		TotalNodes:      len(nodes),
		TotalEdges:      len(edges),
		Languages:       langs,
		Components:      summaries,
		EntryPoints:     entries,
		OpenFlangeFlows: flows,
		SpecFeatures:    features,
		MeaningGraphs:   meanings,
	}
	finalizeNodeSize(node, brief)
	entry, err := c.buildCachedEntry(cacheKey, "GetArchitectureBrief", node, brief)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	if !indexStale && entry != nil {
		c.remember(cacheKey, entry)
	}
	c.finishObservation(&obs, cacheKey, entry, true)
	return brief, nil
}

// GetChangeImpact compiles 5-level semantic change intelligence for symbol or file.
func (c *Compiler) GetChangeImpact(target string, depth int) (*ChangeImpact, error) {
	if depth <= 0 {
		depth = 2
	}
	if depth > 6 {
		depth = 6
	}
	cacheKey := fmt.Sprintf("impact:%s:%d", target, depth)
	obs := c.beginObservation(true)
	if cached, ok := c.lookupCachedWithObs(cacheKey, &obs); ok {
		var impact ChangeImpact
		if err := json.Unmarshal(cached.Payload, &impact); err == nil {
			impact.Node = cached.Node
			c.finishObservation(&obs, cacheKey, cached, true)
			return &impact, nil
		}
	}

	sym, err := c.findBestSymbol(target)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	if sym == nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, fmt.Errorf("intelligence: target %q not found", target)
	}
	symEvidence, err := c.evidenceForNode(*sym)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	alternatives, err := c.findSymbolAlternatives(target, sym.ID, 10)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}

	nodes, edges, _, err := c.snapshotAll()
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	byID := make(map[string]model.Node, len(nodes))
	for _, n := range nodes {
		byID[n.ID] = n
	}

	// Build reverse-dependency adjacency (excluding contains) + forward semantic/flow links.
	incoming := map[string][]model.Edge{}
	outgoing := map[string][]model.Edge{}
	for _, e := range edges {
		if e.Kind == model.EdgeContains {
			continue
		}
		incoming[e.Target] = append(incoming[e.Target], e)
		outgoing[e.Source] = append(outgoing[e.Source], e)
	}

	// BFS along incoming callers/dependents up to depth.
	visited := map[string]bool{sym.ID: true}
	frontier := []string{sym.ID}
	var affected []model.Node
	for d := 0; d < depth && len(frontier) > 0; d++ {
		var next []string
		for _, curr := range frontier {
			for _, e := range incoming[curr] {
				if !visited[e.Source] {
					visited[e.Source] = true
					if n, ok := byID[e.Source]; ok {
						affected = append(affected, n)
						next = append(next, n.ID)
					}
				}
			}
		}
		frontier = next
	}

	var levels SemanticChangeLevels
	levels.Syntactic = []string{
		fmt.Sprintf("%s %s (%s:%d-%d)", sym.Kind, sym.Name, sym.FilePath, sym.StartLine, sym.EndLine),
	}
	if sym.Signature != "" {
		levels.Syntactic = append(levels.Syntactic, "signature: "+sym.Signature)
	}

	affectedFileSet := map[string]struct{}{sym.FilePath: {}}
	depNodeIDs := []string{sym.ID}
	var affectedRefs, testRefs []NodeRef
	for _, n := range affected {
		ref := toNodeRef(n)
		affectedRefs = append(affectedRefs, ref)
		affectedFileSet[n.FilePath] = struct{}{}
		depNodeIDs = append(depNodeIDs, n.ID)
		if isTestSymbol(n) {
			testRefs = append(testRefs, ref)
			levels.Behavioral = appendUniqueRef(levels.Behavioral, ref)
		} else if isSpecKind(n.Kind) {
			levels.Behavioral = appendUniqueRef(levels.Behavioral, ref)
		} else if isMeaningOrModelKind(n.Kind) {
			levels.Meaning = appendUniqueRef(levels.Meaning, ref)
		} else {
			levels.Structural = appendUniqueRef(levels.Structural, ref)
		}
	}

	// Also inspect outgoing edges for SpecsCore, MeaningGraph, and OpenFlange contracts.
	openFlangeLinks, fedLinks, pinDiags, err := c.crossStoreOpenFlangeLinksDetailed(*sym)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	flowFiles := map[string]struct{}{}
	var crossRepoFlows []CrossRepoFlowImpact
	var pinVerifications []federation.PinStatus
	localTargetIDs := []string{sym.Name, sym.QualifiedName}

	addPinStatus := func(st federation.PinStatus) {
		for _, existing := range pinVerifications {
			if existing.Repo == st.Repo && existing.ExpectedPin == st.ExpectedPin && existing.Status == st.Status && existing.Reason == st.Reason {
				return
			}
		}
		pinVerifications = append(pinVerifications, st)
	}
	for _, st := range pinDiags {
		addPinStatus(st)
	}

	for _, e := range outgoing[sym.ID] {
		if n, ok := byID[e.Target]; ok {
			isFed, _ := n.Metadata["federated"].(bool)
			if pst, ok := pinStatusFromMetadata(n.Metadata["pinVerification"]); ok {
				addPinStatus(pst)
			}
			if !isFed && n.FilePath != "" {
				affectedFileSet[n.FilePath] = struct{}{}
				depNodeIDs = append(depNodeIDs, n.ID)
			}
			if isSpecKind(n.Kind) {
				levels.Behavioral = appendUniqueRef(levels.Behavioral, toNodeRef(n))
			} else if isMeaningOrModelKind(n.Kind) {
				levels.Meaning = appendUniqueRef(levels.Meaning, toNodeRef(n))
			} else if isOpenFlangeKind(n.Kind) {
				if isFed {
					crossRepoFlows = append(crossRepoFlows, crossRepoFlowFromFederatedNode(n))
				} else if n.FilePath != "" {
					flowFiles[n.FilePath] = struct{}{}
				}
				localTargetIDs = appendOpenFlangeTargetIDs(localTargetIDs, n)
			}
		}
	}
	for _, fn := range openFlangeLinks {
		affectedFileSet[fn.FilePath] = struct{}{}
		depNodeIDs = append(depNodeIDs, fn.ID)
		flowFiles[fn.FilePath] = struct{}{}
		localTargetIDs = appendOpenFlangeTargetIDs(localTargetIDs, fn)
	}
	for _, fn := range fedLinks {
		if pst, ok := pinStatusFromMetadata(fn.Metadata["pinVerification"]); ok {
			addPinStatus(pst)
		}
		if isOpenFlangeKind(fn.Kind) {
			crossRepoFlows = append(crossRepoFlows, crossRepoFlowFromFederatedNode(fn))
		} else if isSpecKind(fn.Kind) {
			levels.Behavioral = appendUniqueRef(levels.Behavioral, toNodeRef(fn))
		} else if isMeaningOrModelKind(fn.Kind) {
			levels.Meaning = appendUniqueRef(levels.Meaning, toNodeRef(fn))
		}
	}
	if isOpenFlangeKind(sym.Kind) {
		if sym.FilePath != "" {
			flowFiles[sym.FilePath] = struct{}{}
		}
		localTargetIDs = appendOpenFlangeTargetIDs(localTargetIDs, *sym)
	}

	// Level 3: Run deterministic OpenFlange compatibility analysis on touched flows
	// and verify declared/cross-repo pins against explicitly mapped local checkouts.
	flowUncertainty := []string{
		"Static blast radius cannot observe reflection or runtime-only consumers; Rehearsal is required for dynamic contract proof.",
	}
	sortedFlows := sortedKeys(flowFiles)
	for _, fp := range sortedFlows {
		data, ok := c.readRepoFile(fp)
		if !ok {
			msg := fmt.Sprintf("failed to read OpenFlange flow %q from project root", fp)
			flowUncertainty = append(flowUncertainty, msg)
			levels.Contractual = append(levels.Contractual, openflange.CompatibilityFinding{
				ID:        "flow_read:" + fp,
				Severity:  openflange.SeverityUncertain,
				Dimension: "flow",
				Message:   msg,
			})
			continue
		}
		doc, docErr := openflange.ParseFile(fp, data)
		if docErr != nil {
			msg := fmt.Sprintf("failed to parse OpenFlange flow %q: %v", fp, docErr)
			flowUncertainty = append(flowUncertainty, msg)
			levels.Contractual = append(levels.Contractual, openflange.CompatibilityFinding{
				ID:        "flow_parse:" + fp,
				Severity:  openflange.SeverityUncertain,
				Dimension: "flow",
				Message:   msg,
			})
			continue
		}
		localTargetIDs = appendOpenFlangeDocTargetIDs(localTargetIDs, doc)
		if doc.Flow != nil {
			rep := openflange.AnalyzeFlowCompatibility(doc.Flow)
			levels.Contractual = append(levels.Contractual, rep.Findings...)
		}
		c.analyzeOpenFlangeDocFederation(doc, addPinStatus, &crossRepoFlows, &levels, &flowUncertainty)
	}

	for _, pst := range pinVerifications {
		if pst.Status != federation.StatusVerified && pst.Reason != "" {
			flowUncertainty = appendUniqueString(flowUncertainty, pst.Reason)
			levels.Contractual = append(levels.Contractual, openflange.CompatibilityFinding{
				ID:        "pin_diag:" + pst.Repo + ":" + pst.ExpectedPin,
				Severity:  openflange.SeverityUncertain,
				Dimension: "federation_pin",
				Message:   pst.Reason,
			})
		}
	}

	if c.federation != nil && c.projectRoot != "" {
		localRepoID, localHEAD := c.federation.RepoIdentityForDir(c.projectRoot)
		if localRepoID != "" {
			consumers := c.federation.FindConsumerFlows(localRepoID, localHEAD, dedupeStrings(localTargetIDs))
			for _, m := range consumers {
				addPinStatus(m.PinStatus)
				cf := CrossRepoFlowImpact{
					Direction:      "inbound_consumer",
					Repo:           m.Repo,
					FilePath:       m.FilePath,
					FlowID:         m.FlowID,
					MatchedTargets: m.MatchedTargets,
					PinStatus:      m.PinStatus,
				}
				if m.PinStatus.Status == federation.StatusVerified && m.Compat != nil {
					cf.EdgesAnalyzed = m.Compat.EdgesAnalyzed
					cf.Compatible = m.Compat.Compatible
					cf.CriticalBreaks = m.Compat.CriticalBreaks
					cf.UndeclaredAssumptions = m.Compat.UndeclaredAssumptions
					for _, f := range m.Compat.Findings {
						prefixed := f
						prefixed.ID = fmt.Sprintf("%s/%s:%s", m.Repo, m.FlowID, f.ID)
						prefixed.Message = fmt.Sprintf("[%s flow %s] %s", m.Repo, m.FlowID, f.Message)
						levels.Contractual = append(levels.Contractual, prefixed)
					}
				} else if m.PinStatus.Status != federation.StatusVerified {
					cf.Diagnostic = m.PinStatus.Reason
					if m.PinStatus.Reason != "" {
						flowUncertainty = appendUniqueString(flowUncertainty, m.PinStatus.Reason)
					}
					levels.Contractual = append(levels.Contractual, openflange.CompatibilityFinding{
						ID:        fmt.Sprintf("federation_pin:%s:%s", m.Repo, m.FlowID),
						Severity:  openflange.SeverityUncertain,
						Dimension: "federation_pin",
						Message:   m.PinStatus.Reason,
					})
				}
				crossRepoFlows = append(crossRepoFlows, cf)
			}
		}
	}

	sortNodeRefs(affectedRefs)
	sortNodeRefs(testRefs)
	affectedFiles := sortedKeys(affectedFileSet)
	depHashes, depList, indexStale, err := c.resolveDependencyHashes(affectedFileSet)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	snap := c.computeSnapshotDigest()
	digest := computeFreshnessDigest(fmt.Sprintf("GetChangeImpact:%d", depth), sym.ID, snap, depHashes, depNodeIDs)
	if len(alternatives) > 0 {
		flowUncertainty = append(flowUncertainty, fmt.Sprintf("Target %q matched %d symbol candidates (using %s in %s); inspect Alternatives for other candidates.", target, len(alternatives)+1, sym.QualifiedName, sym.FilePath))
	}
	if indexStale {
		flowUncertainty = append(flowUncertainty, "Disk content differs from index for one or more dependency files; re-index required before relying on or caching this brief.")
	}

	risk := fmt.Sprintf("impact=%d structural, %d contractual findings, %d behavioral/test links, %d meaning links across %d files",
		len(levels.Structural), len(levels.Contractual), len(levels.Behavioral), len(levels.Meaning), len(affectedFiles))
	if len(crossRepoFlows) > 0 {
		risk += fmt.Sprintf(", %d cross-repo flows", len(crossRepoFlows))
	}

	totalAffected := len(affectedRefs)
	depthLimitReached := false
	for _, rem := range frontier {
		for _, e := range incoming[rem] {
			if !visited[e.Source] {
				depthLimitReached = true
				break
			}
		}
		if depthLimitReached {
			break
		}
	}
	// Cap AffectedNodes in the compact brief to avoid dumping huge lists when a hub changes;
	// full expandable list stays bounded cleanly.
	expandIDs := make([]string, 0, len(affectedRefs))
	for _, r := range affectedRefs {
		expandIDs = append(expandIDs, r.ID)
	}
	if len(affectedRefs) > 50 {
		affectedRefs = affectedRefs[:50]
	}
	if len(levels.Structural) > 50 {
		levels.Structural = levels.Structural[:50]
	}
	if len(expandIDs) > 50 {
		expandIDs = expandIDs[:50]
	}
	truncated := totalAffected > len(affectedRefs)

	node := &IntelligenceNode{
		ID:               "intel:impact:" + sym.ID,
		Operation:        "GetChangeImpact",
		Target:           target,
		Layer:            LayerDerivedIntelligence,
		Authority:        AuthorityDerived,
		Provenance:       "codegrapher_compiler",
		SharingScope:     c.sharingScope,
		SnapshotDigest:   snap,
		FreshnessDigest:  digest,
		DependencyFiles:  depList,
		DependencyHashes: depHashes,
		CompilerVersion:  CompilerVersion,
		Summary:          risk,
		EvidenceRefs:     []EvidenceRef{symEvidence},
		UncertaintyNotes: flowUncertainty,
		ExpandableIDs:    dedupeStrings(expandIDs),
		IndexStale:       indexStale,
		CompiledAtMs:     c.now(),
	}

	impact := &ChangeImpact{
		Node:              node,
		Target:            target,
		Depth:             depth,
		AppliedDepth:      depth,
		TotalAffected:     totalAffected,
		Truncated:         truncated,
		DepthLimitReached: depthLimitReached,
		Alternatives:      alternatives,
		AffectedNodes:     affectedRefs,
		AffectedFiles:     affectedFiles,
		AffectedTests:     testRefs,
		Levels:            levels,
		CrossRepoFlows:    crossRepoFlows,
		PinVerifications:  pinVerifications,
		RiskSummary:       risk,
	}
	finalizeNodeSize(node, impact)
	entry, err := c.buildCachedEntry(cacheKey, "GetChangeImpact", node, impact)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	cachedPut := false
	if !indexStale && !hasUnverifiedPins(pinVerifications) && entry != nil {
		c.remember(cacheKey, entry)
		cachedPut = true
	}
	c.finishObservation(&obs, cacheKey, entry, cachedPut)
	return impact, nil
}

// GetTaskContext compiles a budget-bounded progressive context bundle for a task query.
func (c *Compiler) GetTaskContext(taskQuery string, budgetTokens int) (*TaskContext, error) {
	if budgetTokens <= 0 {
		budgetTokens = 4000
	}
	cacheKey := fmt.Sprintf("task:%s:%d", taskQuery, budgetTokens)
	obs := c.beginObservation(true)
	if cached, ok := c.lookupCachedWithObs(cacheKey, &obs); ok {
		var ctx TaskContext
		if err := json.Unmarshal(cached.Payload, &ctx); err == nil {
			ctx.Node = cached.Node
			c.finishObservation(&obs, cacheKey, cached, true)
			return &ctx, nil
		}
	}

	results, err := c.searchAcrossStores(taskQuery, 20)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	var selected []SymbolBrief
	var relatedFlows, relatedSpecs []NodeRef
	var omitted []string

	depFiles := map[string]struct{}{}
	var depNodeIDs []string
	var evidence []EvidenceRef
	var expandIDs []string
	usedTokens := 120 // base envelope tokens

	for _, res := range results {
		n := res.Node
		if n.Kind == model.KindFile {
			continue
		}
		if isOpenFlangeKind(n.Kind) {
			relatedFlows = appendUniqueRef(relatedFlows, toNodeRef(n))
			depFiles[n.FilePath] = struct{}{}
			depNodeIDs = append(depNodeIDs, n.ID)
			continue
		}
		if isSpecKind(n.Kind) {
			relatedSpecs = appendUniqueRef(relatedSpecs, toNodeRef(n))
			depFiles[n.FilePath] = struct{}{}
			depNodeIDs = append(depNodeIDs, n.ID)
			continue
		}

		brief, err := c.getSymbolBriefForNode(&n, n.Name, false)
		if err != nil {
			c.finishObservation(&obs, cacheKey, nil, false)
			return nil, err
		}
		est := brief.Node.TokenEstimate
		if usedTokens+est > budgetTokens && len(selected) > 0 {
			omitted = append(omitted, fmt.Sprintf("%s (%s:%d)", n.Name, n.FilePath, n.StartLine))
			continue
		}
		usedTokens += est
		selected = append(selected, *brief)
		for _, df := range brief.Node.DependencyFiles {
			depFiles[df] = struct{}{}
		}
		depNodeIDs = append(depNodeIDs, n.ID)
		ref, err := c.evidenceForNode(n)
		if err != nil {
			c.finishObservation(&obs, cacheKey, nil, false)
			return nil, err
		}
		evidence = append(evidence, ref)
		expandIDs = append(expandIDs, n.ID)
		if len(selected) >= 8 {
			break
		}
	}

	depHashes, depList, indexStale, err := c.resolveDependencyHashes(depFiles)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	snap := c.computeSnapshotDigest()
	digest := computeFreshnessDigest(fmt.Sprintf("GetTaskContext:%d", budgetTokens), taskQuery, snap, depHashes, depNodeIDs)
	taskUncertainty := []string{"Task ranking reflects indexed graph matches; expand ExpandableIDs for full symbol source bodies."}
	if indexStale {
		taskUncertainty = append(taskUncertainty, "Disk content differs from index for one or more dependency files; re-index required before relying on or caching this brief.")
	}

	node := &IntelligenceNode{
		ID:               "intel:task:" + shortHash(taskQuery),
		Operation:        "GetTaskContext",
		Target:           taskQuery,
		Layer:            LayerDerivedIntelligence,
		Authority:        AuthorityDerived,
		Provenance:       "codegrapher_compiler",
		SharingScope:     c.sharingScope,
		SnapshotDigest:   snap,
		FreshnessDigest:  digest,
		DependencyFiles:  depList,
		DependencyHashes: depHashes,
		CompilerVersion:  CompilerVersion,
		Summary:          fmt.Sprintf("task context for %q: %d symbol briefs, %d flows, %d specs (%d omitted)", taskQuery, len(selected), len(relatedFlows), len(relatedSpecs), len(omitted)),
		EvidenceRefs:     evidence,
		UncertaintyNotes: taskUncertainty,
		ExpandableIDs:    dedupeStrings(expandIDs),
		IndexStale:       indexStale,
		CompiledAtMs:     c.now(),
	}

	tc := &TaskContext{
		Node:            node,
		Query:           taskQuery,
		BudgetTokens:    budgetTokens,
		SelectedSymbols: selected,
		RelatedFlows:    relatedFlows,
		RelatedSpecs:    relatedSpecs,
		Omitted:         omitted,
	}
	finalizeNodeSize(node, tc)
	entry, err := c.buildCachedEntry(cacheKey, "GetTaskContext", node, tc)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	if !indexStale && entry != nil {
		c.remember(cacheKey, entry)
	}
	c.finishObservation(&obs, cacheKey, entry, true)
	return tc, nil
}

// ExpandContextNode drills down into one expandable node ID, loading full source
// and direct incoming/outgoing edges.
func (c *Compiler) ExpandContextNode(nodeID string) (*ExpandedNode, error) {
	if strings.TrimSpace(nodeID) == "" {
		return nil, fmt.Errorf("intelligence: nodeID must not be empty")
	}
	cacheKey := "expand:" + nodeID
	obs := c.beginObservation(true)
	if cached, ok := c.lookupCachedWithObs(cacheKey, &obs); ok {
		var expanded ExpandedNode
		if err := json.Unmarshal(cached.Payload, &expanded); err == nil {
			expanded.Node = cached.Node
			c.finishObservation(&obs, cacheKey, cached, true)
			return &expanded, nil
		}
	}

	node, err := c.getNodeByIDAcrossStores(nodeID)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	if node == nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, fmt.Errorf("intelligence: node %q not found", nodeID)
	}
	nodeEvidence, err := c.evidenceForNode(*node)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}

	nodes, edges, _, err := c.snapshotAll()
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	byID := make(map[string]model.Node, len(nodes))
	for _, n := range nodes {
		byID[n.ID] = n
	}

	depFiles := map[string]struct{}{node.FilePath: {}}
	depNodeIDs := []string{node.ID}
	var inc, out []EdgeRef
	var expandIDs []string

	for _, e := range edges {
		if e.Target == node.ID && e.Kind != model.EdgeContains {
			if src, ok := byID[e.Source]; ok {
				inc = append(inc, EdgeRef{Kind: e.Kind, Direction: "incoming", Peer: toNodeRef(src), Line: e.Line, Provenance: e.Provenance})
				depFiles[src.FilePath] = struct{}{}
				depNodeIDs = append(depNodeIDs, src.ID)
				expandIDs = append(expandIDs, src.ID)
			}
		} else if e.Source == node.ID && e.Kind != model.EdgeContains {
			if dst, ok := byID[e.Target]; ok {
				out = append(out, EdgeRef{Kind: e.Kind, Direction: "outgoing", Peer: toNodeRef(dst), Line: e.Line, Provenance: e.Provenance})
				depFiles[dst.FilePath] = struct{}{}
				depNodeIDs = append(depNodeIDs, dst.ID)
				expandIDs = append(expandIDs, dst.ID)
			}
		}
	}

	fullSource := c.readLineExcerpt(node.FilePath, node.StartLine, node.EndLine)
	depHashes, depList, indexStale, err := c.resolveDependencyHashes(depFiles)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	snap := c.computeSnapshotDigest()
	digest := computeFreshnessDigest("ExpandContextNode", node.ID, snap, depHashes, depNodeIDs)
	var expUncertainty []string
	if indexStale {
		expUncertainty = append(expUncertainty, "Disk content differs from index for one or more dependency files; re-index required before relying on or caching this brief.")
	}

	intelNode := &IntelligenceNode{
		ID:               "intel:expand:" + node.ID,
		Operation:        "ExpandContextNode",
		Target:           node.ID,
		Layer:            LayerDeterministicGraph,
		Authority:        AuthorityDeterministic,
		Provenance:       string(node.Language),
		SharingScope:     c.sharingScope,
		SnapshotDigest:   snap,
		FreshnessDigest:  digest,
		DependencyFiles:  depList,
		DependencyHashes: depHashes,
		CompilerVersion:  CompilerVersion,
		Summary:          fmt.Sprintf("expanded %s %s (%s:%d-%d): %d incoming, %d outgoing edges", node.Kind, node.Name, node.FilePath, node.StartLine, node.EndLine, len(inc), len(out)),
		EvidenceRefs:     []EvidenceRef{nodeEvidence},
		UncertaintyNotes: expUncertainty,
		ExpandableIDs:    dedupeStrings(expandIDs),
		IndexStale:       indexStale,
		CompiledAtMs:     c.now(),
	}

	expanded := &ExpandedNode{
		Node:       intelNode,
		Target:     toNodeRef(*node),
		FullSource: fullSource,
		Incoming:   inc,
		Outgoing:   out,
		Metadata:   node.Metadata,
	}
	finalizeNodeSize(intelNode, expanded)
	entry, err := c.buildCachedEntry(cacheKey, "ExpandContextNode", intelNode, expanded)
	if err != nil {
		c.finishObservation(&obs, cacheKey, nil, false)
		return nil, err
	}
	if !indexStale && entry != nil {
		c.remember(cacheKey, entry)
	}
	c.finishObservation(&obs, cacheKey, entry, true)
	return expanded, nil
}

// --- cache validation & freshness helpers -----------------------------------

type compileObservation struct {
	startTime time.Time
	snap      string
	outcome   string
	enabled   bool
}

func (c *Compiler) beginObservation(enabled bool) compileObservation {
	if !enabled {
		return compileObservation{}
	}
	if _, ok := c.cache.(compileLedgerHook); !ok {
		return compileObservation{}
	}
	return compileObservation{
		startTime: time.Now(),
		snap:      c.computeSnapshotDigest(),
		outcome:   "miss",
		enabled:   true,
	}
}

func (c *Compiler) finishObservation(obs *compileObservation, key string, entry *CachedEntry, taskPassed bool) {
	if obs == nil || !obs.enabled {
		return
	}
	hook, ok := c.cache.(compileLedgerHook)
	if !ok {
		return
	}
	durMs := time.Since(obs.startTime).Milliseconds()
	hook.RecordCompileLedger(obs.outcome, key, entry, durMs, taskPassed)
}

func (c *Compiler) lookupCachedWithObs(key string, obs *compileObservation) (*CachedEntry, bool) {
	hook, hasHook := c.cache.(compileLedgerHook)
	var (
		entry *CachedEntry
		ok    bool
	)
	if hasHook && obs != nil && obs.enabled {
		entry, ok = hook.GetForSnapshot(key, obs.snap)
	} else {
		entry, ok = c.cache.Get(key)
	}
	if !ok {
		if hasHook && obs != nil && obs.enabled {
			hook.RecordMissStat()
			obs.outcome = "miss"
		} else {
			c.cache.RecordMiss()
		}
		return nil, false
	}
	if !c.isEntryFresh(entry) {
		if hasHook && obs != nil && obs.enabled {
			_ = hook.DeleteForSnapshot(key, obs.snap)
			hook.RecordInvalidationStat()
			hook.RecordMissStat()
			obs.outcome = "invalidation"
		} else {
			_ = c.cache.Delete(key)
			c.cache.RecordInvalidation()
			c.cache.RecordMiss()
		}
		return nil, false
	}
	if hasHook && obs != nil && obs.enabled {
		hook.RecordHitStat()
		obs.outcome = "hit"
	} else {
		c.cache.RecordHit()
	}
	if entry.Node != nil {
		cp := *entry.Node
		cp.CacheHit = true
		if len(cp.DependencyHashes) == 0 && len(entry.DependencyHashes) > 0 {
			cp.DependencyHashes = entry.DependencyHashes
		}
		entry.Node = &cp
	}
	return entry, true
}

func (c *Compiler) computeEnvFingerprint() string {
	h := sha256.New()
	h.Write([]byte(runtime.GOOS))
	h.Write([]byte{'/'})
	h.Write([]byte(runtime.GOARCH))
	h.Write([]byte{0})
	h.Write([]byte(strings.Join(c.buildTags, ",")))
	h.Write([]byte{0})
	for _, cfg := range []string{"go.mod", "go.work", "go.sum"} {
		if data, ok := c.readRepoFile(cfg); ok {
			sum := sha256.Sum256(data)
			h.Write([]byte(cfg))
			h.Write([]byte{'='})
			h.Write(sum[:])
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// computeSnapshotDigest captures compiler, resolver, OS/arch/tags, and module config
// without hashing projectRoot or unrelated repository files (preserving cross-worktree
// and unrelated-file reuse). Neighborhood checks handle structural invalidation.
func (c *Compiler) computeSnapshotDigest() string {
	h := sha256.New()
	h.Write([]byte(CompilerVersion))
	h.Write([]byte{0})
	h.Write([]byte(ResolverVersion))
	h.Write([]byte{0})
	h.Write([]byte(c.computeEnvFingerprint()))
	h.Write([]byte{0})
	_, _ = fmt.Fprintf(h, "stores=%d", len(c.stores))
	if c.federation != nil {
		h.Write([]byte{0})
		_, _ = fmt.Fprintf(h, "federation=%s", c.federation.Fingerprint())
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (c *Compiler) isEntryFresh(entry *CachedEntry) bool {
	if entry == nil || entry.Node == nil {
		return false
	}
	if entry.CompilerVersion != CompilerVersion {
		return false
	}
	entryScope := NormalizeSharingScope(entry.Node.SharingScope)
	if entryScope != c.sharingScope && entryScope != ScopePublicCollective {
		return false
	}
	snap := c.computeSnapshotDigest()
	entrySnap := firstNonEmpty(entry.SnapshotDigest, entry.Node.SnapshotDigest)
	if entrySnap == "" || entrySnap != snap {
		return false
	}
	if entry.NeighborhoodDigest != "" {
		curNeighborhood, err := c.computeNeighborhoodDigest(entry.Key)
		if err != nil || curNeighborhood == "" || curNeighborhood != entry.NeighborhoodDigest {
			return false
		}
	}
	storeHashes, err := c.loadStoreFileHashes()
	if err != nil {
		return false // compiling the brief again reports the error
	}
	for depFile, recordedHash := range entry.DependencyHashes {
		if c.fileContentHashWithMap(depFile, storeHashes) != recordedHash {
			return false
		}
	}
	return true
}

func (c *Compiler) computeNeighborhoodDigest(cacheKey string) (string, error) {
	h := sha256.New()
	switch {
	case strings.HasPrefix(cacheKey, "symbol:"):
		targetID := strings.TrimPrefix(cacheKey, "symbol:")
		n, err := c.getNodeByIDAcrossStores(targetID)
		if err != nil {
			return "", err
		}
		if n == nil {
			return "", nil
		}
		_, _ = fmt.Fprintf(h, "sym:%s|%s|%d-%d\n", n.ID, n.Signature, n.StartLine, n.EndLine)
		callers, callees, extras, _, err := c.collectDirectNeighbors(*n)
		if err != nil {
			return "", err
		}
		links, err := c.crossStoreOpenFlangeLinks(*n)
		if err != nil {
			return "", err
		}
		var ids []string
		for _, r := range callers {
			ids = append(ids, "caller:"+r.ID+":"+r.FilePath)
		}
		for _, r := range callees {
			ids = append(ids, "callee:"+r.ID+":"+r.FilePath)
		}
		for _, ex := range extras {
			ids = append(ids, "extra:"+ex.ID+":"+ex.FilePath)
		}
		for _, ln := range links {
			ids = append(ids, "flow:"+ln.ID+":"+ln.FilePath)
		}
		sort.Strings(ids)
		for _, s := range ids {
			h.Write([]byte(s))
			h.Write([]byte{'\n'})
		}
		return hex.EncodeToString(h.Sum(nil)), nil

	case strings.HasPrefix(cacheKey, "component:"):
		prefix := strings.TrimPrefix(cacheKey, "component:")
		nodes, edges, files, err := c.snapshotAll()
		if err != nil {
			return "", err
		}
		var items []string
		inComp := map[string]bool{}
		for _, f := range files {
			dir := filepath.ToSlash(filepath.Dir(f.Path))
			if dir == prefix || (prefix == "." && !strings.Contains(f.Path, "/")) || strings.HasPrefix(dir, prefix+"/") {
				items = append(items, "file:"+f.Path+"="+f.ContentHash)
			}
		}
		for _, n := range nodes {
			dir := filepath.ToSlash(filepath.Dir(n.FilePath))
			if dir == prefix || (prefix == "." && !strings.Contains(n.FilePath, "/")) || strings.HasPrefix(dir, prefix+"/") {
				inComp[n.ID] = true
				items = append(items, "node:"+n.ID)
			}
		}
		for _, e := range edges {
			if e.Kind != model.EdgeContains && (inComp[e.Source] || inComp[e.Target]) {
				items = append(items, fmt.Sprintf("edge:%s->%s:%s", e.Source, e.Target, e.Kind))
			}
		}
		sort.Strings(items)
		for _, it := range items {
			h.Write([]byte(it))
			h.Write([]byte{'\n'})
		}
		return hex.EncodeToString(h.Sum(nil)), nil

	case strings.HasPrefix(cacheKey, "impact:"):
		rest := strings.TrimPrefix(cacheKey, "impact:")
		idx := strings.LastIndex(rest, ":")
		if idx <= 0 {
			return "", nil
		}
		target := rest[:idx]
		depth := 2
		_, _ = fmt.Sscanf(rest[idx+1:], "%d", &depth)
		sym, err := c.findBestSymbol(target)
		if err != nil {
			return "", err
		}
		if sym == nil {
			return "", nil
		}
		nodes, edges, _, err := c.snapshotAll()
		if err != nil {
			return "", err
		}
		incoming := map[string][]model.Edge{}
		outgoing := map[string][]model.Edge{}
		for _, e := range edges {
			if e.Kind == model.EdgeContains {
				continue
			}
			incoming[e.Target] = append(incoming[e.Target], e)
			outgoing[e.Source] = append(outgoing[e.Source], e)
		}
		visited := map[string]bool{sym.ID: true}
		frontier := []string{sym.ID}
		var items []string
		items = append(items, "root:"+sym.ID+"|"+sym.Signature)
		for d := 0; d < depth && len(frontier) > 0; d++ {
			var next []string
			for _, curr := range frontier {
				for _, e := range incoming[curr] {
					items = append(items, fmt.Sprintf("in:%s->%s:%s", e.Source, e.Target, e.Kind))
					if !visited[e.Source] {
						visited[e.Source] = true
						next = append(next, e.Source)
					}
				}
			}
			frontier = next
		}
		byID := make(map[string]model.Node, len(nodes))
		for _, n := range nodes {
			byID[n.ID] = n
		}
		for _, e := range outgoing[sym.ID] {
			if dst, ok := byID[e.Target]; ok && (isSpecKind(dst.Kind) || isMeaningOrModelKind(dst.Kind) || isOpenFlangeKind(dst.Kind)) {
				items = append(items, "out:"+dst.ID)
			}
		}
		links, err := c.crossStoreOpenFlangeLinks(*sym)
		if err != nil {
			return "", err
		}
		for _, ln := range links {
			items = append(items, "flow:"+ln.ID)
		}
		sort.Strings(items)
		for _, it := range items {
			h.Write([]byte(it))
			h.Write([]byte{'\n'})
		}
		return hex.EncodeToString(h.Sum(nil)), nil

	case cacheKey == "architecture:root":
		nodes, edges, files, err := c.snapshotAll()
		if err != nil {
			return "", err
		}
		_, _ = fmt.Fprintf(h, "n=%d,e=%d,f=%d\n", len(nodes), len(edges), len(files))
		sorted := append([]model.FileRecord(nil), files...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
		for _, f := range sorted {
			_, _ = fmt.Fprintf(h, "%s=%s\n", f.Path, f.ContentHash)
		}
		return hex.EncodeToString(h.Sum(nil)), nil

	case strings.HasPrefix(cacheKey, "review-packet:"):
		return c.reviewPacketNeighborhoodDigest(cacheKey), nil
	}
	return "", nil
}

func (c *Compiler) loadStoreFileHashes() (map[string]string, error) {
	out := make(map[string]string)
	for storeIdx, s := range c.stores {
		if s == nil {
			continue
		}
		fs, err := s.GetAllFiles()
		if err != nil {
			return nil, err
		}
		for _, f := range fs {
			storeKey := fmt.Sprintf("store:%d:%s", storeIdx, f.Path)
			out[storeKey] = f.ContentHash
			if prev, exists := out[f.Path]; !exists {
				out[f.Path] = f.ContentHash
			} else if prev != f.ContentHash {
				out[f.Path] = prev + "|" + f.ContentHash
			}
		}
	}
	return out, nil
}

func (c *Compiler) buildCachedEntry(key, op string, node *IntelligenceNode, payload any) (*CachedEntry, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, nil //nolint:nilerr // the brief is only not cached
	}
	neighborhood, err := c.computeNeighborhoodDigest(key)
	if err != nil {
		return nil, err
	}
	return &CachedEntry{
		Key:                key,
		Operation:          op,
		SnapshotDigest:     node.SnapshotDigest,
		NeighborhoodDigest: neighborhood,
		FreshnessDigest:    node.FreshnessDigest,
		CompilerVersion:    node.CompilerVersion,
		DependencyHashes:   node.DependencyHashes,
		Node:               node,
		Payload:            raw,
	}, nil
}

func (c *Compiler) fileContentHash(relPath string) (string, error) {
	var parts []string
	for _, s := range c.stores {
		if s == nil {
			continue
		}
		rec, err := s.GetFileByPath(relPath)
		if err != nil {
			return "", err
		}
		if rec != nil {
			parts = append(parts, rec.ContentHash)
		}
	}
	return c.fileContentHashWithMap(relPath, map[string]string{relPath: strings.Join(parts, "|")}), nil
}

func (c *Compiler) fileContentHashWithMap(relPath string, storeHashes map[string]string) string {
	hash, _ := c.fileContentHashAndStale(relPath, storeHashes)
	return hash
}

func (c *Compiler) fileContentHashAndStale(relPath string, storeHashes map[string]string) (string, bool) {
	return c.fileContentHashAndStaleCaptured(relPath, storeHashes, nil)
}

// capturedDisk is a file read the caller already made; it stands in for the
// disk read so a hash describes the bytes a verdict was computed from.
type capturedDisk struct {
	data []byte
	err  error
}

func (c *Compiler) fileContentHashAndStaleCaptured(relPath string, storeHashes map[string]string, captured *capturedDisk) (string, bool) {
	if c.hashResolver != nil {
		if h := c.hashResolver(relPath); h != "" {
			return h, false
		}
	}
	storeHash := storeHashes[relPath]
	var diskHash string
	diskMissing := false
	if c.projectRoot != "" && relPath != "" {
		var data []byte
		var err error
		if captured != nil {
			data, err = captured.data, captured.err
		} else {
			data, err = os.ReadFile(filepath.Join(c.projectRoot, filepath.FromSlash(relPath)))
		}
		if err == nil {
			sum := sha256.Sum256(data)
			diskHash = hex.EncodeToString(sum[:])
		} else if os.IsNotExist(err) {
			diskMissing = true
		}
	}
	switch {
	case diskMissing && storeHash != "":
		return "missing|store:" + storeHash, true
	case diskMissing:
		return "missing", false
	case diskHash != "" && storeHash != "" && diskHash != storeHash:
		return "disk:" + diskHash + "|store:" + storeHash, true
	case diskHash != "":
		return diskHash, false
	default:
		return storeHash, false
	}
}

func (c *Compiler) resolveDependencyHashes(files map[string]struct{}) (map[string]string, []string, bool, error) {
	return c.resolveDependencyHashesCaptured(files, nil)
}

// resolveDependencyHashesCaptured is resolveDependencyHashes with the disk
// component of some files taken from reads the caller already made.
func (c *Compiler) resolveDependencyHashesCaptured(files map[string]struct{}, captured map[string]*capturedDisk) (map[string]string, []string, bool, error) {
	list := sortedKeys(files)
	hashes := make(map[string]string, len(list))
	storeHashes, err := c.loadStoreFileHashes()
	if err != nil {
		return nil, nil, false, err
	}
	stale := false
	for _, fp := range list {
		h, fileStale := c.fileContentHashAndStaleCaptured(fp, storeHashes, captured[fp])
		hashes[fp] = h
		if fileStale {
			stale = true
		}
	}
	return hashes, list, stale, nil
}

func (c *Compiler) readRepoFile(relPath string) ([]byte, bool) {
	if c.projectRoot == "" || relPath == "" {
		return nil, false
	}
	p := filepath.Join(c.projectRoot, filepath.FromSlash(relPath))
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, false
	}
	return data, true
}

func (c *Compiler) readLineExcerpt(relPath string, startLine, endLine int) string {
	data, ok := c.readRepoFile(relPath)
	if !ok {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if len(lines) == 0 {
		return ""
	}
	s := max(1, startLine)
	e := endLine
	if e < s || e > len(lines) {
		e = len(lines)
	}
	if s > len(lines) {
		return ""
	}
	return strings.Join(lines[s-1:e], "\n")
}

// --- store lookup & cross-store helpers ------------------------------------

func (c *Compiler) snapshotAll() ([]model.Node, []model.Edge, []model.FileRecord, error) {
	var allNodes []model.Node
	var allEdges []model.Edge
	var allFiles []model.FileRecord
	seenFiles := map[string]struct{}{}

	for _, s := range c.stores {
		if s == nil {
			continue
		}
		ns, err := s.AllNodes()
		if err != nil {
			return nil, nil, nil, err
		}
		allNodes = append(allNodes, ns...)
		es, err := s.AllEdges()
		if err != nil {
			return nil, nil, nil, err
		}
		allEdges = append(allEdges, es...)
		fs, err := s.GetAllFiles()
		if err != nil {
			return nil, nil, nil, err
		}
		for _, f := range fs {
			if _, dup := seenFiles[f.Path]; !dup {
				seenFiles[f.Path] = struct{}{}
				allFiles = append(allFiles, f)
			}
		}
	}
	return allNodes, allEdges, allFiles, nil
}

func (c *Compiler) getNodeByIDAcrossStores(id string) (*model.Node, error) {
	for _, s := range c.stores {
		if s == nil {
			continue
		}
		if n, err := s.GetNodeByID(id); err != nil || n != nil {
			return n, err
		}
	}
	return nil, nil
}

func (c *Compiler) findBestSymbol(symbol string) (*model.Node, error) {
	if node, err := c.getNodeByIDAcrossStores(symbol); err != nil || node != nil {
		return node, err
	}
	var exact []model.Node
	var exactQual []model.Node
	for _, s := range c.stores {
		if s == nil {
			continue
		}
		qualified, err := s.GetNodesByQualifiedNameExact(symbol)
		if err != nil {
			return nil, err
		}
		for _, n := range qualified {
			if n.Kind != model.KindFile && n.Kind != model.KindImport {
				exactQual = append(exactQual, n)
			}
		}
		named, err := s.GetNodesByName(symbol)
		if err != nil {
			return nil, err
		}
		for _, n := range named {
			if n.Kind != model.KindFile && n.Kind != model.KindImport {
				exact = append(exact, n)
			}
		}
	}
	if len(exactQual) > 0 {
		exact = exactQual
	}
	if len(exact) > 0 {
		sort.SliceStable(exact, func(i, j int) bool {
			return symbolPriority(exact[i]) < symbolPriority(exact[j])
		})
		return &exact[0], nil
	}
	results, err := c.searchAcrossStores(symbol, 10)
	if err != nil {
		return nil, err
	}
	for _, r := range results {
		if r.Node.Kind != model.KindFile && r.Node.Kind != model.KindImport {
			n := r.Node
			return &n, nil
		}
	}
	for _, r := range results {
		if r.Node.Kind != model.KindFile {
			n := r.Node
			return &n, nil
		}
	}
	if len(results) > 0 {
		n := results[0].Node
		return &n, nil
	}
	return nil, nil
}

func (c *Compiler) findSymbolAlternatives(symbol, chosenID string, limit int) ([]NodeRef, error) {
	if limit <= 0 {
		limit = 10
	}
	seen := map[string]bool{chosenID: true}
	var out []NodeRef
	for _, s := range c.stores {
		if s == nil {
			continue
		}
		ns, err := s.GetNodesByName(symbol)
		if err != nil {
			return nil, err
		}
		for _, n := range ns {
			if n.Kind != model.KindFile && !seen[n.ID] {
				seen[n.ID] = true
				out = append(out, toNodeRef(n))
				if len(out) >= limit {
					return out, nil
				}
			}
		}
	}
	results, err := c.searchAcrossStores(symbol, limit*2)
	if err != nil {
		return nil, err
	}
	for _, r := range results {
		if r.Node.Kind != model.KindFile && !seen[r.Node.ID] {
			seen[r.Node.ID] = true
			out = append(out, toNodeRef(r.Node))
			if len(out) >= limit {
				return out, nil
			}
		}
	}
	return out, nil
}

func (c *Compiler) searchAcrossStores(rawQuery string, limit int) ([]model.SearchResult, error) {
	var all []model.SearchResult
	for _, s := range c.stores {
		if s == nil {
			continue
		}
		res, err := query.SearchNodes(s, rawQuery, query.SearchOptions{Limit: limit})
		if err != nil {
			return nil, err
		}
		all = append(all, res...)
	}
	sort.SliceStable(all, func(i, j int) bool {
		return all[i].Score > all[j].Score
	})
	if len(all) > limit && limit > 0 {
		all = all[:limit]
	}
	return all, nil
}

func (c *Compiler) collectDirectNeighbors(target model.Node) (callers, callees []NodeRef, extras []model.Node, uncertainty []string, err error) {
	seenCallers := map[string]struct{}{}
	seenCallees := map[string]struct{}{}
	seenExtras := map[string]struct{}{}

	for _, s := range c.stores {
		if s == nil {
			continue
		}
		inc, err := s.GetIncomingEdges(target.ID, nil)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		for _, e := range inc {
			if e.Kind == model.EdgeContains {
				continue
			}
			src, err := s.GetNodeByID(e.Source)
			if err != nil {
				return nil, nil, nil, nil, err
			}
			if src == nil {
				continue
			}
			if e.Kind == model.EdgeCalls {
				if _, ok := seenCallers[src.ID]; !ok {
					seenCallers[src.ID] = struct{}{}
					callers = append(callers, toNodeRef(*src))
				}
				if e.Provenance == "heuristic" {
					uncertainty = append(uncertainty, "Includes heuristic caller edge via interface satisfaction ("+src.Name+").")
				}
			} else if _, ok := seenExtras[src.ID]; !ok {
				seenExtras[src.ID] = struct{}{}
				extras = append(extras, *src)
			}
		}
		out, err := s.GetOutgoingEdges(target.ID, nil, "")
		if err != nil {
			return nil, nil, nil, nil, err
		}
		for _, e := range out {
			if e.Kind == model.EdgeContains {
				continue
			}
			dst, err := s.GetNodeByID(e.Target)
			if err != nil {
				return nil, nil, nil, nil, err
			}
			if dst == nil {
				continue
			}
			if e.Kind == model.EdgeCalls || e.Kind == model.EdgeInstantiates {
				if _, ok := seenCallees[dst.ID]; !ok {
					seenCallees[dst.ID] = struct{}{}
					callees = append(callees, toNodeRef(*dst))
				}
			} else if _, ok := seenExtras[dst.ID]; !ok {
				seenExtras[dst.ID] = struct{}{}
				extras = append(extras, *dst)
			}
		}
	}
	sortNodeRefs(callers)
	sortNodeRefs(callees)
	return callers, callees, extras, uncertainty, nil
}

// crossStoreOpenFlangeLinks resolves source-code `openflange:` directives
// against OpenFlange nodes in other scope stores when multi-store indexing is used.
func (c *Compiler) crossStoreOpenFlangeLinks(target model.Node) ([]model.Node, error) {
	localNodes, _, _, err := c.crossStoreOpenFlangeLinksDetailed(target)
	return localNodes, err
}

// crossStoreOpenFlangeLinksDetailed resolves source-code `openflange:` directives
// against OpenFlange nodes in other scope stores and optional verified federation checkouts.
func (c *Compiler) crossStoreOpenFlangeLinksDetailed(target model.Node) (localNodes []model.Node, fedNodes []model.Node, pinDiags []federation.PinStatus, err error) {
	if len(c.stores) <= 1 && c.federation == nil {
		return nil, nil, nil, nil
	}
	data, ok := c.readRepoFile(target.FilePath)
	if !ok {
		return nil, nil, nil, nil
	}
	dirs, scanErrs := extract.ScanOpenFlangeDirectivesWithErrors(string(data))
	for _, perr := range scanErrs {
		if (target.StartLine <= perr.Line && perr.Line <= target.EndLine) || (target.StartLine > perr.Line && target.StartLine-perr.Line <= 5) {
			pinDiags = append(pinDiags, federation.PinStatus{
				ExpectedPin: "HEAD",
				Status:      federation.StatusInvalidPin,
				Reason:      perr.Message,
			})
		}
	}
	if len(dirs) == 0 {
		return nil, nil, pinDiags, nil
	}
	var refs []model.UnresolvedReference
	for _, d := range dirs {
		if (target.StartLine <= d.Line && d.Line <= target.EndLine) || (target.StartLine > d.Line && target.StartLine-d.Line <= 5) {
			refs = append(refs, model.UnresolvedReference{
				FromNodeID:    target.ID,
				ReferenceName: d.Target,
				ReferenceKind: d.EdgeKind,
				Line:          d.Line,
				Column:        d.Column,
				FilePath:      target.FilePath,
				Language:      target.Language,
				Candidates:    []string{"openflange"},
			})
		}
	}
	if len(refs) == 0 {
		return nil, nil, pinDiags, nil
	}
	edges, resolvedFedNodes, resolveDiags, err := resolve.ResolveOpenFlangeDirectivesAcrossStoresWithFederation(c.stores, refs, c.federation)
	if err != nil {
		return nil, nil, nil, err
	}
	pinDiags = append(pinDiags, resolveDiags...)
	fedByID := make(map[string]model.Node, len(resolvedFedNodes))
	for _, fn := range resolvedFedNodes {
		fedByID[fn.ID] = fn
	}
	for _, e := range edges {
		if fn, isFed := fedByID[e.Target]; isFed {
			fedNodes = append(fedNodes, fn)
			continue
		}
		n, err := c.getNodeByIDAcrossStores(e.Target)
		if err != nil {
			return nil, nil, nil, err
		}
		if n != nil {
			localNodes = append(localNodes, *n)
		}
	}
	return localNodes, fedNodes, pinDiags, nil
}

func (c *Compiler) analyzeOpenFlangeDocFederation(
	doc *openflange.Document,
	addPinStatus func(federation.PinStatus),
	crossRepoFlows *[]CrossRepoFlowImpact,
	levels *SemanticChangeLevels,
	flowUncertainty *[]string,
) {
	if doc == nil {
		return
	}
	var allPins []projectdef.RepoPin
	var meaningRefs, specRefs, openflangeRefs, modelSpecRefs []string
	if doc.Flow != nil {
		allPins = append(allPins, doc.Flow.Pins...)
		allPins = append(allPins, doc.Flow.Meanings.Pins...)
		allPins = append(allPins, doc.Flow.Specs.Pins...)
		meaningRefs = append(meaningRefs, doc.Flow.MeaningRefs...)
		specRefs = append(specRefs, doc.Flow.SpecRefs...)
		modelSpecRefs = append(modelSpecRefs, doc.Flow.ModelSpecRefs...)
		for _, fn := range doc.Flow.Nodes {
			if strings.HasPrefix(fn.Pipe, "openflange://") {
				openflangeRefs = append(openflangeRefs, fn.Pipe)
			}
			meaningRefs = append(meaningRefs, fn.MeaningRefs...)
			specRefs = append(specRefs, fn.SpecRefs...)
			for _, p := range fn.Inputs {
				meaningRefs = append(meaningRefs, p.MeaningRefs...)
				specRefs = append(specRefs, p.SpecRefs...)
				modelSpecRefs = append(modelSpecRefs, p.ModelSpecRefs...)
			}
			for _, p := range fn.Outputs {
				meaningRefs = append(meaningRefs, p.MeaningRefs...)
				specRefs = append(specRefs, p.SpecRefs...)
				modelSpecRefs = append(modelSpecRefs, p.ModelSpecRefs...)
			}
		}
	}

	for _, pin := range allPins {
		st := c.federation.VerifyPin(pin.Repo, pin.Ref)
		addPinStatus(st)
		if st.Status != federation.StatusVerified && st.Reason != "" {
			*flowUncertainty = appendUniqueString(*flowUncertainty, st.Reason)
			levels.Contractual = append(levels.Contractual, openflange.CompatibilityFinding{
				ID:        "pin:" + pin.Repo + ":" + pin.Ref,
				Severity:  openflange.SeverityUncertain,
				Dimension: "federation_pin",
				Message:   st.Reason,
			})
		}
	}

	seenOF := map[string]bool{}
	for _, ref := range openflangeRefs {
		if seenOF[ref] {
			continue
		}
		seenOF[ref] = true
		parsed, err := sourceref.ParseOpenFlangeTarget(ref)
		if err != nil {
			st := federation.PinStatus{Status: federation.StatusInvalidPin, Reason: err.Error()}
			addPinStatus(st)
			*flowUncertainty = appendUniqueString(*flowUncertainty, err.Error())
			continue
		}
		if parsed.IsLocal() {
			continue
		}
		res, rerr := c.federation.ResolveOpenFlange(ref, allPins)
		if res != nil {
			addPinStatus(res.PinStatus)
			if res.PinStatus.Status == federation.StatusVerified {
				cf := CrossRepoFlowImpact{
					Direction:      "outbound",
					Repo:           res.PinStatus.Repo,
					FilePath:       res.FilePath,
					FlowID:         parsed.ID,
					MatchedTargets: []string{ref},
					PinStatus:      res.PinStatus,
				}
				if res.Compat != nil {
					cf.EdgesAnalyzed = res.Compat.EdgesAnalyzed
					cf.Compatible = res.Compat.Compatible
					cf.CriticalBreaks = res.Compat.CriticalBreaks
					cf.UndeclaredAssumptions = res.Compat.UndeclaredAssumptions
				}
				*crossRepoFlows = append(*crossRepoFlows, cf)
			} else if res.PinStatus.Reason != "" {
				*flowUncertainty = appendUniqueString(*flowUncertainty, res.PinStatus.Reason)
				levels.Contractual = append(levels.Contractual, openflange.CompatibilityFinding{
					ID:        "federation_pin:" + ref,
					Severity:  openflange.SeverityUncertain,
					Dimension: "federation_pin",
					Message:   res.PinStatus.Reason,
				})
			}
		} else if rerr != nil {
			*flowUncertainty = appendUniqueString(*flowUncertainty, rerr.Error())
		}
	}

	for _, ref := range meaningRefs {
		parsed, err := sourceref.ParseMeaningTarget(ref)
		if err != nil {
			if strings.Contains(strings.ToLower(ref), "?ref=head") {
				addPinStatus(federation.PinStatus{ExpectedPin: "HEAD", Status: federation.StatusInvalidPin, Reason: err.Error()})
				*flowUncertainty = appendUniqueString(*flowUncertainty, err.Error())
			}
			continue
		}
		if parsed.IsLocal() {
			continue
		}
		res, _ := c.federation.ResolveMeaning(ref, allPins)
		if res != nil {
			addPinStatus(res.PinStatus)
			if res.PinStatus.Status != federation.StatusVerified && res.PinStatus.Reason != "" {
				*flowUncertainty = appendUniqueString(*flowUncertainty, res.PinStatus.Reason)
			}
		}
	}

	for _, ref := range specRefs {
		parsed, err := sourceref.ParseReference(ref)
		if err != nil || parsed.CrossRepoSuffix == "" {
			continue
		}
		res, _ := c.federation.ResolveSpec(ref, allPins)
		if res != nil {
			addPinStatus(res.PinStatus)
			if res.PinStatus.Status != federation.StatusVerified && res.PinStatus.Reason != "" {
				*flowUncertainty = appendUniqueString(*flowUncertainty, res.PinStatus.Reason)
			}
		}
	}

	for _, ref := range modelSpecRefs {
		if !strings.HasPrefix(ref, "modelspec://") || strings.HasPrefix(ref, "modelspec:///") {
			continue
		}
		res, _ := c.federation.ResolveModelSpec(ref, allPins)
		if res != nil {
			addPinStatus(res.PinStatus)
			if res.PinStatus.Status != federation.StatusVerified && res.PinStatus.Reason != "" {
				*flowUncertainty = appendUniqueString(*flowUncertainty, res.PinStatus.Reason)
			}
		}
	}
}

func pinStatusFromMetadata(raw any) (federation.PinStatus, bool) {
	if raw == nil {
		return federation.PinStatus{}, false
	}
	if pst, ok := raw.(federation.PinStatus); ok {
		return pst, pst.Status != ""
	}
	if m, ok := raw.(map[string]any); ok {
		var pst federation.PinStatus
		if v, _ := m["repo"].(string); v != "" {
			pst.Repo = v
		}
		if v, _ := m["repoDir"].(string); v != "" {
			pst.RepoDir = v
		}
		if v, _ := m["expectedPin"].(string); v != "" {
			pst.ExpectedPin = v
		}
		if v, _ := m["actualHead"].(string); v != "" {
			pst.ActualHEAD = v
		}
		if v, _ := m["status"].(string); v != "" {
			pst.Status = federation.VerificationStatus(v)
		}
		if v, _ := m["reason"].(string); v != "" {
			pst.Reason = v
		}
		return pst, pst.Status != ""
	}
	return federation.PinStatus{}, false
}

func crossRepoFlowFromFederatedNode(n model.Node) CrossRepoFlowImpact {
	repo, _ := n.Metadata["repo"].(string)
	filePath, _ := n.Metadata["filePath"].(string)
	if filePath == "" {
		filePath = n.FilePath
	}
	flowID, _ := n.Metadata["flowId"].(string)
	if flowID == "" {
		flowID, _ = n.Metadata["flowID"].(string)
	}
	if flowID == "" {
		flowID = n.Name
	}
	pst, ok := pinStatusFromMetadata(n.Metadata["pinVerification"])
	if !ok {
		if sha, _ := n.Metadata["verifiedCommit"].(string); sha != "" {
			pst = federation.PinStatus{
				Repo:        repo,
				ExpectedPin: sha,
				ActualHEAD:  sha,
				Status:      federation.StatusVerified,
			}
		}
	}
	compat := true
	if v, ok := n.Metadata["compatible"].(bool); ok {
		compat = v
	}
	edgesAnalyzed, _ := intFromMeta(n.Metadata["edgesAnalyzed"])
	criticalBreaks, _ := intFromMeta(n.Metadata["criticalBreaks"])
	undeclaredAssumptions, _ := intFromMeta(n.Metadata["undeclaredAssumptions"])
	cf := CrossRepoFlowImpact{
		Direction:             "outbound",
		Repo:                  repo,
		FilePath:              filePath,
		FlowID:                flowID,
		PinStatus:             pst,
		EdgesAnalyzed:         edgesAnalyzed,
		Compatible:            compat,
		CriticalBreaks:        criticalBreaks,
		UndeclaredAssumptions: undeclaredAssumptions,
	}
	if canon, _ := n.Metadata["canonicalURI"].(string); canon != "" {
		cf.MatchedTargets = []string{canon}
	}
	return cf
}

func intFromMeta(raw any) (int, bool) {
	switch v := raw.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case float64:
		return int(v), true
	default:
		return 0, false
	}
}

func appendOpenFlangeTargetIDs(dst []string, n model.Node) []string {
	for _, s := range []string{n.Name, n.QualifiedName} {
		if s != "" {
			dst = append(dst, s)
		}
	}
	if canon, _ := n.Metadata["canonicalURI"].(string); canon != "" {
		dst = append(dst, canon)
	}
	if pid, _ := n.Metadata["portID"].(string); pid != "" {
		dst = append(dst, pid)
	}
	if sysID, _ := n.Metadata["systemID"].(string); sysID != "" {
		dst = append(dst, sysID)
	}
	if flowID, _ := n.Metadata["flowID"].(string); flowID != "" {
		dst = append(dst, flowID)
	}
	return dst
}

func appendOpenFlangeDocTargetIDs(dst []string, doc *openflange.Document) []string {
	if doc == nil {
		return dst
	}
	if doc.ID != "" {
		dst = append(dst, doc.ID)
	}
	if doc.Pipe != nil {
		for pName := range doc.Pipe.Inputs {
			dst = append(dst, doc.Pipe.ID+".inputs."+pName)
		}
		for pName := range doc.Pipe.Outputs {
			dst = append(dst, doc.Pipe.ID+".outputs."+pName)
		}
	}
	if doc.Flow != nil {
		for nodeID, fn := range doc.Flow.Nodes {
			dst = append(dst, nodeID, doc.Flow.ID+"::"+nodeID)
			for pName := range fn.Inputs {
				dst = append(dst, nodeID+".inputs."+pName)
			}
			for pName := range fn.Outputs {
				dst = append(dst, nodeID+".outputs."+pName)
			}
		}
	}
	return dst
}

func appendUniqueString(dst []string, val string) []string {
	for _, existing := range dst {
		if existing == val {
			return dst
		}
	}
	return append(dst, val)
}

func (c *Compiler) evidenceForNode(n model.Node) (EvidenceRef, error) {
	hash, err := c.fileContentHash(n.FilePath)
	if err != nil {
		return EvidenceRef{}, err
	}
	return EvidenceRef{
		FilePath:    n.FilePath,
		StartLine:   n.StartLine,
		EndLine:     n.EndLine,
		ContentHash: hash,
		NodeID:      n.ID,
		NodeKind:    n.Kind,
		Layer:       layerForKind(n.Kind),
		Excerpt:     n.Signature,
	}, nil
}

func finalizeNodeSize(node *IntelligenceNode, payload any) {
	if node == nil {
		return
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return
	}
	node.ByteSize = len(b)
	node.TokenEstimate = max(1, (len(b)+3)/4)
	// Re-marshal once if ByteSize/TokenEstimate widened digit count negligibly;
	// keep exact payload estimate stable.
	if b2, err := json.Marshal(payload); err == nil {
		node.ByteSize = len(b2)
		node.TokenEstimate = max(1, (len(b2)+3)/4)
	}
}

func layerForKind(kind model.NodeKind) KnowledgeLayer {
	switch {
	case isSpecKind(kind), isOpenFlangeKind(kind), isMeaningOrModelKind(kind):
		return LayerAuthoritativeSpec
	default:
		return LayerDeterministicGraph
	}
}

func toNodeRef(n model.Node) NodeRef {
	return NodeRef{
		ID:            n.ID,
		Kind:          n.Kind,
		Name:          n.Name,
		QualifiedName: n.QualifiedName,
		FilePath:      n.FilePath,
		StartLine:     n.StartLine,
		EndLine:       n.EndLine,
		Signature:     n.Signature,
		Language:      n.Language,
		Layer:         layerForKind(n.Kind),
	}
}

func isSpecKind(k model.NodeKind) bool {
	switch k {
	case model.KindFeature, model.KindIdea, model.KindPlan, model.KindRequirement,
		model.KindAcceptanceCriterion, model.KindTask:
		return true
	}
	return false
}

func isOpenFlangeKind(k model.NodeKind) bool {
	switch k {
	case model.KindFlow, model.KindFlowPipe, model.KindFlowPort, model.KindFlowContract:
		return true
	}
	return false
}

func isMeaningOrModelKind(k model.NodeKind) bool {
	switch k {
	case model.KindMeaningGraph, model.KindMeaningConcept, model.KindModelModule,
		model.KindModelEntity, model.KindModelComponent, model.KindModelEnum,
		model.KindModelCollection, model.KindModelRecordset, model.KindModelMember:
		return true
	}
	return false
}

func isTypeKind(k model.NodeKind) bool {
	switch k {
	case model.KindStruct, model.KindInterface, model.KindClass, model.KindTypeAlias, model.KindEnum:
		return true
	}
	return false
}

func isTestSymbol(n model.Node) bool {
	return strings.HasSuffix(n.FilePath, "_test.go") ||
		strings.Contains(n.FilePath, ".test.") ||
		strings.Contains(n.FilePath, "_test.py") ||
		strings.HasPrefix(n.Name, "Test")
}

func symbolPriority(n model.Node) int {
	if isTestSymbol(n) {
		return 2
	}
	if n.Kind == model.KindFunction || n.Kind == model.KindMethod || n.Kind == model.KindStruct || n.Kind == model.KindInterface {
		return 0
	}
	return 1
}

func topComponentDir(filePath string) string {
	dir := filepath.ToSlash(filepath.Dir(filePath))
	if dir == "." || dir == "" {
		return "."
	}
	parts := strings.Split(dir, "/")
	if len(parts) >= 2 {
		return parts[0] + "/" + parts[1]
	}
	return parts[0]
}

func sampleFileEvidence(files []model.FileRecord, limit int) []EvidenceRef {
	sorted := append([]model.FileRecord(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	if len(sorted) > limit {
		sorted = sorted[:limit]
	}
	out := make([]EvidenceRef, 0, len(sorted))
	for _, f := range sorted {
		out = append(out, EvidenceRef{
			FilePath:    f.Path,
			ContentHash: f.ContentHash,
			Layer:       LayerDeterministicGraph,
		})
	}
	return out
}

func appendUniqueRef(refs []NodeRef, r NodeRef) []NodeRef {
	for _, existing := range refs {
		if existing.ID == r.ID {
			return refs
		}
	}
	return append(refs, r)
}

func sortNodeRefs(refs []NodeRef) {
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].FilePath != refs[j].FilePath {
			return refs[i].FilePath < refs[j].FilePath
		}
		if refs[i].StartLine != refs[j].StartLine {
			return refs[i].StartLine < refs[j].StartLine
		}
		return refs[i].ID < refs[j].ID
	})
}

func sortedKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func dedupeStrings(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	var out []string
	for _, s := range in {
		if s == "" {
			continue
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
