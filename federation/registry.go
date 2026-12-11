// Package federation implements an explicit, offline, commit-pin-verified
// multi-repository registry configured solely via --repos or CODEGRAPH_REPOS.
package federation

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	meaning "github.com/meaninggraph/cli/pkg/meaning"
	modelspec "github.com/modelspec-org/cli/pkg/modelspec"
	"github.com/specscore/codegrapher/gitexec"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/openflange"
	"github.com/specscore/codegrapher/specdoc"
	"github.com/specscore/specscore-cli/pkg/feature"
	"github.com/specscore/specscore-cli/pkg/projectdef"
	"github.com/specscore/specscore-cli/pkg/sourceref"
)

// EnvRepos is the explicit environment variable configuring offline repository checkouts.
const EnvRepos = "CODEGRAPH_REPOS"

// VerificationStatus classifies the outcome of verifying a federated repository pin.
type VerificationStatus string

const (
	StatusVerified            VerificationStatus = "verified"
	StatusInconclusiveOffline VerificationStatus = "inconclusive_offline"
	StatusPinMismatch         VerificationStatus = "pin_mismatch"
	StatusInvalidPin          VerificationStatus = "invalid_pin"
)

// PinStatus records the git commit verification outcome for one federated repository reference.
type PinStatus struct {
	Repo        string             `json:"repo"`
	RepoDir     string             `json:"repoDir,omitempty"`
	ExpectedPin string             `json:"expectedPin,omitempty"`
	ActualHEAD  string             `json:"actualHead,omitempty"`
	Status      VerificationStatus `json:"status"`
	Reason      string             `json:"reason,omitempty"`
}

// ResolvedOpenFlange holds the pin-verified result of resolving a cross-repo openflange:// URI.
type ResolvedOpenFlange struct {
	Target          *sourceref.OpenFlangeTarget     `json:"target"`
	PinStatus       PinStatus                       `json:"pinStatus"`
	Document        *openflange.Document            `json:"document,omitempty"`
	Compat          *openflange.CompatibilityReport `json:"compat,omitempty"`
	FilePath        string                          `json:"filePath,omitempty"`
	FragmentMatched string                          `json:"fragmentMatched,omitempty"`
	Node            *model.Node                     `json:"node,omitempty"`
	Reason          string                          `json:"reason,omitempty"`
}

// ResolvedMeaning holds the pin-verified result of resolving a cross-repo meaning:// URI.
type ResolvedMeaning struct {
	Target    *sourceref.MeaningTarget `json:"target"`
	PinStatus PinStatus                `json:"pinStatus"`
	Concept   *meaning.Concept         `json:"concept,omitempty"`
	FilePath  string                   `json:"filePath,omitempty"`
	Node      *model.Node              `json:"node,omitempty"`
	Reason    string                   `json:"reason,omitempty"`
}

// ResolvedSpec holds the pin-verified result of resolving a cross-repo specscore:// URI.
type ResolvedSpec struct {
	Ref       *sourceref.Reference `json:"ref"`
	PinStatus PinStatus            `json:"pinStatus"`
	Doc       *specdoc.Doc         `json:"doc,omitempty"`
	FilePath  string               `json:"filePath,omitempty"`
	Node      *model.Node          `json:"node,omitempty"`
	Reason    string               `json:"reason,omitempty"`
}

// ResolvedModelSpec holds the pin-verified result of resolving a cross-repo modelspec:// URI.
type ResolvedModelSpec struct {
	Ref       meaning.ModelRef `json:"ref"`
	PinStatus PinStatus        `json:"pinStatus"`
	FilePath  string           `json:"filePath,omitempty"`
	Node      *model.Node      `json:"node,omitempty"`
	Reason    string           `json:"reason,omitempty"`
}

// CrossRepoFlowMatch describes a federated repository flow that references a target
// repository/flow/pipe/port as a downstream consumer or upstream producer.
type CrossRepoFlowMatch struct {
	Repo           string                          `json:"repo"`
	RepoDir        string                          `json:"repoDir"`
	FilePath       string                          `json:"filePath"`
	FlowID         string                          `json:"flowId"`
	MatchedTargets []string                        `json:"matchedTargets,omitempty"`
	PinStatus      PinStatus                       `json:"pinStatus"`
	Compat         *openflange.CompatibilityReport `json:"compat,omitempty"`
	Document       *openflange.Document            `json:"-"`
}

// Registry maps explicitly configured repository identities (<org/repo> or
// <host/org/repo>) to local checkouts and verifies commit pins before reading
// cross-repo OpenFlange, SpecsCore, MeaningGraph, or ModelSpec artifacts.
type Registry struct {
	mu      sync.RWMutex
	entries map[string]string // normalized repo key -> abs dir path

	headCache      map[string]headLookup
	openflangeDocs map[string][]*openflange.Document
	meaningGraphs  map[string][]*meaning.Graph
	modelCache     map[string][]*modelspec.Model
}

type headLookup struct {
	head string
	err  error
}

// NewRegistry creates a Registry from explicit repo -> local directory mappings.
func NewRegistry(entries map[string]string) (*Registry, error) {
	reg := &Registry{
		entries:        make(map[string]string, len(entries)),
		headCache:      make(map[string]headLookup),
		openflangeDocs: make(map[string][]*openflange.Document),
		meaningGraphs:  make(map[string][]*meaning.Graph),
		modelCache:     make(map[string][]*modelspec.Model),
	}
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, rawKey := range keys {
		if err := reg.Add(rawKey, entries[rawKey]); err != nil {
			return nil, err
		}
	}
	return reg, nil
}

// NewRegistryFromFlags parses explicit --repos flag entries (or CODEGRAPH_REPOS
// when flagSpecs is empty). Returns nil without error when neither is set.
func NewRegistryFromFlags(flagSpecs []string, envVal string) (*Registry, error) {
	specs := normalizeSpecInputs(flagSpecs, envVal)
	if len(specs) == 0 {
		return nil, nil
	}
	parsed, err := ParseRepoSpecs(specs)
	if err != nil {
		return nil, err
	}
	return NewRegistry(parsed)
}

// NewRegistryFromAny parses an MCP `repos` argument (map, slice, or string) with
// fallback to CODEGRAPH_REPOS. Returns nil without error when neither is set.
func NewRegistryFromAny(arg any, envVal string) (*Registry, error) {
	if arg == nil {
		return NewRegistryFromFlags(nil, envVal)
	}
	switch v := arg.(type) {
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return NewRegistryFromFlags(nil, envVal)
		}
		return NewRegistryFromFlags([]string{trimmed}, "")
	case []string:
		if len(v) == 0 {
			return NewRegistryFromFlags(nil, envVal)
		}
		return NewRegistryFromFlags(v, "")
	case []any:
		if len(v) == 0 {
			return NewRegistryFromFlags(nil, envVal)
		}
		specs := make([]string, 0, len(v))
		for i, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("federation: repos[%d] must be a string", i)
			}
			specs = append(specs, s)
		}
		return NewRegistryFromFlags(specs, "")
	case map[string]string:
		if len(v) == 0 {
			return NewRegistryFromFlags(nil, envVal)
		}
		return NewRegistry(v)
	case map[string]any:
		if len(v) == 0 {
			return NewRegistryFromFlags(nil, envVal)
		}
		m := make(map[string]string, len(v))
		for k, val := range v {
			s, ok := val.(string)
			if !ok {
				return nil, fmt.Errorf("federation: repos[%q] path must be a string", k)
			}
			m[k] = s
		}
		return NewRegistry(m)
	default:
		return nil, fmt.Errorf("federation: unsupported repos value type %T", arg)
	}
}

