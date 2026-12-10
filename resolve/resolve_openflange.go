package resolve

import (
	"path"
	"slices"
	"strings"

	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/store"
)

type openFlangeIndex struct {
	ready   bool
	pipes   map[string]model.Node
	ports   map[string]model.Node
	flows   map[string]model.Node
	meaning map[string]model.Node
	specAll map[string]model.Node
}

func isOpenFlangeDirectiveRef(ref model.UnresolvedReference) bool {
	if slices.Contains(ref.Candidates, "openflange") {
		return true
	}
	switch ref.ReferenceKind {
	case model.EdgeProduces, model.EdgeConsumes, model.EdgeFlowsTo,
		model.EdgeReferencesMeaning, model.EdgeReferencesSpec:
		return true
	}
	return false
}

func resolveOpenFlangeRef(
	ref model.UnresolvedReference,
	s *store.Store,
	cache *openFlangeIndex,
	specsCache *specsCoreIndex,
) *model.Edge {
	if !cache.ready {
		*cache = buildOpenFlangeIndex([]*store.Store{s})
	}
	if specsCache.bySlug == nil {
		*specsCache = buildSpecsCoreIndex(s)
	}

	var target model.Node
	var ok bool

	switch ref.ReferenceKind {
	case model.EdgeReferencesMeaning:
		target, ok = cache.lookupMeaning(ref.ReferenceName)
	case model.EdgeReferencesSpec:
		target, ok = cache.lookupSpec(ref.ReferenceName, ref.FilePath, specsCache)
	default:
		target, ok = cache.lookupPipeOrPort(ref.ReferenceName)
	}

	if !ok || target.ID == ref.FromNodeID {
		return nil
	}
	return &model.Edge{
		Source:     ref.FromNodeID,
		Target:     target.ID,
		Kind:       ref.ReferenceKind,
		Line:       ref.Line,
		Column:     ref.Column,
		Provenance: "openflange",
	}
}

// ResolveOpenFlangeDirectivesAcrossStores resolves OpenFlange directive edges
// when source code and OpenFlange files reside in separate scope stores.
func ResolveOpenFlangeDirectivesAcrossStores(stores []*store.Store, refs []model.UnresolvedReference) []model.Edge {
	idx := buildOpenFlangeIndex(stores)
	var out []model.Edge
	for _, ref := range refs {
		if !isOpenFlangeDirectiveRef(ref) {
			continue
		}
		var target model.Node
		var ok bool
		switch ref.ReferenceKind {
		case model.EdgeReferencesMeaning:
			target, ok = idx.lookupMeaning(ref.ReferenceName)
		case model.EdgeReferencesSpec:
			target, ok = idx.lookupSpec(ref.ReferenceName, ref.FilePath, nil)
		default:
			target, ok = idx.lookupPipeOrPort(ref.ReferenceName)
		}
		if !ok || target.ID == ref.FromNodeID {
			continue
		}
		out = append(out, model.Edge{
			Source:     ref.FromNodeID,
			Target:     target.ID,
			Kind:       ref.ReferenceKind,
			Line:       ref.Line,
			Column:     ref.Column,
			Provenance: "openflange",
		})
	}
	return out
}

