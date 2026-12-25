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
	Missing bool   // unchecked, and not declared in the other version

	Kind          string
	Before, After string // the declarations, unless it is unchecked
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
	reasonField    = "a field that is declared in another way"
	reasonNoField  = "missing, but the fields of a type are not followed"
	reasonTagged   = "declared only in files that need a build tag"
	reasonFields   = "the fields of a type that changed"
	reasonPromoted = "its type gets it from another one, which is not followed"
)

// Reasons why a method that is missing may still be there.
const (
	reasonTypeGone    = "missing with its type, but the value may have another one now"
	reasonTwice       = "missing, but its type is declared more than once"
	reasonAlias       = "missing, but its type is another name for one"
	reasonThrough     = "missing, but its type is declared through another one"
	reasonEmbeds      = "missing, but its type embeds others"
	reasonConstrained = "missing, but its type is not in every build"
	reasonReceiver    = "missing, but another name for a type has a method of that name"
)

// mayHave says why values of a type can still have a method that its package
// does not declare for it, or "": nothing is followed to find out.
func (p *Package) mayHave(receiver, method string) string {
	list := p.types[receiver]
	switch {
	case len(list) == 0:
		return reasonTypeGone
	case len(list) > 1:
		return reasonTwice
	case list[0].elsewhere != "":
		return list[0].elsewhere
	case len(p.types[list[0].basic]) > 0:
		return reasonThrough
	case list[0].constrained:
		return reasonConstrained
	}
	for name, decls := range p.decls {
		other, member, _ := strings.Cut(name, ".")
		if member == method && decls[0].Kind == "method" &&
			(len(p.types[other]) == 0 || slices.ContainsFunc(p.types[other], func(t *typeDecl) bool { return t.alias })) {
			return reasonReceiver
		}
	}
	return ""
}

// Compare follows the name of a package from one version to another. Absence is
// only stated when it is proven. where are the platforms of the code that uses
// the name, 0 for all.
func Compare(before, after *Package, receiver, name string, where Platforms) Verdict {
	unchecked := func(reason string) Verdict { return Verdict{Outcome: Unchecked, Reason: reason} }
	missing := func(reason string) Verdict { return Verdict{Outcome: Unchecked, Reason: reason, Missing: true} }
	found := before.Lookup(receiver, name)
	old, on := built(found)
	if len(old) == 0 {
		old = found
	}
	switch {
	case len(old) == 0 && before.Unread != "":
		return unchecked("in the version in use, " + before.Unread)
	case len(old) == 0 && len(before.types[receiver]) > 0:
		return unchecked(reasonPromoted)
	case len(old) == 0:
		return unchecked(reasonNotInUse)
	case after.Missing != "":
		return missing(after.Missing)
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
			return missing("missing, but " + after.Unread)
		case isField:
			return missing(reasonNoField)
		case receiver != "":
			if why := after.mayHave(receiver, name); why != "" {
				return missing(why)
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
				return Verdict{Outcome: Unchecked, Reason: "the fields of a type that can get them from another one"}, nil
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
