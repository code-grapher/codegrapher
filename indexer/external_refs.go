package indexer

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/specscore/codegrapher/model"
)

// dropOwnModule removes the references that stay inside the module owning
// file: the graph itself links those.
func dropOwnModule(root, file string, refs []model.ExternalReference) []model.ExternalReference {
	if len(refs) == 0 {
		return refs
	}
	own := ""
	for dir := path.Dir(filepath.ToSlash(file)); ; dir = path.Dir(dir) {
		if data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(dir), "go.mod")); err == nil {
			own = modfile.ModulePath(data)
			break
		}
		if dir == "." || dir == "/" {
			return refs
		}
	}
	return slices.DeleteFunc(refs, func(r model.ExternalReference) bool {
		return own != "" && (r.Package == own || strings.HasPrefix(r.Package, own+"/"))
	})
}
