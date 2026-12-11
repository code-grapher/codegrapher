package intelligence

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/specscore/codegrapher/gitexec"
	"github.com/specscore/specscore-cli/pkg/cci"
)

const (
	// CCIArtifactKind identifies Category A CodeGrapher intelligence artifacts in CCI envelopes and ledger entries.
	CCIArtifactKind = "A:codegrapher_intel"

	// CCIAttestationPredicateType is the provenance predicate URI attached to CodeGrapher CCI attestations.
	CCIAttestationPredicateType = "https://specscore.md/cci-attestation/v0.1"

	cciIndexSubdir     = "codegrapher-index"
	cciMaxIndexEntries = 8
)

var binarySHA256Once struct {
	once sync.Once
	sum  string
}

func currentBinarySHA256() string {
	binarySHA256Once.once.Do(func() {
		if exe, err := os.Executable(); err == nil && exe != "" {
			if data, rerr := os.ReadFile(exe); rerr == nil {
				s := sha256.Sum256(data)
				binarySHA256Once.sum = hex.EncodeToString(s[:])
				return
			}
		}
		s := sha256.Sum256([]byte("codegrapher:" + CompilerVersion))
		binarySHA256Once.sum = hex.EncodeToString(s[:])
	})
	return binarySHA256Once.sum
}

// ResolveCCIStoreDir resolves the CCI object store directory in deterministic precedence:
// explicit flagDir -> WB_CCI_DIR -> CODEGRAPH_CCI_DIR -> cci.DefaultStoreDir (~/.cache/specscore/cci).
func ResolveCCIStoreDir(flagDir string) (string, error) {
	dir, err := cci.DefaultStoreDir(flagDir)
	if err != nil {
		return "", err
	}
	if abs, aerr := filepath.Abs(dir); aerr == nil {
		return abs, nil
	}
	return dir, nil
}

// ResolveCCILedgerPath resolves the CCI BLK-06 JSONL ledger path in deterministic precedence:
// explicit flagLedger -> WB_CCI_LEDGER -> <storeDir>/ledger.jsonl -> cci.DefaultLedgerPath("").
func ResolveCCILedgerPath(flagLedger, storeDir string) (string, error) {
	if v := strings.TrimSpace(flagLedger); v != "" {
		if abs, err := filepath.Abs(v); err == nil {
			return abs, nil
		}
		return v, nil
	}
	if v := strings.TrimSpace(os.Getenv("WB_CCI_LEDGER")); v != "" {
		if abs, err := filepath.Abs(v); err == nil {
			return abs, nil
		}
		return v, nil
	}
	if s := strings.TrimSpace(storeDir); s != "" {
		p := filepath.Join(s, "ledger.jsonl")
		if abs, err := filepath.Abs(p); err == nil {
			return abs, nil
		}
		return p, nil
	}
	p, err := cci.DefaultLedgerPath("")
	if err != nil {
		return "", err
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs, nil
	}
	return p, nil
}

// ResolveCCIPrincipalID resolves the acting PrincipalID without ever encoding the worktree path:
// explicit flagPrincipal -> WB_CCI_PRINCIPAL -> CODEGRAPH_CCI_PRINCIPAL -> cci.ResolvePrincipalID("", gitEmail).
func ResolveCCIPrincipalID(flagPrincipal, projectRoot string) string {
	if v := strings.TrimSpace(flagPrincipal); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("WB_CCI_PRINCIPAL")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("CODEGRAPH_CCI_PRINCIPAL")); v != "" {
		return v
	}
	return cci.ResolvePrincipalID("", resolveGitUserEmail(projectRoot))
}