func normalizeSpecInputs(flagSpecs []string, envVal string) []string {
	var out []string
	for _, raw := range flagSpecs {
		for _, part := range strings.Split(raw, ",") {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
	}
	if len(out) > 0 {
		return out
	}
	for _, part := range strings.Split(envVal, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ParseRepoSpecs parses `<org/repo>=<path>` or `<host/org/repo>=<path>` specs.
func ParseRepoSpecs(specs []string) (map[string]string, error) {
	out := make(map[string]string, len(specs))
	for _, raw := range specs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		k, v, ok := strings.Cut(trimmed, "=")
		if !ok {
			return nil, fmt.Errorf("federation: invalid repo spec %q: expected <org/repo>=<path>", raw)
		}
		normKey, err := normalizeRepoKey(k)
		if err != nil {
			return nil, fmt.Errorf("federation: invalid repo spec %q: %w", raw, err)
		}
		pathVal := strings.TrimSpace(v)
		if pathVal == "" {
			return nil, fmt.Errorf("federation: invalid repo spec %q: empty path", raw)
		}
		absPath, err := filepath.Abs(pathVal)
		if err != nil {
			return nil, fmt.Errorf("federation: invalid path %q: %w", pathVal, err)
		}
		absPath = filepath.Clean(absPath)
		if prev, dup := out[normKey]; dup && prev != absPath {
			return nil, fmt.Errorf("federation: conflicting paths for repo %q (%s vs %s)", normKey, prev, absPath)
		}
		out[normKey] = absPath
	}
	return out, nil
}

// Add validates and registers a single repo -> path mapping.
func (r *Registry) Add(repoKey, pathVal string) error {
	normKey, err := normalizeRepoKey(repoKey)
	if err != nil {
		return err
	}
	p := strings.TrimSpace(pathVal)
	if p == "" {
		return fmt.Errorf("federation: empty path for repo %q", repoKey)
	}
	absPath, err := filepath.Abs(p)
	if err != nil {
		return fmt.Errorf("federation: invalid path %q: %w", p, err)
	}
	absPath = filepath.Clean(absPath)

	r.mu.Lock()
	defer r.mu.Unlock()
	if prev, dup := r.entries[normKey]; dup && prev != absPath {
		return fmt.Errorf("federation: conflicting paths for repo %q (%s vs %s)", normKey, prev, absPath)
	}
	r.entries[normKey] = absPath
	return nil
}

// Entries returns a copy of the configured repo -> path map.
func (r *Registry) Entries() map[string]string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]string, len(r.entries))
	for k, v := range r.entries {
		out[k] = v
	}
	return out
}

// Fingerprint returns a deterministic digest capturing all configured repo mappings
// and their current git HEAD revisions for intelligence cache invalidation.
func (r *Registry) Fingerprint() string {
	if r == nil {
		return ""
	}
	r.mu.RLock()
	keys := make([]string, 0, len(r.entries))
	entries := make(map[string]string, len(r.entries))
	for k, v := range r.entries {
		keys = append(keys, k)
		entries[k] = v
	}
	r.mu.RUnlock()
	if len(keys) == 0 {
		return ""
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		dir := entries[k]
		head, _ := r.gitHEAD(dir)
		_, _ = fmt.Fprintf(h, "%s=%s@%s\n", k, dir, head)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func normalizeRepoKey(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	s = strings.ReplaceAll(s, "\\", "/")
	s = strings.Trim(s, "/")
	if s == "" {
		return "", fmt.Errorf("empty repository identity")
	}
	parts := strings.Split(s, "/")
	if len(parts) != 2 && len(parts) != 3 {
		return "", fmt.Errorf("repository %q must be <org>/<repo> or <host>/<org>/<repo>", raw)
	}
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." || strings.ContainsAny(seg, "?#:@% ") {
			return "", fmt.Errorf("unsafe repository segment %q in %q", seg, raw)
		}
	}
	if len(parts) == 3 {
		parts[0] = strings.ToLower(parts[0])
	}
	return strings.Join(parts, "/"), nil
}

// Lookup locates a repository directory for repoIdentity (`org/repo` or `host/org/repo`).
func (r *Registry) Lookup(repoIdentity string) (matchedKey, repoDir string, found, ambiguous bool, err error) {
	if r == nil {
		return "", "", false, false, nil
	}
	norm, err := normalizeRepoKey(repoIdentity)
	if err != nil {
		return "", "", false, false, err
	}

	r.mu.RLock()
	defer r.mu.RUnlock()

	if dir, ok := r.entries[norm]; ok {
		return norm, dir, true, false, nil
	}

	parts := strings.Split(norm, "/")
	if len(parts) == 3 {
		short := parts[1] + "/" + parts[2]
		if dir, ok := r.entries[short]; ok {
			return short, dir, true, false, nil
		}
		return "", "", false, false, nil
	}

	// 2-segment query: check 3-segment entries ending with /org/repo.
	suffix := "/" + norm
	var matches []string
	for k := range r.entries {
		if strings.HasSuffix(k, suffix) {
			matches = append(matches, k)
		}
	}
	sort.Strings(matches)
	if len(matches) == 1 {
		k := matches[0]
		return k, r.entries[k], true, false, nil
	}
	if len(matches) > 1 {
		return "", "", false, true, fmt.Errorf("ambiguous repository %q matches %v", repoIdentity, matches)
	}
	return "", "", false, false, nil
}

