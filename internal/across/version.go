package across

import (
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"

	"golang.org/x/mod/module"
)

// Requirement compares the version that a repository's go.mod asks for with the
// commit that was indexed.
type Requirement struct {
	By      string `json:"by"` // repository whose go.mod requires Module; "" is this one
	Module  string `json:"module"`
	Version string `json:"version,omitempty"`
	// Indexed is the commit whose index was used for Module.
	Indexed string `json:"indexed,omitempty"`
	// Match is "same", "different" or "unknown".
	Match string `json:"match"`
	// Replace is the replacement go.mod gives for Module.
	Replace string `json:"replace,omitempty"`
}

// The values of Requirement.Match.
const (
	MatchSame      = "same"
	MatchDifferent = "different"
	MatchUnknown   = "unknown"
)

// requirement compares what the user of a link asks for with the indexed state
// of what it uses.
func requirement(l link) Requirement {
	user, used := l.user, l.used
	r := Requirement{By: user.repo.Name, Module: l.as, Indexed: used.repo.commit, Match: MatchUnknown}
	r.Version, _ = user.requires(l.as)
	if !printable(r.Version) {
		r.Version = ""
	}
	if rep, ok := user.file.ReplaceOf(l.as); ok && printable(rep.NewPath+rep.NewVersion) {
		r.Replace = strings.TrimSpace(rep.NewPath + " " + rep.NewVersion)
		if rep.NewVersion == "" { // the go command uses the files in the folder as they are
			r.Match = MatchSame
			return r
		}
		r.Version = rep.NewVersion
	}
	if r.Version == "" || r.Indexed == "" {
		return r
	}
	commit := ""
	if module.IsPseudoVersion(r.Version) {
		commit, _ = module.PseudoVersionRev(r.Version)
	} else {
		tag := strings.TrimSuffix(r.Version, "+incompatible")
		commit = gitLine(used.repo.Root, "rev-parse", "--verify", "--quiet", "refs/tags/"+path.Join(tagFolder(used), tag)+"^{commit}")
	}
	if commit != "" {
		r.Match = MatchDifferent
		if strings.HasPrefix(r.Indexed, commit) {
			r.Match = MatchSame
		}
	}
	return r
}

// tagFolder is the folder that prefixes the version tags of m. One for the major
// version (v2/, sub/v2/) is not part of it.
func tagFolder(m *mod) string {
	if major := majorVersion.FindString("/" + m.dir); major != "" && strings.HasSuffix(m.path, major) {
		return strings.TrimPrefix(strings.TrimSuffix("/"+m.dir, major), "/")
	}
	return m.dir
}

// gitLine runs a Git query that neither writes to the repository nor runs
// anything it configures. It returns "" on failure.
func gitLine(dir string, args ...string) string {
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "core.fsmonitor=false"}, args...)...)
	// A Git hook that calls codegrapher sets these for its own repository.
	env := slices.DeleteFunc(os.Environ(), func(v string) bool {
		return strings.HasPrefix(v, "GIT_DIR=") || strings.HasPrefix(v, "GIT_WORK_TREE=") || strings.HasPrefix(v, "GIT_INDEX_FILE=")
	})
	cmd.Env = append(env, "GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