func resolveGitUserEmail(projectRoot string) string {
	if strings.TrimSpace(projectRoot) == "" {
		return ""
	}
	cmd := gitexec.Command(projectRoot, "config", "user.email")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func inspectGitCleanDirty(projectRoot string) (isGitRepo bool, gitDirty bool) {
	root := strings.TrimSpace(projectRoot)
	if root == "" {
		return false, false
	}
	check := gitexec.Command(root, "rev-parse", "--is-inside-work-tree")
	out, err := check.Output()
	if err != nil || strings.TrimSpace(string(out)) != "true" {
		return false, false
	}
	status := gitexec.Command(root, "status", "--porcelain")
	sout, serr := status.Output()
	if serr != nil {
		return true, true
	}
	return true, strings.TrimSpace(string(sout)) != ""
}

// CCICacheConfig configures a CCICache instance.
type CCICacheConfig struct {
	StoreDir      string
	LedgerPath    string
	PrincipalID   string
	ProjectRoot   string
	LocalFallback Cache
	Now           func() time.Time
	GitDirty      *bool
	Audited       bool
	BuildTags     []string
}

type cciIndexEntry struct {
	SnapshotDigest     string `json:"snapshot_digest"`
	ActionDigest       string `json:"action_digest"`
	BaselineDurationMS int64  `json:"baseline_duration_ms"`
	BaselineCostMicros int64  `json:"baseline_cost_micros"`
	VisibilityScope    string `json:"visibility_scope"`
	UpdatedAtUnix      int64  `json:"updated_at_unix"`
}

type cciIndexFile struct {
	Key     string          `json:"key"`
	Entries []cciIndexEntry `json:"entries"`
}

// CCICache backs CodeGrapher's intelligence.Cache with specscore-cli's content-addressed
// cci.LocalStore (RFC 8785 JCS ActionEnvelope + SHA-256 verification) and append-only
// BLK-06 empirical ledger.
type CCICache struct {
	mu          sync.Mutex
	storeDir    string
	indexDir    string
	ledgerPath  string
	principalID string
	projectRoot string
	store       *cci.LocalStore
	fallback    Cache
	now         func() time.Time
	gitDirty    *bool
	audited     bool
	buildTags   []string

	stats     CacheStats
	lastIndex map[string]cciIndexEntry
	lastKey   string
}

// NewCCICache constructs a CCICache, resolving storeDir, ledgerPath, and principalID
// via standard fallback precedence when omitted in cfg.
func NewCCICache(cfg CCICacheConfig) (*CCICache, error) {
	storeDir, err := ResolveCCIStoreDir(cfg.StoreDir)
	if err != nil {
		return nil, fmt.Errorf("resolve CCI store dir: %w", err)
	}
	ledgerPath, err := ResolveCCILedgerPath(cfg.LedgerPath, storeDir)
	if err != nil {
		return nil, fmt.Errorf("resolve CCI ledger path: %w", err)
	}
	principalID := ResolveCCIPrincipalID(cfg.PrincipalID, cfg.ProjectRoot)
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	var tags []string
	if len(cfg.BuildTags) > 0 {
		tags = append([]string(nil), cfg.BuildTags...)
		sort.Strings(tags)
	}
	return &CCICache{
		storeDir:    storeDir,
		indexDir:    filepath.Join(storeDir, cciIndexSubdir),
		ledgerPath:  ledgerPath,
		principalID: principalID,
		projectRoot: cfg.ProjectRoot,
		store:       cci.NewLocalStore(storeDir),
		fallback:    cfg.LocalFallback,
		now:         nowFn,
		gitDirty:    cfg.GitDirty,
		audited:     cfg.Audited,
		buildTags:   tags,
		lastIndex:   make(map[string]cciIndexEntry),
	}, nil
}

// StoreDir returns the resolved CCI local store directory.
func (c *CCICache) StoreDir() string { return c.storeDir }

// LedgerPath returns the resolved BLK-06 JSONL ledger path.
func (c *CCICache) LedgerPath() string { return c.ledgerPath }

// PrincipalID returns the resolved worktree-independent acting PrincipalID.
func (c *CCICache) PrincipalID() string { return c.principalID }

func (c *CCICache) indexPath(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(c.indexDir, "idx-"+hex.EncodeToString(sum[:16])+".json")
}

// Get retrieves an entry from the content-addressed CCI store (with SHA-256 verification)
// or falls back to LocalFallback if present.
func (c *CCICache) Get(key string) (*CachedEntry, bool) {
	return c.GetForSnapshot(key, "")
}

// GetForSnapshot retrieves an entry scoped to snapshotDigest (or latest when empty)
// from the content-addressed CCI store, verifying ActionDigest, OutputDigest, and CanRead.
func (c *CCICache) GetForSnapshot(key, snapshotDigest string) (*CachedEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastKey = key

	if idxFile, err := c.readIndexFile(key); err == nil {
		for _, idxEntry := range idxFile.Entries {
			if snapshotDigest != "" && idxEntry.SnapshotDigest != snapshotDigest {
				continue
			}
			entry, ok := c.loadVerifiedEntry(key, idxEntry)
			if ok {
				c.lastIndex[key] = idxEntry
				return entry, true
			}
		}
	}

	if c.fallback != nil {
		return c.fallback.Get(key)
	}
	return nil, false
}

func (c *CCICache) loadVerifiedEntry(key string, idxEntry cciIndexEntry) (*CachedEntry, bool) {
	_, att, payload, err := c.store.Get(idxEntry.ActionDigest)
	if err != nil {
		return nil, false
	}
	pol := cci.PolicyMetadata{
		VisibilityScope: idxEntry.VisibilityScope,
	}
	if pol.VisibilityScope == "" {
		pol.VisibilityScope = cci.VisibilityRepository
	}
	if err := cci.CanRead(att, pol, c.now().Unix()); err != nil {
		return nil, false
	}
	var entry CachedEntry
	if err := json.Unmarshal(payload, &entry); err != nil {
		return nil, false
	}
	if entry.Key != key {
		return nil, false
	}
	return &entry, true
}

// Put writes entry into the content-addressed CCI LocalStore when CanWrite allows
// (clean repository & non-stale index) and also updates LocalFallback if configured.
func (c *CCICache) Put(key string, entry *CachedEntry) error {
	return c.putWithDuration(key, entry, 0)
}

func (c *CCICache) putWithDuration(key string, entry *CachedEntry, durationMs int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry == nil {
		return fmt.Errorf("cci put: nil entry")
	}

	var errs []error
	if c.fallback != nil {
		if err := c.fallback.Put(key, entry); err != nil {
			errs = append(errs, err)
		}
	}

	dirty := c.isRepoDirty()
	indexStale := entry.Node != nil && entry.Node.IndexStale
	env, digest, err := c.buildEnvelope(entry, dirty)
	if err != nil {
		errs = append(errs, err)
		return errors.Join(errs...)
	}

	if err := env.CanWrite(dirty || indexStale, "passed"); err == nil {
		payload, merr := canonicalEntryPayload(entry)
		if merr != nil {
			errs = append(errs, merr)
			return errors.Join(errs...)
		}
		outSum := sha256.Sum256(payload)
		att := cci.ResultAttestation{
			ActionDigest:  digest,
			OutputDigest:  hex.EncodeToString(outSum[:]),
			OutputByteLen: int64(len(payload)),
			EvidenceClass: cci.DeriveEvidenceClass(env.ArtifactKind, env.DeterminismClass, "passed", false),
			ProvenanceAttestation: cci.ProvenanceAttestation{
				PredicateType: CCIAttestationPredicateType,
				BuilderID:     "codegrapher",
				IssuedAt:      c.now().Unix(),
			},
		}
		if perr := c.store.Put(env, att, payload); perr != nil {
			errs = append(errs, perr)
		} else {
			idxEntry := cciIndexEntry{
				SnapshotDigest:     entry.SnapshotDigest,
				ActionDigest:       digest,
				BaselineDurationMS: maxInt64(0, durationMs),
				BaselineCostMicros: computeBaselineMicros(entry, durationMs),
				VisibilityScope:    mapSharingScope(entry),
				UpdatedAtUnix:      c.now().Unix(),
			}
			c.lastIndex[key] = idxEntry
			if ierr := c.upsertIndexEntry(key, idxEntry); ierr != nil {
				errs = append(errs, ierr)
			}
		}
	}

	return errors.Join(errs...)
}

// Delete removes the mutable index pointer for key (preserving immutable content-addressed objects)
// and deletes from LocalFallback if present.
func (c *CCICache) Delete(key string) error {
	return c.DeleteForSnapshot(key, "")
}

// DeleteForSnapshot removes the index pointer matching snapshotDigest (or all pointers for key when empty).
func (c *CCICache) DeleteForSnapshot(key, snapshotDigest string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	var errs []error
	if snapshotDigest == "" {
		if err := os.Remove(c.indexPath(key)); err != nil && !os.IsNotExist(err) {
			errs = append(errs, err)
		}
	} else if idxFile, err := c.readIndexFile(key); err == nil {
		filtered := idxFile.Entries[:0]
		for _, e := range idxFile.Entries {
			if e.SnapshotDigest != snapshotDigest {
				filtered = append(filtered, e)
			}
		}
		if len(filtered) == 0 {
			if rerr := os.Remove(c.indexPath(key)); rerr != nil && !os.IsNotExist(rerr) {
				errs = append(errs, rerr)
			}
		} else {
			idxFile.Entries = filtered
			if werr := c.writeIndexFile(key, idxFile); werr != nil {
				errs = append(errs, werr)
			}
		}
	}

	if c.fallback != nil {
		if err := c.fallback.Delete(key); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// RecordHit increments hit count and appends a hit LedgerEntry.
func (c *CCICache) RecordHit() {
	c.mu.Lock()
	c.stats.Hits++
	key := c.lastKey
	idxEntry, hasIdx := c.lastIndex[key]
	if c.fallback != nil {
		c.fallback.RecordHit()
	}
	c.mu.Unlock()

	digest := idxEntry.ActionDigest
	if digest == "" {
		digest = sha256HexString("key:" + key)
	}
	baselineCost := idxEntry.BaselineCostMicros
	if baselineCost <= 0 {
		baselineCost = 100
	}
	hitCost := int64(1)
	if hitCost > baselineCost {
		hitCost = baselineCost
	}
	_ = c.appendLedgerRecord(cci.LedgerEntry{
		TimestampUnix:       maxInt64(1, c.now().Unix()),
		PrincipalID:         c.principalID,
		Worktree:            c.worktreeMetadata(),
		Category:            CCIArtifactKind,
		ActionDigest:        digest,
		Outcome:             "hit",
		DurationMS:          0,
		BaselineDurationMS:  idxEntry.BaselineDurationMS,
		EstimatedCostMicros: hitCost,
		SavedCostMicros:     baselineCost - hitCost,
		TaskPassed:          true,
		Audited:             c.audited,
		AuditMismatch:       false,
	})
	_ = hasIdx
}

// RecordMiss increments miss count and appends a miss LedgerEntry.
func (c *CCICache) RecordMiss() {
	c.mu.Lock()
	c.stats.Misses++
	key := c.lastKey
	if c.fallback != nil {
		c.fallback.RecordMiss()
	}
	c.mu.Unlock()

	_ = c.appendLedgerRecord(cci.LedgerEntry{
		TimestampUnix:       maxInt64(1, c.now().Unix()),
		PrincipalID:         c.principalID,
		Worktree:            c.worktreeMetadata(),
		Category:            CCIArtifactKind,
		ActionDigest:        sha256HexString("key:" + key),
		Outcome:             "miss",
		DurationMS:          0,
		BaselineDurationMS:  0,
		EstimatedCostMicros: 100,
		SavedCostMicros:     0,
		TaskPassed:          true,
		Audited:             false,
		AuditMismatch:       false,
	})
}

// RecordInvalidation increments invalidation count and appends an invalidation LedgerEntry.
func (c *CCICache) RecordInvalidation() {
	c.mu.Lock()
	c.stats.Invalidations++
	key := c.lastKey
	idxEntry := c.lastIndex[key]
	if c.fallback != nil {
		c.fallback.RecordInvalidation()
	}
	c.mu.Unlock()

	digest := idxEntry.ActionDigest
	if digest == "" {
		digest = sha256HexString("key:" + key)
	}
	_ = c.appendLedgerRecord(cci.LedgerEntry{
		TimestampUnix:       maxInt64(1, c.now().Unix()),
		PrincipalID:         c.principalID,
		Worktree:            c.worktreeMetadata(),
		Category:            CCIArtifactKind,
		ActionDigest:        digest,
		Outcome:             "invalidation",
		DurationMS:          0,
		BaselineDurationMS:  0,
		EstimatedCostMicros: 100,
		SavedCostMicros:     0,
		TaskPassed:          true,
		Audited:             false,
		AuditMismatch:       false,
	})
}

func (c *CCICache) RecordHitStat() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stats.Hits++
	if c.fallback != nil {
		c.fallback.RecordHit()
	}
}

func (c *CCICache) RecordMissStat() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stats.Misses++
	if c.fallback != nil {
		c.fallback.RecordMiss()
	}
}

func (c *CCICache) RecordInvalidationStat() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stats.Invalidations++
	if c.fallback != nil {
		c.fallback.RecordInvalidation()
	}
}