// VerifyPin verifies that repoIdentity is mapped in the registry and its local
// git HEAD commit SHA matches expectedPin. Symbolic "HEAD" pins are rejected
// and mismatched local HEADs never silently match.
func (r *Registry) VerifyPin(repoIdentity, expectedPin string) PinStatus {
	pin := strings.TrimSpace(expectedPin)
	if strings.EqualFold(pin, "HEAD") {
		return PinStatus{
			Repo:        repoIdentity,
			ExpectedPin: expectedPin,
			Status:      StatusInvalidPin,
			Reason:      fmt.Sprintf("symbolic ref %q for %s is not allowed; pin an immutable commit", expectedPin, repoIdentity),
		}
	}
	if pin == "" {
		return PinStatus{
			Repo:   repoIdentity,
			Status: StatusInconclusiveOffline,
			Reason: fmt.Sprintf("missing commit pin for cross-repo reference to %s", repoIdentity),
		}
	}
	if r == nil {
		return PinStatus{
			Repo:        repoIdentity,
			ExpectedPin: pin,
			Status:      StatusInconclusiveOffline,
			Reason:      fmt.Sprintf("repository %q is unmapped (no --repos / CODEGRAPH_REPOS configured)", repoIdentity),
		}
	}

	_, dir, found, ambiguous, err := r.Lookup(repoIdentity)
	if err != nil {
		return PinStatus{
			Repo:        repoIdentity,
			ExpectedPin: pin,
			Status:      StatusInconclusiveOffline,
			Reason:      err.Error(),
		}
	}
	if ambiguous {
		return PinStatus{
			Repo:        repoIdentity,
			ExpectedPin: pin,
			Status:      StatusInconclusiveOffline,
			Reason:      fmt.Sprintf("repository %q is ambiguous across configured mappings", repoIdentity),
		}
	}
	if !found {
		return PinStatus{
			Repo:        repoIdentity,
			ExpectedPin: pin,
			Status:      StatusInconclusiveOffline,
			Reason:      fmt.Sprintf("repository %q is not mapped in --repos / CODEGRAPH_REPOS (offline federation)", repoIdentity),
		}
	}

	info, statErr := os.Stat(dir)
	if statErr != nil || !info.IsDir() {
		return PinStatus{
			Repo:        repoIdentity,
			RepoDir:     dir,
			ExpectedPin: pin,
			Status:      StatusInconclusiveOffline,
			Reason:      fmt.Sprintf("mapped directory %q for %s is unavailable", dir, repoIdentity),
		}
	}

	head, headErr := r.gitHEAD(dir)
	if headErr != nil || head == "" {
		return PinStatus{
			Repo:        repoIdentity,
			RepoDir:     dir,
			ExpectedPin: pin,
			Status:      StatusInconclusiveOffline,
			Reason:      fmt.Sprintf("cannot read git HEAD in %s for %s: %v", dir, repoIdentity, headErr),
		}
	}

	want, resolveErr := gitResolveCommit(dir, pin)
	if resolveErr != nil {
		return PinStatus{
			Repo:        repoIdentity,
			RepoDir:     dir,
			ExpectedPin: pin,
			ActualHEAD:  head,
			Status:      StatusPinMismatch,
			Reason:      fmt.Sprintf("pin mismatch for %s: expected commit %s (not present in %s), local HEAD is %s", repoIdentity, pin, dir, head),
		}
	}
	if head != want {
		return PinStatus{
			Repo:        repoIdentity,
			RepoDir:     dir,
			ExpectedPin: pin,
			ActualHEAD:  head,
			Status:      StatusPinMismatch,
			Reason:      fmt.Sprintf("pin mismatch for %s: expected %s (%s), but local checkout %s is at HEAD %s", repoIdentity, pin, want, dir, head),
		}
	}

	return PinStatus{
		Repo:        repoIdentity,
		RepoDir:     dir,
		ExpectedPin: pin,
		ActualHEAD:  head,
		Status:      StatusVerified,
	}
}

func (r *Registry) gitHEAD(dir string) (string, error) {
	r.mu.RLock()
	cached, ok := r.headCache[dir]
	r.mu.RUnlock()
	if ok {
		return cached.head, cached.err
	}

	head, err := gitResolveCommit(dir, "HEAD")
	r.mu.Lock()
	r.headCache[dir] = headLookup{head: head, err: err}
	r.mu.Unlock()
	return head, err
}

