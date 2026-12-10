package intelligence

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// CachedEntry stores a serialized intelligence result alongside its dependency hashes.
type CachedEntry struct {
	Key                string            `json:"key"`
	Operation          string            `json:"operation"`
	SnapshotDigest     string            `json:"snapshotDigest,omitempty"`
	NeighborhoodDigest string            `json:"neighborhoodDigest,omitempty"`
	FreshnessDigest    string            `json:"freshnessDigest"`
	CompilerVersion    string            `json:"compilerVersion"`
	DependencyHashes   map[string]string `json:"dependencyHashes"`
	Node               *IntelligenceNode `json:"node"`
	Payload            json.RawMessage   `json:"payload"`
}

// CacheStats tracks hit, miss, and invalidation counters.
type CacheStats struct {
	Hits          int `json:"hits"`
	Misses        int `json:"misses"`
	Invalidations int `json:"invalidations"`
	Entries       int `json:"entries"`
}

// Cache stores and retrieves compiled intelligence artifacts.
type Cache interface {
	Get(key string) (*CachedEntry, bool)
	Put(key string, entry *CachedEntry) error
	Delete(key string) error
	RecordInvalidation()
	RecordMiss()
	RecordHit()
	Stats() CacheStats
	Clear() error
}

// compileLedgerHook is an optional extension implemented by CCICache so Compiler
// can scope snapshot lookups and emit one accurate BLK-06 ledger record per invocation.
type compileLedgerHook interface {
	GetForSnapshot(key, snapshotDigest string) (*CachedEntry, bool)
	DeleteForSnapshot(key, snapshotDigest string) error
	RecordHitStat()
	RecordMissStat()
	RecordInvalidationStat()
	RecordCompileLedger(outcome, key string, entry *CachedEntry, durationMs int64, taskPassed bool)
}

// MemoryCache is a thread-safe in-memory cache with JSON persistence helpers.
type MemoryCache struct {
	mu      sync.RWMutex
	entries map[string]*CachedEntry
	stats   CacheStats
}

// NewMemoryCache constructs an empty MemoryCache.
func NewMemoryCache() *MemoryCache {
	return &MemoryCache{
		entries: make(map[string]*CachedEntry),
	}
}

func (m *MemoryCache) Get(key string) (*CachedEntry, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	e, ok := m.entries[key]
	if !ok || e == nil {
		return nil, false
	}
	cp := *e
	return &cp, true
}

func (m *MemoryCache) Put(key string, entry *CachedEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *entry
	m.entries[key] = &cp
	m.stats.Entries = len(m.entries)
	return nil
}

func (m *MemoryCache) Delete(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.entries, key)
	m.stats.Entries = len(m.entries)
	return nil
}

func (m *MemoryCache) RecordHit() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stats.Hits++
}

func (m *MemoryCache) RecordMiss() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stats.Misses++
}

func (m *MemoryCache) RecordInvalidation() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stats.Invalidations++
}

func (m *MemoryCache) Stats() CacheStats {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s := m.stats
	s.Entries = len(m.entries)
	return s
}

func (m *MemoryCache) Clear() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = make(map[string]*CachedEntry)
	m.stats = CacheStats{}
	return nil
}

// SaveFile persists all cached entries as formatted JSON.
func (m *MemoryCache) SaveFile(path string) error {
	m.mu.RLock()
	snapshot := make(map[string]*CachedEntry, len(m.entries))
	for k, v := range m.entries {
		snapshot[k] = v
	}
	m.mu.RUnlock()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// LoadFile populates the MemoryCache from a JSON artifact file.
func (m *MemoryCache) LoadFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var loaded map[string]*CachedEntry
	if err := json.Unmarshal(data, &loaded); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if loaded == nil {
		loaded = make(map[string]*CachedEntry)
	}
	m.entries = loaded
	m.stats.Entries = len(m.entries)
	return nil
}