// RecordCompileLedger records one authoritative BLK-06 ledger entry for a Compiler operation.
func (c *CCICache) RecordCompileLedger(outcome, key string, entry *CachedEntry, durationMs int64, taskPassed bool) {
	c.mu.Lock()
	idxEntry, hasIdx := c.lastIndex[key]
	dirty := c.isRepoDirty()
	c.mu.Unlock()

	if durationMs < 0 {
		durationMs = 0
	}

	digest := idxEntry.ActionDigest
	if entry != nil {
		if _, d, err := c.buildEnvelope(entry, dirty); err == nil {
			digest = d
		}
	}
	if digest == "" {
		digest = sha256HexString("key:" + key)
	}

	var baselineDur, estCost, savedCost int64
	if outcome == "hit" {
		baselineDur = maxInt64(durationMs, idxEntry.BaselineDurationMS)
		baselineCost := idxEntry.BaselineCostMicros
		if baselineCost <= 0 {
			baselineCost = computeBaselineMicros(entry, baselineDur)
		}
		hitCost := durationMs * 10
		if hitCost < 1 {
			hitCost = 1
		}
		if hitCost > baselineCost {
			hitCost = baselineCost
		}
		estCost = hitCost
		savedCost = baselineCost - hitCost
	} else {
		baselineDur = durationMs
		estCost = computeBaselineMicros(entry, durationMs)
		savedCost = 0
		if hasIdx && outcome == "miss" && durationMs > 0 {
			c.mu.Lock()
			if cur, ok := c.lastIndex[key]; ok && cur.ActionDigest == digest {
				cur.BaselineDurationMS = durationMs
				cur.BaselineCostMicros = estCost
				c.lastIndex[key] = cur
				_ = c.upsertIndexEntry(key, cur)
			}
			c.mu.Unlock()
		}
	}

	_ = c.appendLedgerRecord(cci.LedgerEntry{
		TimestampUnix:       maxInt64(1, c.now().Unix()),
		PrincipalID:         c.principalID,
		Worktree:            c.worktreeMetadata(),
		Category:            CCIArtifactKind,
		ActionDigest:        digest,
		Outcome:             outcome,
		DurationMS:          durationMs,
		BaselineDurationMS:  baselineDur,
		EstimatedCostMicros: estCost,
		SavedCostMicros:     savedCost,
		TaskPassed:          taskPassed,
		Audited:             outcome == "hit" && c.audited,
		AuditMismatch:       false,
	})
}