func gitResolveCommit(dir, rev string) (string, error) {
	target := rev
	if !strings.EqualFold(rev, "HEAD") && !strings.HasSuffix(rev, "^{commit}") {
		target = rev + "^{commit}"
	}
	out, err := gitexec.Command(dir, "rev-parse", "--verify", "--end-of-options", target).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// RepoPinMatch resolves the effective pin for repoIdentity from an inline ?ref=
// and configured RepoPin entries, rejecting HEAD and conflicting pins.
func RepoPinMatch(repoIdentity, inlineRef string, pins []projectdef.RepoPin) (string, *PinStatus) {
	inline := strings.TrimSpace(inlineRef)
	if strings.EqualFold(inline, "HEAD") {
		st := PinStatus{
			Repo:        repoIdentity,
			ExpectedPin: inlineRef,
			Status:      StatusInvalidPin,
			Reason:      fmt.Sprintf("symbolic ?ref=%s is not allowed for %s; pin an immutable commit", inlineRef, repoIdentity),
		}
		return "", &st
	}

	var matchedPin string
	for _, p := range pins {
		if strings.EqualFold(strings.TrimSpace(p.Ref), "HEAD") {
			st := PinStatus{
				Repo:        repoIdentity,
				ExpectedPin: p.Ref,
				Status:      StatusInvalidPin,
				Reason:      fmt.Sprintf("symbolic pin ref %q is not allowed for %s; pin an immutable commit", p.Ref, repoIdentity),
			}
			return "", &st
		}
		if repoIdentitiesMatch(p.Repo, repoIdentity) {
			if matchedPin != "" && matchedPin != strings.TrimSpace(p.Ref) {
				st := PinStatus{
					Repo:        repoIdentity,
					ExpectedPin: p.Ref,
					Status:      StatusPinMismatch,
					Reason:      fmt.Sprintf("conflicting pins for %s (%s vs %s)", repoIdentity, matchedPin, p.Ref),
				}
				return "", &st
			}
			matchedPin = strings.TrimSpace(p.Ref)
		}
	}

	if inline != "" && matchedPin != "" && !pinsEquivalent(inline, matchedPin) {
		st := PinStatus{
			Repo:        repoIdentity,
			ExpectedPin: inline,
			ActualHEAD:  matchedPin,
			Status:      StatusPinMismatch,
			Reason:      fmt.Sprintf("inline ?ref=%s disagrees with configured pin %s for %s", inline, matchedPin, repoIdentity),
		}
		return "", &st
	}

	if inline != "" {
		return inline, nil
	}
	return matchedPin, nil
}

func pinsEquivalent(a, b string) bool {
	if a == b {
		return true
	}
	if len(a) >= 7 && len(b) >= 7 {
		return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
	}
	return false
}

func repoIdentitiesMatch(a, b string) bool {
	na, errA := normalizeRepoKey(a)
	nb, errB := normalizeRepoKey(b)
	if errA != nil || errB != nil {
		return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
	}
	if na == nb {
		return true
	}
	pa := strings.Split(na, "/")
	pb := strings.Split(nb, "/")
	if len(pa) == 2 && len(pb) == 3 {
		return pa[0] == pb[1] && pa[1] == pb[2]
	}
	if len(pa) == 3 && len(pb) == 2 {
		return pa[1] == pb[0] && pa[2] == pb[1]
	}
	return false
}

// ResolveOpenFlange verifies the target repo pin and resolves an openflange://
// URI (and optional #system:, #port:, #flow:, #guarantee:, #expectation: fragment).
func (r *Registry) ResolveOpenFlange(rawURI string, pins []projectdef.RepoPin) (*ResolvedOpenFlange, error) {
	target, err := sourceref.ParseOpenFlangeTarget(strings.TrimSpace(rawURI))
	if err != nil {
		return &ResolvedOpenFlange{
			PinStatus: PinStatus{Status: StatusInvalidPin, Reason: err.Error()},
			Reason:    err.Error(),
		}, err
	}
	if target.IsLocal() {
		return nil, fmt.Errorf("federation: %q is a same-repository target", rawURI)
	}

	repoID := target.RepoIdentity()
	pin, conflict := RepoPinMatch(repoID, target.Ref, pins)
	if conflict != nil {
		return &ResolvedOpenFlange{
			Target:    target,
			PinStatus: *conflict,
			Reason:    conflict.Reason,
		}, nil
	}

	status := r.VerifyPin(repoID, pin)
	if status.Status != StatusVerified {
		return &ResolvedOpenFlange{
			Target:    target,
			PinStatus: status,
			Reason:    status.Reason,
		}, nil
	}

	docs, err := r.loadOpenFlangeDocs(status.RepoDir)
	if err != nil {
		return nil, err
	}
	var matched []*openflange.Document
	for _, d := range docs {
		if d.ID == target.ID {
			matched = append(matched, d)
		}
	}
	if len(matched) == 0 {
		msg := fmt.Sprintf("openflange target %q not found in %s@%s", target.ID, repoID, status.ActualHEAD)
		return &ResolvedOpenFlange{Target: target, PinStatus: status, Reason: msg}, fmt.Errorf("%s", msg)
	}
	if len(matched) > 1 {
		msg := fmt.Sprintf("ambiguous openflange target %q in %s@%s (%d docs)", target.ID, repoID, status.ActualHEAD, len(matched))
		return &ResolvedOpenFlange{Target: target, PinStatus: status, Reason: msg}, fmt.Errorf("%s", msg)
	}

	doc := matched[0]
	fragMatched, fragErr := matchOpenFlangeFragment(doc, target.FragmentKind, target.FragmentID)
	if fragErr != nil {
		return &ResolvedOpenFlange{Target: target, PinStatus: status, Document: doc, FilePath: doc.Path, Reason: fragErr.Error()}, fragErr
	}

	var compat *openflange.CompatibilityReport
	if doc.Flow != nil {
		compat = openflange.AnalyzeFlowCompatibility(doc.Flow)
	}

	node := buildFederatedOpenFlangeNode(repoID, status, doc, target, fragMatched, compat)
	return &ResolvedOpenFlange{
		Target:          target,
		PinStatus:       status,
		Document:        doc,
		Compat:          compat,
		FilePath:        doc.Path,
		FragmentMatched: fragMatched,
		Node:            node,
	}, nil
}

func matchOpenFlangeFragment(doc *openflange.Document, kind sourceref.OpenFlangeFragmentKind, fragID string) (string, error) {
	if doc == nil {
		return "", fmt.Errorf("nil openflange document")
	}
	switch kind {
	case sourceref.OpenFlangeFragmentNone:
		return doc.ID, nil
	case sourceref.OpenFlangeFragmentSystem:
		if doc.Flow != nil {
			if _, ok := doc.Flow.Nodes[fragID]; ok {
				return doc.ID + "::" + fragID, nil
			}
		}
		if doc.Pipe != nil && doc.Pipe.ID == fragID {
			return doc.Pipe.ID, nil
		}
		return "", fmt.Errorf("openflange system %q not found in %s", fragID, doc.ID)
	case sourceref.OpenFlangeFragmentPort:
		if doc.Flow != nil {
			if parts := strings.Split(fragID, "."); len(parts) == 3 && (parts[1] == "inputs" || parts[1] == "outputs") {
				if n, ok := doc.Flow.Nodes[parts[0]]; ok {
					ports := n.Inputs
					if parts[1] == "outputs" {
						ports = n.Outputs
					}
					if _, exists := ports[parts[2]]; exists {
						return doc.ID + "::" + fragID, nil
					}
				}
				return "", fmt.Errorf("openflange port %q not found in %s", fragID, doc.ID)
			}
			var matches []string
			checkPorts := func(prefix string, dir string, m map[string]openflange.FlowPort) {
				for k, p := range m {
					if k == fragID || p.ID == fragID {
						matches = append(matches, prefix+"."+dir+"."+k)
					}
				}
			}
			checkPorts(doc.ID, "inputs", doc.Flow.Inputs)
			checkPorts(doc.ID, "outputs", doc.Flow.Outputs)
			for nid, n := range doc.Flow.Nodes {
				checkPorts(doc.ID+"::"+nid, "inputs", n.Inputs)
				checkPorts(doc.ID+"::"+nid, "outputs", n.Outputs)
			}
			if len(matches) == 1 {
				return matches[0], nil
			}
			if len(matches) > 1 {
				return "", fmt.Errorf("ambiguous openflange port %q in %s (%d matches)", fragID, doc.ID, len(matches))
			}
		}
		return "", fmt.Errorf("openflange port %q not found in %s", fragID, doc.ID)
	case sourceref.OpenFlangeFragmentFlow:
		if doc.Flow != nil {
			for _, fe := range doc.Flow.ResolvedEdges {
				if fe.ID == fragID {
					return doc.ID + "#flow:" + fragID, nil
				}
			}
			for _, fe := range doc.Flow.Flows {
				if fe.ID == fragID {
					return doc.ID + "#flow:" + fragID, nil
				}
			}
		}
		return "", fmt.Errorf("openflange flow %q not found in %s", fragID, doc.ID)
	case sourceref.OpenFlangeFragmentGuarantee:
		matches := findContractClauseMatches(doc, "guarantees", fragID)
		if len(matches) == 1 {
			return matches[0], nil
		}
		if len(matches) > 1 {
			return "", fmt.Errorf("ambiguous openflange guarantee %q in %s (%d matches)", fragID, doc.ID, len(matches))
		}
		return "", fmt.Errorf("openflange guarantee %q not found in %s", fragID, doc.ID)
	case sourceref.OpenFlangeFragmentExpectation:
		matches := findContractClauseMatches(doc, "expectations", fragID)
		if len(matches) == 1 {
			return matches[0], nil
		}
		if len(matches) > 1 {
			return "", fmt.Errorf("ambiguous openflange expectation %q in %s (%d matches)", fragID, doc.ID, len(matches))
		}
		return "", fmt.Errorf("openflange expectation %q not found in %s", fragID, doc.ID)
	default:
		return "", fmt.Errorf("unsupported openflange fragment kind %q", kind)
	}
}

func findContractClauseMatches(doc *openflange.Document, role, id string) []string {
	var matches []string
	checkContract := func(owner string, c openflange.SemanticContract) {
		if c.ID == id {
			matches = append(matches, owner+"::"+role+"#"+id)
		}
		for _, dimID := range c.DimensionIDs {
			if dimID == id {
				matches = append(matches, owner+"::"+role+"#"+id)
			}
		}
		for _, bi := range c.BusinessInvariants {
			if bi.ID == id {
				matches = append(matches, owner+"::"+role+"#"+id)
			}
		}
	}
	checkPort := func(owner string, p openflange.FlowPort) {
		if role == "guarantees" {
			checkContract(owner, p.Guarantees)
		} else {
			checkContract(owner, p.Expectations)
		}
	}
	if doc.Pipe != nil {
		if role == "guarantees" {
			checkContract(doc.Pipe.ID, doc.Pipe.Guarantees)
		} else {
			checkContract(doc.Pipe.ID, doc.Pipe.Expectations)
		}
	}
	if doc.Flow != nil {
		for k, p := range doc.Flow.Inputs {
			checkPort(doc.ID+".inputs."+k, p)
		}
		for k, p := range doc.Flow.Outputs {
			checkPort(doc.ID+".outputs."+k, p)
		}
		for nid, n := range doc.Flow.Nodes {
			if role == "guarantees" {
				checkContract(doc.ID+"::"+nid, n.Guarantees)
			} else {
				checkContract(doc.ID+"::"+nid, n.Expectations)
			}
			for k, p := range n.Inputs {
				checkPort(doc.ID+"::"+nid+".inputs."+k, p)
			}
			for k, p := range n.Outputs {
				checkPort(doc.ID+"::"+nid+".outputs."+k, p)
			}
		}
	}
	return matches
}

func buildFederatedOpenFlangeNode(repoID string, status PinStatus, doc *openflange.Document, target *sourceref.OpenFlangeTarget, fragMatched string, compat *openflange.CompatibilityReport) *model.Node {
	kind := model.KindFlow
	if doc.Kind == openflange.DocKindPipe || target.FragmentKind == sourceref.OpenFlangeFragmentSystem {
		kind = model.KindFlowPipe
	} else if target.FragmentKind == sourceref.OpenFlangeFragmentPort {
		kind = model.KindFlowPort
	} else if target.FragmentKind == sourceref.OpenFlangeFragmentGuarantee || target.FragmentKind == sourceref.OpenFlangeFragmentExpectation {
		kind = model.KindFlowContract
	}
	name := doc.ID
	if target.FragmentID != "" {
		name = target.FragmentID
	}
	qual := target.Canonical()
	filePath := repoID + "/" + strings.TrimPrefix(filepath.ToSlash(doc.Path), "/")
	meta := map[string]any{
		"federated":       true,
		"repo":            repoID,
		"filePath":        doc.Path,
		"verifiedCommit":  status.ActualHEAD,
		"pinVerification": status,
		"canonicalURI":    qual,
		"fragmentMatched": fragMatched,
		"flowId":          doc.ID,
	}
	if compat != nil {
		meta["edgesAnalyzed"] = compat.EdgesAnalyzed
		meta["compatible"] = compat.Compatible
		meta["criticalBreaks"] = compat.CriticalBreaks
		meta["undeclaredAssumptions"] = compat.UndeclaredAssumptions
	}
	return &model.Node{
		ID:            model.GenerateNodeID(filePath, kind, qual, 1),
		Kind:          kind,
		Name:          name,
		QualifiedName: qual,
		FilePath:      filePath,
		Language:      model.LangOpenFlange,
		StartLine:     1,
		EndLine:       1,
		Docstring:     doc.Description,
		Signature:     doc.Spec,
		Metadata:      meta,
	}
}

// ResolveMeaning verifies the target repo pin and resolves a cross-repo meaning:// URI.
func (r *Registry) ResolveMeaning(rawURI string, pins []projectdef.RepoPin) (*ResolvedMeaning, error) {
	target, err := sourceref.ParseMeaningTarget(strings.TrimSpace(rawURI))
	if err != nil {
		return &ResolvedMeaning{
			PinStatus: PinStatus{Status: StatusInvalidPin, Reason: err.Error()},
			Reason:    err.Error(),
		}, err
	}
	if target.IsLocal() {
		return nil, fmt.Errorf("federation: %q is a same-repository meaning target", rawURI)
	}

	repoID := target.RepoIdentity()
	pin, conflict := RepoPinMatch(repoID, target.Ref, pins)
	if conflict != nil {
		return &ResolvedMeaning{
			Target:    target,
			PinStatus: *conflict,
			Reason:    conflict.Reason,
		}, nil
	}

	status := r.VerifyPin(repoID, pin)
	if status.Status != StatusVerified {
		return &ResolvedMeaning{
			Target:    target,
			PinStatus: status,
			Reason:    status.Reason,
		}, nil
	}

	graphs, err := r.loadMeaningGraphs(status.RepoDir)
	if err != nil {
		return nil, err
	}
	for _, g := range graphs {
		for _, f := range g.Files {
			for i := range f.Concepts {
				c := f.Concepts[i]
				if c.ID == target.Concept {
					relPath, _ := filepath.Rel(status.RepoDir, f.Path)
					relPath = filepath.ToSlash(relPath)
					filePath := repoID + "/" + strings.TrimPrefix(relPath, "/")
					var words []string
					for _, l := range c.Labels {
						words = append(words, l)
					}
					for _, syns := range c.Synonyms {
						words = append(words, syns...)
					}
					sort.Strings(words)
					node := &model.Node{
						ID:            model.GenerateNodeID(filePath, model.KindMeaningConcept, target.Canonical(), max(1, c.Line)),
						Kind:          model.KindMeaningConcept,
						Name:          c.ID,
						QualifiedName: target.Canonical(),
						FilePath:      filePath,
						Language:      model.LangMeaningGraph,
						StartLine:     max(1, c.Line),
						EndLine:       max(1, c.Line),
						Docstring:     strings.Join(words, " "),
						Metadata: map[string]any{
							"federated":       true,
							"repo":            repoID,
							"verifiedCommit":  status.ActualHEAD,
							"pinVerification": status,
							"canonicalURI":    target.Canonical(),
							"semanticId":      c.ID,
							"labels":          c.Labels,
							"synonyms":        c.Synonyms,
						},
					}
					return &ResolvedMeaning{
						Target:    target,
						PinStatus: status,
						Concept:   c,
						FilePath:  relPath,
						Node:      node,
					}, nil
				}
			}
		}
	}

	msg := fmt.Sprintf("meaning concept %q not found in %s@%s", target.Concept, repoID, status.ActualHEAD)
	return &ResolvedMeaning{Target: target, PinStatus: status, Reason: msg}, fmt.Errorf("%s", msg)
}

var symbolicHEADRefQuery = regexp.MustCompile(`(?i)[?&]ref=HEAD(?:$|[&#])`)

// ResolveSpec verifies the target repo pin and resolves a cross-repo specscore://
// or https://specscore.org/ reference (including #req: and #ac: fragments).
func (r *Registry) ResolveSpec(rawURI string, pins []projectdef.RepoPin) (*ResolvedSpec, error) {
	trimmed := strings.TrimSpace(rawURI)
	if symbolicHEADRefQuery.MatchString(trimmed) {
		err := fmt.Errorf("symbolic ?ref=HEAD is not allowed in %q; pin an immutable commit", rawURI)
		return &ResolvedSpec{
			PinStatus: PinStatus{Status: StatusInvalidPin, Reason: err.Error()},
			Reason:    err.Error(),
		}, err
	}
	parsed, err := sourceref.ParseReference(trimmed)
	if err != nil {
		return &ResolvedSpec{
			PinStatus: PinStatus{Status: StatusInvalidPin, Reason: err.Error()},
			Reason:    err.Error(),
		}, err
	}
	if parsed.CrossRepoSuffix == "" {
		return nil, fmt.Errorf("federation: %q is a same-repository spec reference", rawURI)
	}
	if strings.EqualFold(strings.TrimSpace(parsed.Ref), "HEAD") {
		err := fmt.Errorf("symbolic ?ref=%s is not allowed in %q; pin an immutable commit", parsed.Ref, rawURI)
		return &ResolvedSpec{
			Ref:       parsed,
			PinStatus: PinStatus{Status: StatusInvalidPin, ExpectedPin: parsed.Ref, Reason: err.Error()},
			Reason:    err.Error(),
		}, err
	}

	repoID := strings.TrimPrefix(parsed.CrossRepoSuffix, "@")
	pin, conflict := RepoPinMatch(repoID, parsed.Ref, pins)
	if conflict != nil {
		return &ResolvedSpec{
			Ref:       parsed,
			PinStatus: *conflict,
			Reason:    conflict.Reason,
		}, nil
	}

	status := r.VerifyPin(repoID, pin)
	if status.Status != StatusVerified {
		return &ResolvedSpec{
			Ref:       parsed,
			PinStatus: status,
			Reason:    status.Reason,
		}, nil
	}

	relPath, data, readErr := readSpecArtifactFile(status.RepoDir, parsed.ResolvedPath)
	if readErr != nil {
		msg := fmt.Sprintf("spec artifact %q not found in %s@%s: %v", parsed.ResolvedPath, repoID, status.ActualHEAD, readErr)
		return &ResolvedSpec{Ref: parsed, PinStatus: status, Reason: msg}, fmt.Errorf("%s", msg)
	}
	if err := validateSpecFragment(string(data), parsed.Fragment); err != nil {
		return &ResolvedSpec{Ref: parsed, PinStatus: status, FilePath: relPath, Reason: err.Error()}, err
	}

	doc, _ := specdoc.ParseContent(relPath, data)
	kind := model.KindFeature
	name := parsed.ResolvedPath
	sig := ""
	if doc != nil {
		if doc.Slug != "" {
			name = doc.Slug
		}
		switch doc.Kind {
		case specdoc.KindIdea:
			kind = model.KindIdea
		case specdoc.KindPlan:
			kind = model.KindPlan
		}
		if doc.Status != "" {
			sig = "status " + doc.Status
		}
	}
	filePath := repoID + "/" + strings.TrimPrefix(filepath.ToSlash(relPath), "/")
	node := &model.Node{
		ID:            model.GenerateNodeID(filePath, kind, parsed.Canonical(), 1),
		Kind:          kind,
		Name:          name,
		QualifiedName: parsed.Canonical(),
		FilePath:      filePath,
		Language:      model.LangSpecsCore,
		StartLine:     1,
		EndLine:       1,
		Signature:     sig,
		Metadata: map[string]any{
			"federated":       true,
			"repo":            repoID,
			"verifiedCommit":  status.ActualHEAD,
			"pinVerification": status,
			"canonicalURI":    parsed.Canonical(),
		},
	}

	return &ResolvedSpec{
		Ref:       parsed,
		PinStatus: status,
		Doc:       doc,
		FilePath:  relPath,
		Node:      node,
	}, nil
}

func readSpecArtifactFile(repoDir, resolvedPath string) (string, []byte, error) {
	cleanRel := filepath.ToSlash(filepath.Clean(resolvedPath))
	candidates := []string{
		cleanRel,
		filepath.ToSlash(filepath.Join(cleanRel, "README.md")),
		cleanRel + ".md",
	}
	for _, rel := range candidates {
		full := filepath.Join(repoDir, filepath.FromSlash(rel))
		r, err := filepath.Rel(repoDir, full)
		if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			continue
		}
		if data, err := os.ReadFile(full); err == nil {
			return rel, data, nil
		}
	}
	return "", nil, fmt.Errorf("missing %s", resolvedPath)
}

