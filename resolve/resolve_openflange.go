package resolve

import (
	"errors"
	"path"
	"slices"
	"strings"

	"github.com/specscore/codegrapher/federation"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/store"
	"github.com/specscore/specscore-cli/pkg/projectdef"
	"github.com/specscore/specscore-cli/pkg/sourceref"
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
	ready        bool
	err          error // a store could not be read
	pipes        indexBucket
	systems      indexBucket
	ports        indexBucket
	flows        indexBucket
	guarantees   indexBucket
	expectations indexBucket
	meaning      indexBucket
	specAll      indexBucket

	flowPins    []projectdef.RepoPin
	meaningPins []projectdef.RepoPin
	specPins    []projectdef.RepoPin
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
	reg *federation.Registry,
	fedNodes *[]model.Node,
	diags *[]federation.PinStatus,
) *model.Edge {
	if !cache.ready {
		*cache = buildOpenFlangeIndex([]*store.Store{s})
	}
	if specsCache.bySlug == nil {
		*specsCache = buildSpecsCoreIndex(s)
	}

	if hasSymbolicHEADRef(ref.ReferenceName) {
		if diags != nil {
			*diags = append(*diags, federation.PinStatus{
				ExpectedPin: "HEAD",
				Status:      federation.StatusInvalidPin,
				Reason:      "symbolic ?ref=HEAD is not allowed in " + ref.ReferenceName,
			})
		}
		return nil
	}

	var target model.Node
	var ok bool

	switch ref.ReferenceKind {
	case model.EdgeReferencesMeaning:
		target, ok = cache.lookupMeaningWithFederation(ref.ReferenceName, reg, fedNodes, diags)
	case model.EdgeReferencesSpec:
		target, ok = cache.lookupSpecWithFederation(ref.ReferenceName, ref.FilePath, specsCache, reg, fedNodes, diags)
	default:
		target, ok = cache.lookupPipeOrPortWithFederation(ref.ReferenceName, reg, fedNodes, diags)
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

// OpenFlangeResolver resolves local 5-fragment OpenFlange targets and
// pin-verified cross-repo federated OpenFlange targets against store indices.
type OpenFlangeResolver struct {
	idx openFlangeIndex
	reg *federation.Registry
}

// NewOpenFlangeResolver constructs a reusable OpenFlange target resolver over
// extracted stores and an optional offline federation registry.
func NewOpenFlangeResolver(stores []*store.Store, reg *federation.Registry) *OpenFlangeResolver {
	return &OpenFlangeResolver{
		idx: buildOpenFlangeIndex(stores),
		reg: reg,
	}
}

// Pins returns deduplicated declared repository pins discovered in OpenFlange nodes.
func (r *OpenFlangeResolver) Pins() []projectdef.RepoPin {
	if r == nil {
		return nil
	}
	return r.idx.flowPins
}

// LookupTarget resolves an OpenFlange URI (with any of the 5 fragment kinds) or
// short local pipe/port/flow/system reference, verifying pins via federation when external.
func (r *OpenFlangeResolver) LookupTarget(raw string) (node model.Node, isFederated bool, diags []federation.PinStatus, ok bool) {
	if r == nil {
		return model.Node{}, false, nil, false
	}
	if hasSymbolicHEADRef(raw) {
		diags = append(diags, federation.PinStatus{
			ExpectedPin: "HEAD",
			Status:      federation.StatusInvalidPin,
			Reason:      "symbolic ?ref=HEAD is not allowed in " + raw,
		})
		return model.Node{}, false, diags, false
	}
	var fedNodes []model.Node
	node, ok = r.idx.lookupPipeOrPortWithFederation(raw, r.reg, &fedNodes, &diags)
	return node, len(fedNodes) > 0, diags, ok
}

// ResolveOpenFlangeDirectivesAcrossStores resolves OpenFlange directive edges
// when source code and OpenFlange files reside in separate scope stores.
func ResolveOpenFlangeDirectivesAcrossStores(stores []*store.Store, refs []model.UnresolvedReference) ([]model.Edge, error) {
	edges, _, _, err := ResolveOpenFlangeDirectivesAcrossStoresWithFederation(stores, refs, nil)
	return edges, err
}

// ResolveOpenFlangeDirectivesAcrossStoresWithFederation resolves local cross-store
// and pin-verified federated OpenFlange/Meaning/Spec references.
func ResolveOpenFlangeDirectivesAcrossStoresWithFederation(
	stores []*store.Store,
	refs []model.UnresolvedReference,
	reg *federation.Registry,
) ([]model.Edge, []model.Node, []federation.PinStatus, error) {
	idx := buildOpenFlangeIndex(stores)
	if idx.err != nil {
		return nil, nil, nil, idx.err
	}
	var out []model.Edge
	var fedNodes []model.Node
	var diags []federation.PinStatus
	for _, ref := range refs {
		if !isOpenFlangeDirectiveRef(ref) {
			continue
		}
		if hasSymbolicHEADRef(ref.ReferenceName) {
			diags = append(diags, federation.PinStatus{
				ExpectedPin: "HEAD",
				Status:      federation.StatusInvalidPin,
				Reason:      "symbolic ?ref=HEAD is not allowed in " + ref.ReferenceName,
			})
			continue
		}
		var target model.Node
		var ok bool
		switch ref.ReferenceKind {
		case model.EdgeReferencesMeaning:
			target, ok = idx.lookupMeaningWithFederation(ref.ReferenceName, reg, &fedNodes, &diags)
		case model.EdgeReferencesSpec:
			target, ok = idx.lookupSpecWithFederation(ref.ReferenceName, ref.FilePath, nil, reg, &fedNodes, &diags)
		default:
			target, ok = idx.lookupPipeOrPortWithFederation(ref.ReferenceName, reg, &fedNodes, &diags)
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
	return out, fedNodes, diags, nil
}

func buildOpenFlangeIndex(stores []*store.Store) openFlangeIndex {
	idx := openFlangeIndex{
		ready:        true,
		pipes:        newIndexBucket(),
		systems:      newIndexBucket(),
		ports:        newIndexBucket(),
		flows:        newIndexBucket(),
		guarantees:   newIndexBucket(),
		expectations: newIndexBucket(),
		meaning:      newIndexBucket(),
		specAll:      newIndexBucket(),
	}
	for _, s := range stores {
		if s == nil {
			continue
		}
		nodes, err := s.AllNodes()
		if err != nil {
			idx.err = errors.Join(idx.err, err)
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
				if flowID, sysID, hasSys := strings.Cut(n.QualifiedName, "::"); hasSys {
					idx.systems.add(flowID+"#system:"+sysID, n)
					idx.systems.add(n.QualifiedName, n)
				} else {
					idx.systems.add(n.QualifiedName+"#system:"+n.Name, n)
					idx.systems.add(n.Name, n)
				}
				idx.flowPins = appendPinsUnique(idx.flowPins, extractPinsFromMeta(n.Metadata, "pins"))
				idx.meaningPins = appendPinsUnique(idx.meaningPins, extractPinsFromMeta(n.Metadata, "meaningPins"))
				idx.specPins = appendPinsUnique(idx.specPins, extractPinsFromMeta(n.Metadata, "specPins"))
			case model.KindFlowPort:
				idx.ports.add(n.QualifiedName, n)
				if flowID, after, ok := strings.Cut(n.QualifiedName, "::"); ok {
					idx.ports.add(after, n)
					idx.ports.add(flowID+"#port:"+after, n)
					idx.ports.add(flowID+"#port:"+n.Name, n)
					if pid, ok := n.Metadata["portID"].(string); ok && pid != "" {
						idx.ports.add(flowID+"#port:"+pid, n)
					}
				} else if ownerID, _, hasDot := strings.Cut(n.QualifiedName, "."); hasDot {
					idx.ports.add(ownerID+"#port:"+n.Name, n)
					if pid, ok := n.Metadata["portID"].(string); ok && pid != "" {
						idx.ports.add(ownerID+"#port:"+pid, n)
					}
				}
				idx.ports.add(n.Name, n)
				if pid, ok := n.Metadata["portID"].(string); ok && pid != "" {
					idx.ports.add(pid, n)
				}
			case model.KindFlow:
				idx.flows.add(n.QualifiedName, n)
				idx.flows.add(n.Name, n)
				for _, feID := range extractStringSliceMeta(n.Metadata, "flowEdgeIDs") {
					idx.flows.add(n.QualifiedName+"#flow:"+feID, n)
					idx.flows.add(feID, n)
				}
				idx.flowPins = appendPinsUnique(idx.flowPins, extractPinsFromMeta(n.Metadata, "pins"))
				idx.meaningPins = appendPinsUnique(idx.meaningPins, extractPinsFromMeta(n.Metadata, "meaningPins"))
				idx.specPins = appendPinsUnique(idx.specPins, extractPinsFromMeta(n.Metadata, "specPins"))
			case model.KindFlowContract:
				role, _ := n.Metadata["role"].(string)
				flowID := n.QualifiedName
				if before, _, ok := strings.Cut(n.QualifiedName, "::"); ok {
					flowID = before
				}
				fragKind := "guarantee"
				bucket := idx.guarantees
				if role == "expectations" {
					fragKind = "expectation"
					bucket = idx.expectations
				}
				if cid, ok := n.Metadata["contractID"].(string); ok && cid != "" {
					bucket.add(flowID+"#"+fragKind+":"+cid, n)
					bucket.add(cid, n)
				}
				for _, cid := range extractStringSliceMeta(n.Metadata, "clauseIDs") {
					bucket.add(flowID+"#"+fragKind+":"+cid, n)
					bucket.add(cid, n)
				}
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

func (idx openFlangeIndex) lookupPipeOrPortWithFederation(
	raw string,
	reg *federation.Registry,
	fedNodes *[]model.Node,
	diags *[]federation.PinStatus,
) (model.Node, bool) {
	target := strings.TrimSpace(raw)
	if target == "" {
		return model.Node{}, false
	}
	if strings.HasPrefix(strings.ToLower(target), "openflange://") || strings.HasPrefix(strings.ToLower(target), "openflange:/") {
		parsed, err := sourceref.ParseOpenFlangeTarget(target)
		if err != nil {
			return model.Node{}, false
		}
		if !parsed.IsLocal() {
			if reg == nil {
				if diags != nil {
					*diags = append(*diags, federation.PinStatus{
						Repo:        parsed.RepoIdentity(),
						ExpectedPin: parsed.Ref,
						Status:      federation.StatusInconclusiveOffline,
						Reason:      "cross-repo openflange target requires --repos / CODEGRAPH_REPOS",
					})
				}
				return model.Node{}, false
			}
			res, rerr := reg.ResolveOpenFlange(target, idx.flowPins)
			if rerr != nil {
				if res != nil && res.PinStatus.Status != "" && res.PinStatus.Status != federation.StatusVerified && diags != nil {
					*diags = append(*diags, res.PinStatus)
				}
				return model.Node{}, false
			}
			if res.PinStatus.Status != federation.StatusVerified {
				if diags != nil {
					*diags = append(*diags, res.PinStatus)
				}
				return model.Node{}, false
			}
			if res.Node != nil {
				if fedNodes != nil {
					*fedNodes = append(*fedNodes, *res.Node)
				}
				return *res.Node, true
			}
			return model.Node{}, false
		}
		return idx.lookupLocalOpenFlangeTarget(parsed)
	}
	return idx.lookupPipeOrPort(target)
}

func (idx openFlangeIndex) lookupLocalOpenFlangeTarget(t *sourceref.OpenFlangeTarget) (model.Node, bool) {
	if t == nil {
		return model.Node{}, false
	}
	switch t.FragmentKind {
	case sourceref.OpenFlangeFragmentNone:
		for _, b := range []indexBucket{idx.flows, idx.pipes, idx.systems} {
			if n, ok, amb := b.lookup(t.ID); amb {
				return model.Node{}, false
			} else if ok {
				return n, true
			}
		}
		return model.Node{}, false
	case sourceref.OpenFlangeFragmentSystem:
		for _, key := range []string{t.ID + "#system:" + t.FragmentID, t.ID + "::" + t.FragmentID} {
			if n, ok, amb := idx.systems.lookup(key); amb {
				return model.Node{}, false
			} else if ok {
				return n, true
			}
		}
		return model.Node{}, false
	case sourceref.OpenFlangeFragmentPort:
		for _, key := range []string{t.ID + "#port:" + t.FragmentID, t.ID + "::" + t.FragmentID} {
			if n, ok, amb := idx.ports.lookup(key); amb {
				return model.Node{}, false
			} else if ok {
				return n, true
			}
		}
		return model.Node{}, false
	case sourceref.OpenFlangeFragmentFlow:
		if n, ok, amb := idx.flows.lookup(t.ID + "#flow:" + t.FragmentID); amb {
			return model.Node{}, false
		} else if ok {
			return n, true
		}
		if t.ID == t.FragmentID {
			if n, ok, amb := idx.flows.lookup(t.ID); !amb && ok {
				return n, true
			}
		}
		return model.Node{}, false
	case sourceref.OpenFlangeFragmentGuarantee:
		if n, ok, amb := idx.guarantees.lookup(t.ID + "#guarantee:" + t.FragmentID); amb {
			return model.Node{}, false
		} else if ok {
			return n, true
		}
		return model.Node{}, false
	case sourceref.OpenFlangeFragmentExpectation:
		if n, ok, amb := idx.expectations.lookup(t.ID + "#expectation:" + t.FragmentID); amb {
			return model.Node{}, false
		} else if ok {
			return n, true
		}
		return model.Node{}, false
	default:
		return model.Node{}, false
	}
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
	if pipePart, fragPart, ok := strings.Cut(target, "#"); ok {
		for _, candidate := range []string{
			pipePart + "#" + fragPart,
			pipePart + ".outputs." + fragPart,
			pipePart + ".inputs." + fragPart,
		} {
			for _, b := range []indexBucket{idx.systems, idx.ports, idx.flows, idx.guarantees, idx.expectations} {
				if n, found, amb := b.lookup(candidate); amb {
					return model.Node{}, false
				} else if found {
					return n, true
				}
			}
		}
	}
	return model.Node{}, false
}

func (idx openFlangeIndex) lookupMeaningWithFederation(
	raw string,
	reg *federation.Registry,
	fedNodes *[]model.Node,
	diags *[]federation.PinStatus,
) (model.Node, bool) {
	target := strings.TrimSpace(raw)
	if target == "" {
		return model.Node{}, false
	}
	if strings.HasPrefix(strings.ToLower(target), "meaning://") {
		if parsed, err := sourceref.ParseMeaningTarget(target); err == nil {
			if !parsed.IsLocal() {
				if reg == nil {
					if diags != nil {
						*diags = append(*diags, federation.PinStatus{
							Repo:        parsed.RepoIdentity(),
							ExpectedPin: parsed.Ref,
							Status:      federation.StatusInconclusiveOffline,
							Reason:      "cross-repo meaning target requires --repos / CODEGRAPH_REPOS",
						})
					}
					return model.Node{}, false
				}
				res, rerr := reg.ResolveMeaning(target, idx.meaningPins)
				if rerr != nil || res.PinStatus.Status != federation.StatusVerified {
					if res != nil && res.PinStatus.Status != "" && res.PinStatus.Status != federation.StatusVerified && diags != nil {
						*diags = append(*diags, res.PinStatus)
					}
					return model.Node{}, false
				}
				if res.Node != nil {
					if fedNodes != nil {
						*fedNodes = append(*fedNodes, *res.Node)
					}
					return *res.Node, true
				}
				return model.Node{}, false
			}
			return idx.lookupMeaning(parsed.Concept)
		}
	}
	return idx.lookupMeaning(target)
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

func (idx openFlangeIndex) lookupSpecWithFederation(
	raw, fromPath string,
	specsCache *specsCoreIndex,
	reg *federation.Registry,
	fedNodes *[]model.Node,
	diags *[]federation.PinStatus,
) (model.Node, bool) {
	target := strings.TrimSpace(raw)
	if target == "" {
		return model.Node{}, false
	}
	if parsed, err := sourceref.ParseReference(target); err == nil && parsed.CrossRepoSuffix != "" {
		if reg == nil {
			if diags != nil {
				*diags = append(*diags, federation.PinStatus{
					Repo:        strings.TrimPrefix(parsed.CrossRepoSuffix, "@"),
					ExpectedPin: parsed.Ref,
					Status:      federation.StatusInconclusiveOffline,
					Reason:      "cross-repo spec target requires --repos / CODEGRAPH_REPOS",
				})
			}
			return model.Node{}, false
		}
		res, rerr := reg.ResolveSpec(target, idx.specPins)
		if rerr != nil || res.PinStatus.Status != federation.StatusVerified {
			if res != nil && res.PinStatus.Status != "" && res.PinStatus.Status != federation.StatusVerified && diags != nil {
				*diags = append(*diags, res.PinStatus)
			}
			return model.Node{}, false
		}
		if res.Node != nil {
			if fedNodes != nil {
				*fedNodes = append(*fedNodes, *res.Node)
			}
			return *res.Node, true
		}
		return model.Node{}, false
	}
	return idx.lookupSpec(target, fromPath, specsCache)
}

func (idx openFlangeIndex) lookupSpec(raw, fromPath string, specsCache *specsCoreIndex) (model.Node, bool) {
	target := strings.TrimSpace(raw)
	if parsed, err := sourceref.ParseReference(target); err == nil && parsed.CrossRepoSuffix == "" {
		target = parsed.ResolvedPath
		if parsed.Fragment != "" {
			target += "#" + parsed.Fragment
		}
	}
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

func hasSymbolicHEADRef(raw string) bool {
	low := strings.ToLower(raw)
	return strings.Contains(low, "?ref=head") || strings.Contains(low, "&ref=head")
}

func extractStringSliceMeta(meta map[string]any, key string) []string {
	if meta == nil {
		return nil
	}
	switch v := meta[key].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func extractPinsFromMeta(meta map[string]any, key string) []projectdef.RepoPin {
	if meta == nil {
		return nil
	}
	switch v := meta[key].(type) {
	case []projectdef.RepoPin:
		return v
	case []any:
		var out []projectdef.RepoPin
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			repo, _ := m["Repo"].(string)
			if repo == "" {
				repo, _ = m["repo"].(string)
			}
			ref, _ := m["Ref"].(string)
			if ref == "" {
				ref, _ = m["ref"].(string)
			}
			if repo != "" && ref != "" {
				out = append(out, projectdef.RepoPin{Repo: repo, Ref: ref})
			}
		}
		return out
	default:
		return nil
	}
}

func appendPinsUnique(dst, add []projectdef.RepoPin) []projectdef.RepoPin {
	for _, p := range add {
		if p.Repo == "" || p.Ref == "" {
			continue
		}
		dup := false
		for _, existing := range dst {
			if existing.Repo == p.Repo && existing.Ref == p.Ref {
				dup = true
				break
			}
		}
		if !dup {
			dst = append(dst, p)
		}
	}
	return dst
}
