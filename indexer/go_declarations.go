package indexer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/resolve"
)

// goDeclarationsFile is a cache in the index directory. Losing it only makes the
// next sync requeue more files than it needs to.
const goDeclarationsFile = "go-declarations.json"

// goDeclarations maps an indexed Go file to the hash of what it declares, for
// the content that the hash was computed from. An entry also says that the links
// of other files have been resolved against that content.
type goDeclarations map[string]goDeclarationsEntry

type goDeclarationsEntry struct {
	Content      string `json:"content"`
	Declarations string `json:"declarations"`
}

func (idx *Indexer) loadGoDeclarations() goDeclarations {
	cache := goDeclarations{}
	data, err := os.ReadFile(filepath.Join(GetCodeGraphDir(idx.root), goDeclarationsFile))
	if err != nil || json.Unmarshal(data, &cache) != nil {
		return goDeclarations{}
	}
	return cache
}

// updateGoDeclarations records the files that resolved selects and drops the entries that no longer match the index. The links
// into the selected files must have been resolved. Only an index that covers several Go
// modules needs the cache.
func (idx *Indexer) updateGoDeclarations(resolved func(file string) bool, opts Options) error {
	goModFiles, err := idx.goModFiles()
	if err != nil {
		return err
	}
	if resolve.NewGoModules(idx.root, goModFiles) == nil {
		return nil
	}
	tracked, err := idx.allTrackedFiles()
	if err != nil {
		return err
	}
	old, cache := idx.loadGoDeclarations(), goDeclarations{}
	var stale []model.FileRecord
	for _, f := range tracked {
		if f.Language != model.LangGo || f.Size > MaxFileSize {
			continue
		}
		if e, ok := old[f.Path]; ok && e.Content == f.ContentHash {
			cache[f.Path] = e
		} else if resolved(f.Path) {
			stale = append(stale, f)
		}
	}
	if len(stale) == 0 && len(cache) == len(old) {
		return nil
	}

	hashes := make([]string, len(stale))
	var wg sync.WaitGroup
	for w := range opts.workers() {
		wg.Go(func() {
			for i := w; i < len(stale); i += opts.workers() {
				src, err := os.ReadFile(filepath.Join(idx.root, filepath.FromSlash(stale[i].Path)))
				if err == nil && HashContent(src) == stale[i].ContentHash {
					hashes[i] = resolve.GoDeclarationsHash(stale[i].Path, src)
				}
			}
		})
	}
	wg.Wait()
	for i, f := range stale {
		if hashes[i] != "" {
			cache[f.Path] = goDeclarationsEntry{Content: f.ContentHash, Declarations: hashes[i]}
		}
	}
	data, err := json.Marshal(cache)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(GetCodeGraphDir(idx.root), goDeclarationsFile), data, 0o644)
}
