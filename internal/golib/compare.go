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
	reasonField    = "a field; uses of fields are not compared"
)

// Compare follows the name of a package from one version to another. Absence is
// only stated when it is proven.
func Compare(before, after *Package, receiver, name string) Verdict {
	unchecked := func(reason string) Verdict { return Verdict{Outcome: Unchecked, Reason: reason} }
	old := before.Lookup(receiver, name)
	switch {
	case len(old) == 0:
		return unchecked(reasonNotInUse)
	case old[0].Kind == "field":
		return unchecked(reasonField)
	case after.Missing != "":
		return unchecked(after.Missing)
	}
	now := after.Lookup(receiver, name)
	v := Verdict{Kind: old[0].Kind, Before: old[0].Text}
	if len(now) == 0 {
		if after.Unread != "" {
			return unchecked(after.Unread + ", so its absence is not proven")
		}
		if receiver != "" {
			for _, t := range after.types[receiver] {
				if t.elsewhere != "" {
					return unchecked(receiver + " " + t.elsewhere + ", which may provide it")
				}
			}
		}
		v.Outcome = Gone
		return v
	}
	for _, d := range now {
		if v.Deprecated == "" {
			v.Deprecated = d.Deprecated
		}
	}
	v.New = v.Deprecated != "" && !slices.ContainsFunc(old, func(d *Decl) bool { return d.Deprecated != "" })
	form := func(decls []*Decl, of func(*Decl) string) []string {
		out := make([]string, len(decls))
		for i, d := range decls {
			out[i] = d.Kind + " " + of(d)
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	whole := func(d *Decl) string { return d.norm }
	a, b := form(old, whole), form(now, whole)
	if slices.Equal(a, b) {
		if v.Deprecated != "" {
			v.Outcome = Deprecated
		}
		return v
	}
	v.Outcome = Changed
	visible := func(d *Decl) string { return d.visible }
	v.UnexportedOnly = slices.Equal(form(old, visible), form(now, visible))
	// Show a pair that differs: other files may declare what both have.
	x, y := old[0], now[0]
	for _, d := range old {
		if !slices.Contains(b, d.Kind+" "+d.norm) {
			x = d
			break
		}
	}
	for _, d := range now {
		if !slices.Contains(a, d.Kind+" "+d.norm) {
			y = d
			break
		}
	}
	v.Kind, v.Before, v.After = y.Kind, x.Text, y.Text
	return v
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
