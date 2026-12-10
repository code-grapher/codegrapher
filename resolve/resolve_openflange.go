package resolve

import (
	"path"
	"slices"
	"strings"

	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/store"
)

type indexBucket struct {
	exact     map[string]model.Node
	ambiguous map[string]bool
	seenIDs   map[string]string
}

func newIndexBucket() indexBucket {
	return indexBucket{
		exact:     map[string]model.Node{},
		ambiguous: map[string]bool{},
		seenIDs:   map[string]string{},
	}
}

func (b indexBucket) add(key string, n model.Node) {
	if key == "" {
		return
	}
	if b.ambiguous[key] {
		return
	}
	if prevID, exists := b.seenIDs[key]; exists {
		if prevID != n.ID {
			delete(b.exact, key)
			b.ambiguous[key] = true
		}
		return
	}
	b.seenIDs[key] = n.ID
	b.exact[key] = n
}

func (b indexBucket) lookup(key string) (node model.Node, ok bool, ambiguous bool) {
	if b.ambiguous[key] {
		return model.Node{}, false, true
	}
	n, found := b.exact[key]
	return n, found, false
}

type openFlangeIndex struct {
	ready   bool
	pipes   indexBucket
	ports   indexBucket
	flows   indexBucket
	meaning indexBucket
	specAll indexBucket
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
		pipes:   newIndexBucket(),
		ports:   newIndexBucket(),
		flows:   newIndexBucket(),
		meaning: newIndexBucket(),
		specAll: newIndexBucket(),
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
				idx.pipes.add(n.QualifiedName, n)
				idx.pipes.add(n.Name, n)
				if dir := path.Base(path.Dir(normalizePath(n.FilePath))); dir != "." && dir != "" {
					idx.pipes.add(dir, n)
				}
			case model.KindFlowPort:
				idx.ports.add(n.QualifiedName, n)
				// Also index suffix forms like "<pipe>.inputs.<port>" / "<pipe>.outputs.<port>"
				if _, after, ok := strings.Cut(n.QualifiedName, "::"); ok {
					idx.ports.add(after, n)
				}
				idx.ports.add(n.Name, n)
			case model.KindFlow:
				idx.flows.add(n.QualifiedName, n)
				idx.flows.add(n.Name, n)
			case model.KindMeaningConcept:
				idx.meaning.add(n.QualifiedName, n)
				idx.meaning.add(n.Name, n)
				if sid, ok := n.Metadata["semanticId"].(string); ok && sid != "" {
					idx.meaning.add(sid, n)
				}
			case model.KindFeature, model.KindIdea, model.KindPlan, model.KindRequirement, model.KindAcceptanceCriterion, model.KindTask:
				idx.specAll.add(n.QualifiedName, n)
				idx.specAll.add(n.Name, n)
				idx.specAll.add(normalizePath(n.FilePath), n)
			}
		}
	}
	return idx
}

func (idx openFlangeIndex) lookupPipeOrPort(raw string) (model.Node, bool) {
	target := strings.TrimSpace(raw)
	if target == "" {
		return model.Node{}, false
	}
	if n, ok, amb := idx.ports.lookup(target); amb {
		return model.Node{}, false
	} else if ok {
		return n, true
	}
	if n, ok, amb := idx.pipes.lookup(target); amb {
		return model.Node{}, false
	} else if ok {
		return n, true
	}
	if n, ok, amb := idx.flows.lookup(target); amb {
		return model.Node{}, false
	} else if ok {
		return n, true
	}
	// Handle relative pipe path such as "./pipes/lowercase" -> "lowercase".
	clean := strings.TrimPrefix(target, "./")
	base := path.Base(clean)
	if base != "" && base != "." {
		if n, ok, amb := idx.pipes.lookup(base); amb {
			return model.Node{}, false
		} else if ok {
			return n, true
		}
	}
	// Handle "<pipe>#<port>" -> "<pipe>.outputs.<port>" or "<pipe>.inputs.<port>".
	if pipePart, portPart, ok := strings.Cut(target, "#"); ok {
		for _, candidate := range []string{
			pipePart + ".outputs." + portPart,
			pipePart + ".inputs." + portPart,
		} {
			if n, found, amb := idx.ports.lookup(candidate); amb {
				return model.Node{}, false
			} else if found {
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
	if n, ok, amb := idx.meaning.lookup(target); amb {
		return model.Node{}, false
	} else if ok {
		return n, true
	}
	// Try last segment (concept ID) of meaning://org/repo/concept-id.
	if i := strings.LastIndexByte(target, '/'); i >= 0 && i+1 < len(target) {
		if n, ok, amb := idx.meaning.lookup(target[i+1:]); amb {
			return model.Node{}, false
		} else if ok {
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
	if n, ok, amb := idx.specAll.lookup(target); amb {
		return model.Node{}, false
	} else if ok {
		return n, true
	}
	// Try slug without spec/features/ prefix.
	base := strings.TrimPrefix(target, "spec/features/")
	base = strings.TrimPrefix(base, "feature/")
	if slug, _, hasFrag := strings.Cut(base, "#"); hasFrag {
		if n, ok, amb := idx.specAll.lookup(slug); amb {
			return model.Node{}, false
		} else if ok {
			return n, true
		}
	} else if n, ok, amb := idx.specAll.lookup(base); amb {
		return model.Node{}, false
	} else if ok {
		return n, true
	}
	return model.Node{}, false
}