func validateSpecFragment(content, fragment string) error {
	if fragment == "" {
		return nil
	}
	colon := strings.IndexByte(fragment, ':')
	if colon <= 0 {
		return fmt.Errorf("unsupported spec fragment %q", fragment)
	}
	kind := strings.ToLower(fragment[:colon])
	id := fragment[colon+1:]
	switch kind {
	case "req":
		want := "#### REQ: " + id
		for _, line := range strings.Split(content, "\n") {
			if strings.TrimSuffix(line, "\r") == want {
				return nil
			}
		}
		return fmt.Errorf("missing requirement heading %q", want)
	case "ac":
		for _, line := range strings.Split(content, "\n") {
			if got, ok := feature.ACHeadingID(strings.TrimSuffix(line, "\r")); ok && got == id {
				return nil
			}
		}
		return fmt.Errorf("missing acceptance criterion heading for %q", id)
	default:
		return fmt.Errorf("unsupported spec fragment %q", fragment)
	}
}

// ResolveModelSpec verifies the target repo pin and resolves a cross-repo modelspec:// URI.
func (r *Registry) ResolveModelSpec(rawURI string, pins []projectdef.RepoPin) (*ResolvedModelSpec, error) {
	trimmed := strings.TrimSpace(rawURI)
	if symbolicHEADRefQuery.MatchString(trimmed) {
		err := fmt.Errorf("symbolic ?ref=HEAD is not allowed in %q; pin an immutable commit", rawURI)
		return &ResolvedModelSpec{
			PinStatus: PinStatus{Status: StatusInvalidPin, Reason: err.Error()},
			Reason:    err.Error(),
		}, err
	}
	parsed, ok := meaning.ParseModelRef(trimmed)
	if !ok {
		err := fmt.Errorf("invalid modelspec URI %q", rawURI)
		return &ResolvedModelSpec{
			PinStatus: PinStatus{Status: StatusInvalidPin, Reason: err.Error()},
			Reason:    err.Error(),
		}, err
	}
	if parsed.Repo == "" {
		return nil, fmt.Errorf("federation: %q is a same-repository modelspec target", rawURI)
	}
	if strings.EqualFold(strings.TrimSpace(parsed.Pin), "HEAD") {
		err := fmt.Errorf("symbolic ?ref=%s is not allowed in %q; pin an immutable commit", parsed.Pin, rawURI)
		return &ResolvedModelSpec{
			Ref:       parsed,
			PinStatus: PinStatus{Status: StatusInvalidPin, ExpectedPin: parsed.Pin, Reason: err.Error()},
			Reason:    err.Error(),
		}, err
	}

	pin, conflict := RepoPinMatch(parsed.Repo, parsed.Pin, pins)
	if conflict != nil {
		return &ResolvedModelSpec{
			Ref:       parsed,
			PinStatus: *conflict,
			Reason:    conflict.Reason,
		}, nil
	}

	status := r.VerifyPin(parsed.Repo, pin)
	if status.Status != StatusVerified {
		return &ResolvedModelSpec{
			Ref:       parsed,
			PinStatus: status,
			Reason:    status.Reason,
		}, nil
	}

	mods, err := r.loadModelSpecs(status.RepoDir)
	if err != nil {
		return nil, err
	}
	for _, m := range mods {
		if m.Name != parsed.Module {
			continue
		}
		for _, c := range m.Concepts {
			if c.Name != parsed.Name {
				continue
			}
			relPath, _ := filepath.Rel(status.RepoDir, m.File)
			relPath = filepath.ToSlash(relPath)
			filePath := parsed.Repo + "/" + strings.TrimPrefix(relPath, "/")
			qual := fmt.Sprintf("modelspec://%s/%s.%s?ref=%s", parsed.Repo, parsed.Module, parsed.Name, status.ActualHEAD)
			node := &model.Node{
				ID:            model.GenerateNodeID(filePath, model.KindModelEntity, qual, max(1, c.Line)),
				Kind:          model.KindModelEntity,
				Name:          c.Name,
				QualifiedName: qual,
				FilePath:      filePath,
				Language:      model.LangModelSpec,
				StartLine:     max(1, c.Line),
				EndLine:       max(1, c.Line),
				Metadata: map[string]any{
					"federated":       true,
					"repo":            parsed.Repo,
					"verifiedCommit":  status.ActualHEAD,
					"pinVerification": status,
					"canonicalURI":    qual,
					"module":          m.Name,
				},
			}
			return &ResolvedModelSpec{
				Ref:       parsed,
				PinStatus: status,
				FilePath:  relPath,
				Node:      node,
			}, nil
		}
	}

	msg := fmt.Sprintf("modelspec target %s.%s not found in %s@%s", parsed.Module, parsed.Name, parsed.Repo, status.ActualHEAD)
	return &ResolvedModelSpec{Ref: parsed, PinStatus: status, Reason: msg}, fmt.Errorf("%s", msg)
}

