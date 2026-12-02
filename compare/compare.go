package compare

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/specscore/codegrapher/internal/extract"
	"github.com/specscore/codegrapher/model"
)

type FileChange struct {
	Path   string `json:"path"`
	Status string `json:"status"`
}
type Symbol struct {
	Name          string `json:"name"`
	QualifiedName string `json:"qualifiedName"`
	Kind          string `json:"kind"`
	FilePath      string `json:"filePath"`
	StartLine     int    `json:"startLine"`
	EndLine       int    `json:"endLine"`
	Signature     string `json:"signature,omitempty"`
}
type SymbolChange struct {
	Status string  `json:"status"`
	Before *Symbol `json:"before,omitempty"`
	After  *Symbol `json:"after,omitempty"`
}
type RelationshipChange struct {
	Status   string `json:"status"`
	Kind     string `json:"kind"`
	Source   string `json:"source"`
	Target   string `json:"target"`
	FilePath string `json:"filePath"`
	// Evidence distinguishes a local extracted edge from a reference by name
	// whose destination has not been resolved against the whole repository.
	Evidence string `json:"evidence"`
}
type Result struct {
	SchemaVersion int                  `json:"schemaVersion"`
	Base          State                `json:"base"`
	Head          State                `json:"head"`
	Files         []FileChange         `json:"files"`
	Symbols       []SymbolChange       `json:"symbols"`
	Relationships []RelationshipChange `json:"relationships"`
	Warnings      []string             `json:"warnings"`
}

// Repository compares each changed regular source file with CodeGrapher's own
// extractor. Untracked, non-ignored files belong to WORKTREE; commits are read
// directly from Git objects. The path must be a Git worktree root so an HTTP
// repository scoped to a subdirectory cannot expose its parent.
func Repository(ctx context.Context, dir, base, head string) (Result, error) {
	result := Result{SchemaVersion: 1, Files: []FileChange{}, Symbols: []SymbolChange{}, Relationships: []RelationshipChange{}, Warnings: []string{}}
	if base == "" {
		base = "HEAD"
	}
	if head == "" {
		head = Worktree
	}
	location, err := git(ctx, dir, 4096, "rev-parse", "--is-inside-work-tree", "--show-prefix")
	if err != nil || strings.ReplaceAll(string(location), "\r\n", "\n") != "true\n\n" {
		return result, ErrRepository
	}
	if base == Worktree && head == Worktree {
		return result, fmt.Errorf("%w: choose at least one commit or branch", ErrRef)
	}
	result.Base, err = resolve(ctx, dir, base)
	if err != nil {
		return result, err
	}
	result.Head, err = resolve(ctx, dir, head)
	if err != nil {
		return result, err
	}
	pairs, err := candidates(ctx, dir, result.Base, result.Head)
	if err != nil {
		return result, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return result, err
	}
	defer func() { _ = root.Close() }()
	bytesRead := 0
	for _, p := range pairs {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		status := "modified"
		if !p.before.exists() {
			status = "added"
		} else if !p.after.exists() {
			status = "removed"
		}
		result.Files = append(result.Files, FileChange{p.path, status})
		if extract.DetectLanguage(p.path) == model.LangUnknown && !strings.HasSuffix(strings.ToLower(p.path), ".md") {
			continue
		}
		left, lOK, err := content(ctx, root, result.Base, p.before, p.path)
		if errors.Is(err, ErrLimit) {
			result.Warnings = append(result.Warnings, p.path+": symbol comparison skipped (file exceeds 1 MiB)")
			continue
		}
		if err != nil {
			return result, err
		}
		right, rOK, err := content(ctx, root, result.Head, p.after, p.path)
		if errors.Is(err, ErrLimit) {
			result.Warnings = append(result.Warnings, p.path+": symbol comparison skipped (file exceeds 1 MiB)")
			continue
		}
		if err != nil {
			return result, err
		}
		bytesRead += len(left) + len(right)
		if bytesRead > maxInputBytes {
			return result, ErrLimit
		}
		if (!lOK && p.before.exists()) || (!rOK && p.after.exists()) {
			result.Warnings = append(result.Warnings, p.path+": symbol comparison skipped (not a regular file)")
			continue
		}
		if bytes.Equal(left, right) {
			continue
		}
		a, err := analyze(p.path, left)
		if err != nil {
			return result, err
		}
		b, err := analyze(p.path, right)
		if err != nil {
			return result, err
		}
		if a.incomplete || b.incomplete {
			result.Warnings = append(result.Warnings, p.path+": extraction reported diagnostics; graph changes may be incomplete")
		}
		result.compareGraphs(a, b)
	}
	if base == Worktree || head == Worktree {
		current, err := resolve(ctx, dir, Worktree)
		if err != nil {
			return result, err
		}
		frozen := result.Head
		if base == Worktree {
			frozen = result.Base
		}
		if current.Commit != frozen.Commit {
			return result, ErrChanged
		}
	}
	sort.Slice(result.Relationships, func(i, j int) bool {
		a, b := result.Relationships[i], result.Relationships[j]
		return slices.Compare([]string{a.FilePath, a.Source, a.Kind, a.Target, a.Evidence, a.Status}, []string{b.FilePath, b.Source, b.Kind, b.Target, b.Evidence, b.Status}) < 0
	})
	return result, nil
}