// Stats returns cache counters and index entry count.
func (c *CCICache) Stats() CacheStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.stats
	if entries, err := os.ReadDir(c.indexDir); err == nil {
		count := 0
		for _, e := range entries {
			if !e.IsDir() && strings.HasPrefix(e.Name(), "idx-") && strings.HasSuffix(e.Name(), ".json") {
				count++
			}
		}
		s.Entries = count
	} else if c.fallback != nil {
		s.Entries = c.fallback.Stats().Entries
	}
	return s
}

// Clear clears index pointers and LocalFallback (leaving immutable content-addressed objects intact).
func (c *CCICache) Clear() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	var errs []error
	if entries, err := os.ReadDir(c.indexDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasPrefix(e.Name(), "idx-") && strings.HasSuffix(e.Name(), ".json") {
				if rerr := os.Remove(filepath.Join(c.indexDir, e.Name())); rerr != nil && !os.IsNotExist(rerr) {
					errs = append(errs, rerr)
				}
			}
		}
	} else if !os.IsNotExist(err) {
		errs = append(errs, err)
	}
	if c.fallback != nil {
		if err := c.fallback.Clear(); err != nil {
			errs = append(errs, err)
		}
	}
	c.stats = CacheStats{}
	c.lastIndex = make(map[string]cciIndexEntry)
	c.lastKey = ""
	return errors.Join(errs...)
}

