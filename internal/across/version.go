package across

import (
	"os"
	"os/exec"
	"path"
	"path/filepath"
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

// requirement compares what user asks for with the indexed state of used.
func requirement(user, used *mod) Requirement {
	r := Requirement{By: user.repo.Name, Module: used.path, Indexed: used.repo.commit, Match: MatchUnknown}
	r.Version, _ = user.requires(used.path)
	if !printable(r.Version) {
		r.Version = ""
	}
	for _, rep := range user.file.Replaces {
		if rep.OldPath != used.path || (rep.OldVersion != "" && rep.OldVersion != r.Version) || !printable(rep.NewPath+rep.NewVersion) {
			continue
		}
		r.Replace = strings.TrimSpace(rep.NewPath + " " + rep.NewVersion)
		if rep.NewVersion == "" { // a folder: the go command uses its files as they are
			dir := filepath.FromSlash(rep.NewPath)
			if !filepath.IsAbs(dir) {
				dir = filepath.Join(user.repo.Root, filepath.FromSlash(user.dir), dir)
			}
			r.Match = MatchDifferent
			if realPath(dir) == realPath(filepath.Join(used.repo.Root, filepath.FromSlash(used.dir))) {
				r.Match = MatchSame
			}
			return r
		}
		if rep.NewPath != used.path {
			r.Match = MatchDifferent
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
		commit = gitLine(used.repo.Root, "rev-parse", "--verify", "--quiet", "refs/tags/"+path.Join(used.dir, tag)+"^{commit}")
	}
	if commit != "" {
		r.Match = MatchDifferent
		if strings.HasPrefix(r.Indexed, commit) {
			r.Match = MatchSame
		}
	}
	return r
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