type declaration struct {
	symbol Symbol
	body   [32]byte
	docs   string
}
type graph struct {
	symbols    map[string]declaration
	edges      map[RelationshipChange]bool
	incomplete bool
}

func analyze(path string, src []byte) (graph, error) {
	g := graph{symbols: map[string]declaration{}, edges: map[RelationshipChange]bool{}}
	if len(src) == 0 {
		return g, nil
	}
	lang := extract.DetectLanguageContent(path, src)
	if lang == model.LangUnknown {
		return g, nil
	}
	extraction, err := extract.ExtractFile(path, src, lang)
	if err != nil {
		return g, err
	}
	g.incomplete = len(extraction.Errors) > 0
	// Precompute line offsets once. Absolute positions and line-derived node IDs
	// are deliberately excluded from declaration matching.
	offsets := []int{0}
	for i, c := range src {
		if c == '\n' {
			offsets = append(offsets, i+1)
		}
	}
	position := func(line, col int) int {
		if line < 1 {
			return 0
		}
		if line > len(offsets) {
			return len(src)
		}
		return min(len(src), offsets[line-1]+max(0, col))
	}
	names := map[string]string{}
	occurrences := map[string]int{}
	for _, n := range extraction.Nodes {
		name := n.QualifiedName
		if name == "" {
			name = n.Name
		}
		names[n.ID] = name
		if n.Kind == model.KindFile {
			names[n.ID] = filepath.ToSlash(path)
			continue
		}
		label := string(n.Kind) + "\x00" + name
		occurrences[label]++
		key := fmt.Sprintf("%s\x00%06d", label, occurrences[label])
		symbol := Symbol{n.Name, name, string(n.Kind), path, n.StartLine, n.EndLine, n.Signature}
		start, end := position(n.StartLine, n.StartColumn), position(n.EndLine, n.EndColumn)
		g.symbols[key] = declaration{symbol, sha256.Sum256(src[start:max(start, end)]), n.Docstring}
	}
	for _, e := range extraction.Edges {
		source, target := names[e.Source], names[e.Target]
		if source != "" && target != "" {
			g.edges[RelationshipChange{Kind: string(e.Kind), Source: source, Target: target, FilePath: path, Evidence: "extracted"}] = true
		}
	}
	for _, r := range extraction.UnresolvedReferences {
		if source := names[r.FromNodeID]; source != "" && r.ReferenceName != "" {
			g.edges[RelationshipChange{Kind: string(r.ReferenceKind), Source: source, Target: r.ReferenceName, FilePath: path, Evidence: "reference"}] = true
		}
	}
	return g, nil
}

func (r *Result) compareGraphs(a, b graph) {
	keys := make([]string, 0, len(a.symbols)+len(b.symbols))
	for k := range a.symbols {
		keys = append(keys, k)
	}
	for k := range b.symbols {
		if _, ok := a.symbols[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		before, left := a.symbols[k]
		after, right := b.symbols[k]
		switch {
		case !left:
			r.Symbols = append(r.Symbols, SymbolChange{Status: "added", After: &after.symbol})
		case !right:
			r.Symbols = append(r.Symbols, SymbolChange{Status: "removed", Before: &before.symbol})
		case before.body != after.body || before.docs != after.docs || before.symbol.Signature != after.symbol.Signature:
			r.Symbols = append(r.Symbols, SymbolChange{Status: "modified", Before: &before.symbol, After: &after.symbol})
		}
	}
	for e := range a.edges {
		if !b.edges[e] {
			e.Status = "removed"
			r.Relationships = append(r.Relationships, e)
		}
	}
	for e := range b.edges {
		if !a.edges[e] {
			e.Status = "added"
			r.Relationships = append(r.Relationships, e)
		}
	}
}