func (c *CCICache) isRepoDirty() bool {
	if c.gitDirty != nil {
		return *c.gitDirty
	}
	_, dirty := inspectGitCleanDirty(c.projectRoot)
	return dirty
}

func (c *CCICache) worktreeMetadata() string {
	return strings.TrimSpace(c.projectRoot)
}

func (c *CCICache) buildEnvelope(entry *CachedEntry, gitDirty bool) (cci.ActionEnvelope, string, error) {
	inputs := make([]cci.InputDigest, 0, len(entry.DependencyHashes))
	depPaths := make([]string, 0, len(entry.DependencyHashes))
	for p := range entry.DependencyHashes {
		depPaths = append(depPaths, p)
	}
	sort.Strings(depPaths)
	for _, relPath := range depPaths {
		h := entry.DependencyHashes[relPath]
		var byteLen int64
		if c.projectRoot != "" && relPath != "" {
			if fi, err := os.Stat(filepath.Join(c.projectRoot, filepath.FromSlash(relPath))); err == nil {
				byteLen = fi.Size()
			}
		}
		inputs = append(inputs, cci.InputDigest{
			Role:    "dependency",
			URI:     relPath,
			SHA256:  h,
			ByteLen: byteLen,
		})
	}

	envClass := "clean"
	if gitDirty {
		envClass = "dirty"
	}
	flags := make([]string, 0, len(c.buildTags))
	flags = append(flags, c.buildTags...)

	rulePayload := strings.Join([]string{
		entry.Operation,
		entry.Key,
		entry.SnapshotDigest,
		entry.NeighborhoodDigest,
		entry.FreshnessDigest,
	}, "\x00")

	ver := entry.CompilerVersion
	if strings.TrimSpace(ver) == "" {
		ver = CompilerVersion
	}

	env := cci.ActionEnvelope{
		EnvelopeVersion:        cci.EnvelopeVersionV01,
		ArtifactKind:           CCIArtifactKind,
		InputDigests:           inputs,
		CanonicalNormalization: cci.CanonicalNormalizationJCS,
		DependencyClosure:      []cci.DependencyPin{},
		ToolChain: cci.ToolChain{
			ToolID:       "codegrapher",
			Version:      ver,
			BinarySHA256: currentBinarySHA256(),
		},
		EnvironmentFingerprint: cci.EnvironmentFingerprint{
			OS:           runtime.GOOS,
			Arch:         runtime.GOARCH,
			EnvClass:     envClass,
			RuntimeFlags: flags,
		},
		ModelSpecifier:     nil,
		PromptOrRuleDigest: sha256HexString(rulePayload),
		DeterminismClass:   cci.DeterminismPureDeterministic,
	}
	digest, err := env.ActionDigest()
	if err != nil {
		return cci.ActionEnvelope{}, "", err
	}
	return env, digest, nil
}

