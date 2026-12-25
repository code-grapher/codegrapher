package golib

import (
	"slices"
	"strings"
)

// The outcomes of a comparison.
const (
	Same       = ""
	Gone       = "gone"
	Changed    = "changed"
	Deprecated = "deprecated"
	Unchecked  = "unchecked"
)

// Verdict says what became of a name in another version.
type Verdict struct {
	Outcome string
	Reason  string // why it is unchecked
	// Elsewhere says that only the types which the other version embeds, or the
	// like, can still provide the name. Without them, it is gone.
	Elsewhere bool
	// Field says that a field was compared by its declaration alone. It may
	// still be the same, as one of another type that has the name now.
	Field bool

	Kind          string
	Before, After string // the declarations; none if the name is unchecked for another reason than Elsewhere
	// UnexportedOnly says that nothing differs but unexported fields.
	UnexportedOnly bool
	// Deprecated is the paragraph of the other version that says so, and New
	// whether the version in use lacks it.
	Deprecated string
	New        bool
}

// Reasons why a name was not compared. Uses that a file does not spell out have
// one from the caller.
const (
	reasonNotInUse = "not found in the version in use"
	reasonField    = "a field that is gone or declared in another way"
	reasonTagged   = "declared only in files that need a build tag"
	reasonFields   = "the fields of a type that changed"
)

// Compare follows the name of a package from one version to another. Absence is
// only stated when it is proven. where are the platforms of the code that uses
// the name, 0 for all.
func Compare(before, after *Package, receiver, name string, where Platforms) Verdict {
	unchecked := func(reason string) Verdict { return Verdict{Outcome: Unchecked, Reason: reason} }
	old, on := built(before.Lookup(receiver, name))
	if len(old) == 0 {
		old = before.Lookup(receiver, name)
	}
	switch {
	case len(old) == 0 && before.Unread != "":
		return unchecked("in the version in use, " + before.Unread)
	case len(old) == 0 && receiver != "" && len(before.types[receiver]) > 0 && before.types[receiver][0].elsewhere != "":
		return unchecked("a type that " + before.types[receiver][0].elsewhere + ", which provides it")
	case len(old) == 0:
		return unchecked(reasonNotInUse)
	case after.Missing != "":
		return unchecked(after.Missing)
	}
	all := after.Lookup(receiver, name)
	now, nowOn := built(all)
	if on == 0 { // both versions need the same build tag, or it is not known
		if len(all) > 0 && slices.Equal(forms(old, whole), forms(all, whole)) {
			return Verdict{Outcome: Same}
		}
		return unchecked(reasonTagged)
	}
	isField := old[0].Kind == "field"
	v := Verdict{Kind: old[0].Kind, Before: old[0].rendered().text}
	if len(now) == 0 {
		switch {
		case len(all) > 0:
			return unchecked(reasonTagged)
		case after.Unread != "":
			return unchecked(after.Unread + ", so its absence is not proven")
		case isField:
			return Verdict{Outcome: Unchecked, Reason: reasonField, Field: len(before.types[receiver]) == 1 && len(after.types[receiver]) == 1}
		}
		if receiver != "" {
			for _, t := range after.types[receiver] {
				if t.elsewhere != "" {
					v.Outcome, v.Reason, v.Elsewhere = Unchecked, receiver+" "+t.elsewhere+", which may provide it", len(after.types[receiver]) == 1
					return v
				}
			}
		}
		v.Outcome = Gone
		return v
	}
	if where == 0 {
		where = ^where
	}
	if lost := on & where &^ nowOn; lost != 0 {
		if lost.names() == (on & where).names() {
			return unchecked("no longer declared in every build")
		}
		return unchecked("no longer declared on " + lost.names())
	}
	a, b := forms(old, whole), forms(now, whole)
	if isField {
		if slices.Equal(a, b) {
			return Verdict{Outcome: Same}
		}
		return unchecked(reasonField)
	}
	for _, d := range now {
		if v.Deprecated == "" {
			v.Deprecated = d.rendered().deprecated
		}
	}
	v.New = v.Deprecated != "" && !slices.ContainsFunc(old, func(d *Decl) bool { return d.rendered().deprecated != "" })
	if slices.Equal(a, b) {
		if v.Deprecated != "" {
			v.Outcome = Deprecated
		}
		return v
	}
	v.Outcome = Changed
	v.UnexportedOnly = slices.Equal(forms(old, visible), forms(now, visible))
	// Show a pair that differs: other files may declare what both have.
	differs := func(decls []*Decl, others []string) *Decl {
		if i := slices.IndexFunc(decls, func(d *Decl) bool { return !slices.Contains(others, d.Kind+" "+whole(d)) }); i >= 0 {
			return decls[i]
		}
		return decls[0]
	}
	x, y := differs(old, b), differs(now, a)
	v.Kind, v.Before, v.After = y.Kind, x.rendered().text, y.rendered().text
	return v
}

