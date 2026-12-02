package browserapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/specscore/codegrapher/compare"
)

func (s *Server) compare(w http.ResponseWriter, r *http.Request) {
	if !s.validRepository(w, r) {
		return
	}
	// A comparison extracts source from both states on demand. Keep only one
	// active per served repository; navigation and ordinary reads stay available.
	select {
	case s.compareSlot <- struct{}{}:
		defer func() { <-s.compareSlot }()
	default:
		s.writeError(w, http.StatusServiceUnavailable, "compare_busy", "A comparison is already in progress")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	result, err := compare.Repository(ctx, s.root, r.URL.Query().Get("base"), r.URL.Query().Get("head"))
	switch {
	case err == nil:
		s.writeJSON(w, http.StatusOK, result)
	case ctx.Err() != nil:
		s.writeError(w, http.StatusServiceUnavailable, "compare_interrupted", "Comparison timed out or was cancelled")
	case errors.Is(err, compare.ErrRef):
		s.writeError(w, http.StatusBadRequest, "invalid_revision", "Choose existing Git revisions or WORKTREE")
	case errors.Is(err, compare.ErrRepository):
		s.writeError(w, http.StatusUnprocessableEntity, "not_git_worktree", "Comparison requires a Git worktree root")
	case errors.Is(err, compare.ErrLimit):
		s.writeError(w, http.StatusRequestEntityTooLarge, "compare_limit", "The selected difference exceeds the comparison limits")
	case errors.Is(err, compare.ErrChanged):
		s.writeError(w, http.StatusConflict, "worktree_changed", "The worktree changed during comparison; retry")
	default:
		s.internalError(w)
	}
}