// FindConsumerFlows scans all registered federated repositories for OpenFlange
// flows that reference localRepoIdentity (and optionally any of targetIDs),
// verifies each flow's pin for localRepoIdentity against localHEAD, and runs
// deterministic compatibility analysis.
func (r *Registry) FindConsumerFlows(localRepoIdentity, localHEAD string, targetIDs []string) []CrossRepoFlowMatch {
	if r == nil || strings.TrimSpace(localRepoIdentity) == "" {
		return nil
	}
	r.mu.RLock()
	keys := make([]string, 0, len(r.entries))
	entries := make(map[string]string, len(r.entries))
	for k, v := range r.entries {
		keys = append(keys, k)
		entries[k] = v
	}
	r.mu.RUnlock()
	sort.Strings(keys)

	targetSet := make(map[string]bool, len(targetIDs))
	for _, id := range targetIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			targetSet[trimmed] = true
		}
	}

	var out []CrossRepoFlowMatch
	for _, repoKey := range keys {
		if repoIdentitiesMatch(repoKey, localRepoIdentity) {
			continue
		}
		dir := entries[repoKey]
		docs, err := r.loadOpenFlangeDocs(dir)
		if err != nil {
			continue
		}
		for _, doc := range docs {
			if doc.Flow == nil {
				continue
			}
			matchedTargets, inlineRefs, referenced := matchFlowAgainstLocalRepo(doc.Flow, localRepoIdentity, targetSet)
			if !referenced {
				continue
			}
			pinStatus := verifyLocalRepoPinFromFlow(doc.Flow, localRepoIdentity, localHEAD, inlineRefs)
			rep := openflange.AnalyzeFlowCompatibility(doc.Flow)
			out = append(out, CrossRepoFlowMatch{
				Repo:           repoKey,
				RepoDir:        dir,
				FilePath:       doc.Path,
				FlowID:         doc.ID,
				MatchedTargets: matchedTargets,
				PinStatus:      pinStatus,
				Compat:         rep,
				Document:       doc,
			})
		}
	}
	return out
}

