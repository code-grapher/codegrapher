package indexer

import (
	"errors"

	"github.com/specscore/codegrapher/model"
)

// updateIncompleteKey is "1" while an update is changing the stores. An update
// spans many transactions: links that it has dropped but not yet resolved again
// are in no pending list, so after an interruption only a rebuild finds them.
const updateIncompleteKey = "update_incomplete"

// beginUpdate marks the index before its first change in an update.
func (idx *Indexer) beginUpdate() error {
	if idx.updating {
		return nil
	}
	for _, s := range idx.Stores() {
		if err := s.ProtectCoverage(); err != nil {
			return err
		}
		if err := s.SetMetadata(updateIncompleteKey, "1"); err != nil {
			return err
		}
	}
	idx.updating = true
	return nil
}

// finishUpdate certifies that every link has been resolved. An update that
// fails before that point must not call it.
func (idx *Indexer) finishUpdate() error {
	for _, s := range idx.Stores() {
		if v, err := s.GetMetadata(updateIncompleteKey); err != nil {
			return err
		} else if v == "" {
			continue
		}
		if err := s.SetMetadata(updateIncompleteKey, ""); err != nil {
			return err
		}
	}
	idx.updating = false
	return nil
}

// completeUpdate records what the files that resolved selects declare and then
// finishes the update. Any failure only makes later updates do more.
func (idx *Indexer) completeUpdate(resolved func(file string) bool, opts Options) *model.ExtractionError {
	if err := errors.Join(idx.updateGoDeclarations(resolved, opts), idx.finishUpdate()); err != nil {
		return &model.ExtractionError{Message: err.Error(), Severity: "warning", Code: "update_marker_error"}
	}
	return nil
}

// updateIncomplete reports whether an update was interrupted or failed, or is
// still running in another process that holds the lock.
func (idx *Indexer) updateIncomplete() bool {
	for _, s := range idx.Stores() {
		if v, err := s.GetMetadata(updateIncompleteKey); err != nil || v != "" {
			return true
		}
	}
	return false
}

// clearForRebuild empties every store.
func (idx *Indexer) clearForRebuild() error {
	if err := idx.beginUpdate(); err != nil {
		return err
	}
	return idx.ClearAll()
}