func buildOpenFlangeIndex(stores []*store.Store) openFlangeIndex {
	idx := openFlangeIndex{
		ready:   true,
		pipes:   map[string]model.Node{},
		ports:   map[string]model.Node{},
		flows:   map[string]model.Node{},
		meaning: map[string]model.Node{},
		specAll: map[string]model.Node{},
	}
	for _, s := range stores {
		if s == nil {
			continue
		}
		nodes, err := s.AllNodes()
		if err != nil {
			continue
		}
		for _, n := range nodes {
			switch n.Kind {
			case model.KindFlowPipe:
				addFirst(idx.pipes, n.QualifiedName, n)
				addFirst(idx.pipes, n.Name, n)
				if dir := path.Base(path.Dir(normalizePath(n.FilePath))); dir != "." && dir != "" {
					addFirst(idx.pipes, dir, n)
				}
			case model.KindFlowPort:
				addFirst(idx.ports, n.QualifiedName, n)
				// Also index suffix forms like "<pipe>.inputs.<port>" / "<pipe>.outputs.<port>"
				if _, after, ok := strings.Cut(n.QualifiedName, "::"); ok {
					addFirst(idx.ports, after, n)
				}
				addFirst(idx.ports, n.Name, n)
			case model.KindFlow:
				addFirst(idx.flows, n.QualifiedName, n)
				addFirst(idx.flows, n.Name, n)
			case model.KindMeaningConcept:
				addFirst(idx.meaning, n.QualifiedName, n)
				addFirst(idx.meaning, n.Name, n)
				if sid, ok := n.Metadata["semanticId"].(string); ok && sid != "" {
					addFirst(idx.meaning, sid, n)
				}
			case model.KindFeature, model.KindIdea, model.KindPlan, model.KindRequirement, model.KindAcceptanceCriterion, model.KindTask:
				addFirst(idx.specAll, n.QualifiedName, n)
				addFirst(idx.specAll, n.Name, n)
				addFirst(idx.specAll, normalizePath(n.FilePath), n)
			}
		}
	}
	return idx
}

func addFirst(m map[string]model.Node, key string, n model.Node) {
	if key == "" {
		return
	}
	if _, exists := m[key]; !exists {
		m[key] = n
	}
}

func (idx openFlangeIndex) lookupPipeOrPort(raw string) (model.Node, bool) {
	target := strings.TrimSpace(raw)
	if target == "" {
		return model.Node{}, false
	}
	if n, ok := idx.ports[target]; ok {
		return n, true
	}
	if n, ok := idx.pipes[target]; ok {
		return n, true
	}
	if n, ok := idx.flows[target]; ok {
		return n, true
	}
	// Handle relative pipe path such as "./pipes/lowercase" -> "lowercase".
	clean := strings.TrimPrefix(target, "./")
	base := path.Base(clean)
	if base != "" && base != "." {
		if n, ok := idx.pipes[base]; ok {
			return n, true
		}
	}
	// Handle "<pipe>#<port>" -> "<pipe>.outputs.<port>" or "<pipe>.inputs.<port>".
	if pipePart, portPart, ok := strings.Cut(target, "#"); ok {
		for _, candidate := range []string{
			pipePart + ".outputs." + portPart,
			pipePart + ".inputs." + portPart,
		} {
			if n, found := idx.ports[candidate]; found {
				return n, true
			}
		}
	}
	return model.Node{}, false
}

func (idx openFlangeIndex) lookupMeaning(raw string) (model.Node, bool) {
	target := strings.TrimSpace(raw)
	target = strings.TrimPrefix(target, "meaning://")
	if target == "" {
		return model.Node{}, false
	}
	if n, ok := idx.meaning[target]; ok {
		return n, true
	}
	// Try last segment (concept ID) of meaning://org/repo/concept-id.
	if i := strings.LastIndexByte(target, '/'); i >= 0 && i+1 < len(target) {
		if n, ok := idx.meaning[target[i+1:]]; ok {
			return n, true
		}
	}
	return model.Node{}, false
}

func (idx openFlangeIndex) lookupSpec(raw, fromPath string, specsCache *specsCoreIndex) (model.Node, bool) {
	target := strings.TrimSpace(raw)
	target = strings.TrimPrefix(target, "specscore:")
	if target == "" {
		return model.Node{}, false
	}
	if specsCache != nil {
		if n, ok := specsCache.lookup(target, fromPath); ok {
			return n, true
		}
	}
	if n, ok := idx.specAll[target]; ok {
		return n, true
	}
	// Try slug without spec/features/ prefix.
	base := strings.TrimPrefix(target, "spec/features/")
	base = strings.TrimPrefix(base, "feature/")
	if slug, _, hasFrag := strings.Cut(base, "#"); hasFrag {
		if n, ok := idx.specAll[slug]; ok {
			return n, true
		}
	} else if n, ok := idx.specAll[base]; ok {
		return n, true
	}
	return model.Node{}, false
}