func matchFlowAgainstLocalRepo(flow *openflange.FlowDocument, localRepo string, targetSet map[string]bool) (matched []string, inlineRefs []string, referenced bool) {
	checkURI := func(raw string) {
		s := strings.TrimSpace(raw)
		if s == "" {
			return
		}
		low := strings.ToLower(s)
		switch {
		case strings.HasPrefix(low, "openflange://"):
			t, err := sourceref.ParseOpenFlangeTarget(s)
			if err != nil || t.IsLocal() || !repoIdentitiesMatch(t.RepoIdentity(), localRepo) {
				return
			}
			referenced = true
			if t.Ref != "" {
				inlineRefs = appendUnique(inlineRefs, t.Ref)
			}
			if len(targetSet) == 0 || targetSet[t.ID] || targetSet[t.FragmentID] || targetSet[t.ID+"::"+t.FragmentID] {
				matched = appendUnique(matched, t.Canonical())
			}
		case strings.HasPrefix(low, "meaning://"):
			t, err := sourceref.ParseMeaningTarget(s)
			if err != nil || t.IsLocal() || !repoIdentitiesMatch(t.RepoIdentity(), localRepo) {
				return
			}
			referenced = true
			if t.Ref != "" {
				inlineRefs = appendUnique(inlineRefs, t.Ref)
			}
			if len(targetSet) == 0 || targetSet[t.Concept] {
				matched = appendUnique(matched, t.Canonical())
			}
		}
	}

	for _, n := range flow.Nodes {
		checkURI(n.Pipe)
		checkURI(n.Ref)
		for _, m := range n.MeaningRefs {
			checkURI(m)
		}
		for _, p := range n.Inputs {
			for _, m := range p.MeaningRefs {
				checkURI(m)
			}
		}
		for _, p := range n.Outputs {
			for _, m := range p.MeaningRefs {
				checkURI(m)
			}
		}
	}
	for _, e := range flow.Edges {
		checkURI(e.Ref)
		checkURI(e.From)
		checkURI(e.To)
	}
	for _, m := range flow.MeaningRefs {
		checkURI(m)
	}
	for _, p := range flow.Pins {
		if repoIdentitiesMatch(p.Repo, localRepo) {
			referenced = true
		}
	}
	for _, p := range flow.Meanings.Pins {
		if repoIdentitiesMatch(p.Repo, localRepo) {
			referenced = true
		}
	}
	for _, p := range flow.Specs.Pins {
		if repoIdentitiesMatch(p.Repo, localRepo) {
			referenced = true
		}
	}
	if len(targetSet) > 0 && len(matched) == 0 {
		// Referenced repo in general, check if any pin matched even without target match:
		// keep referenced true only when a target matched (or no target filter given).
		return nil, nil, false
	}
	return matched, inlineRefs, referenced
}