const (
	fileCacheSubdir = ".codegrapher-cache"
	fileCachePrefix = "cg-intel-"
	fileCacheSuffix = ".cgcache.json"
)

// FileCache stores each intelligence node as an individual JSON file in a
// dedicated cache-owned subdirectory so Clear never touches user files.
type FileCache struct {
	mu       sync.RWMutex
	dir      string
	cacheDir string
	stats    CacheStats
}

// NewFileCache creates a JSON artifact cache rooted at dir.
func NewFileCache(dir string) (*FileCache, error) {
	cacheDir := filepath.Join(dir, fileCacheSubdir)
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return nil, err
	}
	return &FileCache{dir: dir, cacheDir: cacheDir}, nil
}

func isOwnedCacheFileName(name string) bool {
	return strings.HasPrefix(name, fileCachePrefix) && strings.HasSuffix(name, fileCacheSuffix)
}

func (f *FileCache) entryPath(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(f.cacheDir, fileCachePrefix+hex.EncodeToString(sum[:16])+fileCacheSuffix)
}

func (f *FileCache) Get(key string) (*CachedEntry, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	data, err := os.ReadFile(f.entryPath(key))
	if err != nil {
		return nil, false
	}
	var entry CachedEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return nil, false
	}
	return &entry, true
}

func (f *FileCache) Put(key string, entry *CachedEntry) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := os.MkdirAll(f.cacheDir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(f.entryPath(key), data, 0o600)
}

func (f *FileCache) Delete(key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	err := os.Remove(f.entryPath(key))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func (f *FileCache) RecordHit() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stats.Hits++
}

func (f *FileCache) RecordMiss() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stats.Misses++
}

func (f *FileCache) RecordInvalidation() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stats.Invalidations++
}

func (f *FileCache) Stats() CacheStats {
	f.mu.RLock()
	defer f.mu.RUnlock()
	s := f.stats
	entries, err := os.ReadDir(f.cacheDir)
	if err == nil {
		count := 0
		for _, e := range entries {
			if !e.IsDir() && isOwnedCacheFileName(e.Name()) {
				count++
			}
		}
		s.Entries = count
	}
	return s
}

func (f *FileCache) Clear() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	entries, err := os.ReadDir(f.cacheDir)
	if err != nil {
		if os.IsNotExist(err) {
			f.stats = CacheStats{}
			return nil
		}
		return err
	}
	var errs []error
	for _, e := range entries {
		if !e.IsDir() && isOwnedCacheFileName(e.Name()) {
			if remErr := os.Remove(filepath.Join(f.cacheDir, e.Name())); remErr != nil && !os.IsNotExist(remErr) {
				errs = append(errs, remErr)
			}
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	f.stats = CacheStats{}
	return nil
}

// computeFreshnessDigest hashes compiler version, operation identity,
// store/env snapshot digest, target identifier, and sorted dependency file hashes
// into one SHA-256 digest (sharingScope is policy metadata, not computation identity).
func computeFreshnessDigest(operation, target, snapshotDigest string, depHashes map[string]string, depNodeIDs []string) string {
	h := sha256.New()
	h.Write([]byte(CompilerVersion))
	h.Write([]byte{0})
	h.Write([]byte(operation))
	h.Write([]byte{0})
	h.Write([]byte(target))
	h.Write([]byte{0})
	h.Write([]byte(snapshotDigest))
	h.Write([]byte{0})

	files := make([]string, 0, len(depHashes))
	for f := range depHashes {
		files = append(files, f)
	}
	sort.Strings(files)
	for _, f := range files {
		h.Write([]byte(f))
		h.Write([]byte{'='})
		h.Write([]byte(depHashes[f]))
		h.Write([]byte{'\n'})
	}

	nodes := append([]string(nil), depNodeIDs...)
	sort.Strings(nodes)
	for _, id := range nodes {
		h.Write([]byte("node:"))
		h.Write([]byte(id))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}