// CompareClause returns the names that the files of a package give it, if they
// differ in the other version: an import without a name of its own breaks.
func CompareClause(before, after *Package) (was, now string, changed bool) {
	a, b := slices.Sorted(slices.Values(before.Clauses)), slices.Sorted(slices.Values(after.Clauses))
	if after.Missing != "" || after.Unread != "" || len(a) == 0 || len(b) == 0 || slices.Equal(a, b) {
		return "", "", false
	}
	return strings.Join(a, ", "), strings.Join(b, ", "), true
}

func whole(d *Decl) string   { return d.rendered().norm }
func visible(d *Decl) string { return d.rendered().visible }

// forms returns what declarations mean, without order and repetition.
func forms(decls []*Decl, of func(*Decl) string) []string {
	out := make([]string, len(decls))
	for i, d := range decls {
		out[i] = d.Kind + " " + of(d)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// CompareFields follows all fields of a type at once, for uses that do not say
// which one: they are the same only if the whole declaration is, and shows all
// of them. changed names the fields that differ.
func CompareFields(before, after *Package, name string, where Platforms) (v Verdict, changed []string) {
	v = Compare(before, after, "", name, where)
	if v.Outcome == Gone || v.Outcome == Unchecked {
		return v, nil // the type itself
	}
	if v.Outcome != Changed {
		for _, t := range slices.Concat(before.types[name], after.types[name]) {
			if t.elsewhere != "" {
				return Verdict{Outcome: Unchecked, Reason: "the fields of a type that " + t.elsewhere}, nil
			}
		}
		return Verdict{Outcome: Same}, nil
	}
	for field := range before.decls {
		if f, ok := strings.CutPrefix(field, name+"."); ok && before.decls[field][0].Kind == "field" && Compare(before, after, name, f, where).Outcome != Same {
			changed = append(changed, f)
		}
	}
	slices.Sort(changed)
	return Verdict{Outcome: Unchecked, Reason: reasonFields}, changed
}

// maxText is how long a declaration can be before Brief shortens it.
const maxText = 160

// Brief returns the declarations of a changed name in a form that is short
// enough to read: long ones keep the members that differ.
func Brief(before, after string) (string, string) {
	if len(before) <= maxText && len(after) <= maxText {
		return before, after
	}
	headA, membersA := members(before)
	headB, membersB := members(after)
	if membersA == nil || membersB == nil {
		return cut(before), cut(after)
	}
	return cut(headA + differing(membersA, membersB)), cut(headB + differing(membersB, membersA))
}

func members(text string) (head string, list []string) {
	i := strings.Index(text, "{")
	if i < 0 || !strings.HasSuffix(text, "}") {
		return "", nil
	}
	depth, start := 0, i+1
	for j := start; j < len(text); j++ {
		switch text[j] {
		case '{', '(', '[':
			depth++
		case ')', ']':
			depth--
		case '}':
			if depth == 0 {
				return text[:i+1], append(list, strings.TrimSpace(text[start:j]))
			}
			depth--
		case ';':
			if depth == 0 {
				list = append(list, strings.TrimSpace(text[start:j]))
				start = j + 1
			}
		}
	}
	return "", nil
}

func differing(list, other []string) string {
	var out []string
	left := false
	for _, m := range list {
		if slices.Contains(other, m) {
			left = true
		} else {
			out = append(out, m)
		}
	}
	if left {
		out = append(out, "…")
	}
	return strings.Join(out, "; ") + "}"
}

// maxCut bounds a declaration in text answers.
const maxCut = 400

func cut(s string) string {
	if r := []rune(s); len(r) > maxCut {
		return string(r[:maxCut]) + "…"
	}
	return s
}