func verifyLocalRepoPinFromFlow(flow *openflange.FlowDocument, localRepo, localHEAD string, inlineRefs []string) PinStatus {
	allPins := make([]projectdef.RepoPin, 0, len(flow.Pins)+len(flow.Meanings.Pins)+len(flow.Specs.Pins))
	allPins = append(allPins, flow.Pins...)
	allPins = append(allPins, flow.Meanings.Pins...)
	allPins = append(allPins, flow.Specs.Pins...)

	inline := ""
	if len(inlineRefs) > 0 {
		inline = inlineRefs[0]
		for _, r := range inlineRefs[1:] {
			if !pinsEquivalent(inline, r) {
				return PinStatus{
					Repo:        localRepo,
					ExpectedPin: inline,
					ActualHEAD:  localHEAD,
					Status:      StatusPinMismatch,
					Reason:      fmt.Sprintf("conflicting inline pins for %s (%s vs %s)", localRepo, inline, r),
				}
			}
		}
	}
	pin, conflict := RepoPinMatch(localRepo, inline, allPins)
	if conflict != nil {
		conflict.ActualHEAD = localHEAD
		return *conflict
	}
	if pin == "" {
		return PinStatus{
			Repo:       localRepo,
			ActualHEAD: localHEAD,
			Status:     StatusInconclusiveOffline,
			Reason:     fmt.Sprintf("federated consumer flow %q references %s without a pinned commit", flow.ID, localRepo),
		}
	}
	if localHEAD == "" {
		return PinStatus{
			Repo:        localRepo,
			ExpectedPin: pin,
			Status:      StatusInconclusiveOffline,
			Reason:      fmt.Sprintf("cannot determine local git HEAD to verify federated consumer pin %s for %s", pin, localRepo),
		}
	}
	if !pinsEquivalent(pin, localHEAD) {
		return PinStatus{
			Repo:        localRepo,
			ExpectedPin: pin,
			ActualHEAD:  localHEAD,
			Status:      StatusPinMismatch,
			Reason:      fmt.Sprintf("federated flow %q pins %s at %s, but local HEAD is %s", flow.ID, localRepo, pin, localHEAD),
		}
	}
	return PinStatus{
		Repo:        localRepo,
		ExpectedPin: pin,
		ActualHEAD:  localHEAD,
		Status:      StatusVerified,
	}
}

func (r *Registry) loadOpenFlangeDocs(repoDir string) ([]*openflange.Document, error) {
	r.mu.RLock()
	cached, ok := r.openflangeDocs[repoDir]
	r.mu.RUnlock()
	if ok {
		return cached, nil
	}

	var docs []*openflange.Document
	err := filepath.Walk(repoDir, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.IsDir() {
			name := info.Name()
			if name == ".git" || name == ".worktrees" || name == "node_modules" || name == ".codegraph" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(repoDir, path)
		rel = filepath.ToSlash(rel)
		if !isOpenFlangeCandidatePath(rel) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if filepath.Base(rel) != "OPENFLANGE.md" && !strings.Contains(string(data), "openflange.org/") {
			return nil
		}
		doc, err := openflange.ParseFile(rel, data)
		if err != nil {
			return nil // ignore non-OpenFlange or malformed files during discovery
		}
		docs = append(docs, doc)
		return nil
	})
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	r.openflangeDocs[repoDir] = docs
	r.mu.Unlock()
	return docs, nil
}

func isOpenFlangeCandidatePath(rel string) bool {
	base := filepath.Base(filepath.FromSlash(rel))
	if base == "OPENFLANGE.md" || strings.HasSuffix(base, ".openflange.md") || base == "pipeline.yaml" {
		return true
	}
	ext := strings.ToLower(filepath.Ext(base))
	return ext == ".yaml" || ext == ".yml"
}

func (r *Registry) loadMeaningGraphs(repoDir string) ([]*meaning.Graph, error) {
	r.mu.RLock()
	cached, ok := r.meaningGraphs[repoDir]
	r.mu.RUnlock()
	if ok {
		return cached, nil
	}

	byDir := map[string][]string{}
	err := filepath.Walk(repoDir, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.IsDir() {
			name := info.Name()
			if name == ".git" || name == ".worktrees" || name == "node_modules" || name == ".codegraph" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(info.Name(), meaning.FileSuffix) {
			dir := filepath.Dir(path)
			byDir[dir] = append(byDir[dir], path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	dirs := make([]string, 0, len(byDir))
	for d := range byDir {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)

	var graphs []*meaning.Graph
	for _, d := range dirs {
		files := byDir[d]
		sort.Strings(files)
		g, err := meaning.LoadFiles(meaning.OSFS{}, files)
		if err != nil {
			return nil, err
		}
		graphs = append(graphs, g)
	}

	r.mu.Lock()
	r.meaningGraphs[repoDir] = graphs
	r.mu.Unlock()
	return graphs, nil
}

func (r *Registry) loadModelSpecs(repoDir string) ([]*modelspec.Model, error) {
	r.mu.RLock()
	cached, ok := r.modelCache[repoDir]
	r.mu.RUnlock()
	if ok {
		return cached, nil
	}

	var paths []string
	err := filepath.Walk(repoDir, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.IsDir() {
			name := info.Name()
			if name == ".git" || name == ".worktrees" || name == "node_modules" || name == ".codegraph" {
				return filepath.SkipDir
			}
			return nil
		}
		if modelspec.IsModelFile(info.Name()) {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		return nil, nil
	}
	sources := make([]modelspec.Source, 0, len(paths))
	for _, p := range paths {
		sources = append(sources, modelspec.Source{Path: p, Abs: p})
	}
	mods, _, err := modelspec.Load(modelspec.OSFS{}, sources, nil)
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	r.modelCache[repoDir] = mods
	r.mu.Unlock()
	return mods, nil
}

// RepoIdentityForDir attempts to determine `<host>/<org>/<repo>` for a local checkout
// from its git origin remote or matching registered entry.
func (r *Registry) RepoIdentityForDir(dir string) (string, string) {
	if dir == "" {
		return "", ""
	}
	head, _ := gitResolveCommit(dir, "HEAD")
	if out, err := gitexec.Command(dir, "remote", "get-url", "origin").Output(); err == nil {
		if addr := parseGitRemoteIdentity(strings.TrimSpace(string(out))); addr != "" {
			return addr, head
		}
	}
	if r != nil {
		absDir, err := filepath.Abs(dir)
		if err == nil {
			absDir = filepath.Clean(absDir)
			r.mu.RLock()
			defer r.mu.RUnlock()
			for k, v := range r.entries {
				if v == absDir {
					return k, head
				}
			}
		}
	}
	return "", head
}

func parseGitRemoteIdentity(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "git@") {
		rest := strings.TrimPrefix(s, "git@")
		host, pathPart, ok := strings.Cut(rest, ":")
		if ok {
			pathPart = strings.TrimSuffix(strings.Trim(pathPart, "/"), ".git")
			if strings.Count(pathPart, "/") == 1 {
				return strings.ToLower(host) + "/" + pathPart
			}
		}
		return ""
	}
	for _, prefix := range []string{"https://", "http://", "ssh://git@"} {
		if strings.HasPrefix(s, prefix) {
			rest := strings.TrimPrefix(s, prefix)
			host, pathPart, ok := strings.Cut(rest, "/")
			if ok {
				pathPart = strings.TrimSuffix(strings.Trim(pathPart, "/"), ".git")
				if strings.Count(pathPart, "/") == 1 {
					return strings.ToLower(host) + "/" + pathPart
				}
			}
		}
	}
	return ""
}

func appendUnique(dst []string, val string) []string {
	if val == "" || slices.Contains(dst, val) {
		return dst
	}
	return append(dst, val)
}