func (c *CCICache) appendLedgerRecord(entry cci.LedgerEntry) error {
	if strings.TrimSpace(c.ledgerPath) == "" {
		return nil
	}
	return cci.AppendLedger(c.ledgerPath, entry)
}

func (c *CCICache) readIndexFile(key string) (cciIndexFile, error) {
	data, err := os.ReadFile(c.indexPath(key))
	if err != nil {
		return cciIndexFile{}, err
	}
	var f cciIndexFile
	if err := json.Unmarshal(data, &f); err != nil {
		return cciIndexFile{}, err
	}
	return f, nil
}

func (c *CCICache) upsertIndexEntry(key string, entry cciIndexEntry) error {
	f, err := c.readIndexFile(key)
	if err != nil {
		f = cciIndexFile{Key: key}
	}
	out := make([]cciIndexEntry, 0, len(f.Entries)+1)
	out = append(out, entry)
	for _, existing := range f.Entries {
		if existing.SnapshotDigest == entry.SnapshotDigest && existing.ActionDigest == entry.ActionDigest {
			continue
		}
		if existing.SnapshotDigest == entry.SnapshotDigest {
			continue
		}
		out = append(out, existing)
		if len(out) >= cciMaxIndexEntries {
			break
		}
	}
	f.Key = key
	f.Entries = out
	return c.writeIndexFile(key, f)
}

func (c *CCICache) writeIndexFile(key string, f cciIndexFile) error {
	if err := os.MkdirAll(c.indexDir, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(c.indexDir, ".tmp-idx-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if cerr := tmp.Chmod(0o600); cerr != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return cerr
	}
	if _, werr := tmp.Write(data); werr != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return werr
	}
	if cerr := tmp.Close(); cerr != nil {
		_ = os.Remove(tmpName)
		return cerr
	}
	if rerr := os.Rename(tmpName, c.indexPath(key)); rerr != nil {
		_ = os.Remove(tmpName)
		return rerr
	}
	return nil
}

func canonicalEntryPayload(entry *CachedEntry) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(entry); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}

func computeBaselineMicros(entry *CachedEntry, durationMs int64) int64 {
	var tokens int64
	if entry != nil && entry.Node != nil {
		tokens = int64(entry.Node.TokenEstimate)
	}
	if durationMs < 0 {
		durationMs = 0
	}
	base := durationMs*50 + tokens
	if base < 100 {
		base = 100
	}
	return base
}

func mapSharingScope(entry *CachedEntry) string {
	if entry == nil || entry.Node == nil {
		return cci.VisibilityRepository
	}
	switch NormalizeSharingScope(entry.Node.SharingScope) {
	case ScopeIndividual:
		return cci.VisibilityDeveloper
	case ScopeWorkspace:
		return cci.VisibilityWorktree
	case ScopeRepository:
		return cci.VisibilityRepository
	case ScopeTeam:
		return cci.VisibilityTeam
	case ScopeOrganization:
		return cci.VisibilityOrganization
	case ScopeSharedGroup:
		return cci.VisibilityOrganization
	case ScopePublicCollective:
		return cci.VisibilityPublic
	default:
		return cci.VisibilityRepository
	}
}

func sha256HexString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
