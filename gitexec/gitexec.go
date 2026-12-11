// Package gitexec is the single seam through which the engine starts git.
//
// A host process that indexes several checkouts at once (the hosted indexer
// runs one job per temporary worktree) binds a credential environment to each
// checkout root with Bind. Every git command the engine starts below that root
// then carries the bound variables in its own process environment, so a
// blobless clone can fetch missing objects with the job's credential. Nothing
// is written to git config or to disk, and the process environment of the host
// is never modified, so concurrent jobs never see each other's credentials.
//
// Without a binding, commands inherit the host environment unchanged.
package gitexec

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

var (
	mu       sync.RWMutex
	bindings = map[string][]string{}
	absPath  = filepath.Abs
)

// ErrAlreadyBound is returned by Bind when root already has a binding.
var ErrAlreadyBound = errors.New("gitexec: root already bound")

// Bind registers env for every git command started in root or below it, until
// the returned release function is called. root must not already be bound, so
// two jobs never share one checkout's credential.
func Bind(root string, env []string) (release func(), err error) {
	key, err := normalize(root)
	if err != nil {
		return nil, err
	}
	mu.Lock()
	defer mu.Unlock()
	if _, exists := bindings[key]; exists {
		return nil, ErrAlreadyBound
	}
	bindings[key] = append([]string(nil), env...)
	var once sync.Once
	return func() {
		once.Do(func() {
			mu.Lock()
			delete(bindings, key)
			mu.Unlock()
		})
	}, nil
}

// Env returns the variables bound to the deepest bound root that contains dir,
// or nil when dir is not under any bound root.
func Env(dir string) []string {
	key, err := normalize(dir)
	if err != nil {
		return nil
	}
	mu.RLock()
	defer mu.RUnlock()
	best := ""
	var env []string
	for root, vars := range bindings {
		if within(key, root) && len(root) > len(best) {
			best, env = root, vars
		}
	}
	return env
}

// Command returns `git -C dir args...` carrying dir's bound environment.
func Command(dir string, args ...string) *exec.Cmd {
	return CommandContext(context.Background(), dir, args...)
}

// CommandContext is Command with a context that kills the process when done.
func CommandContext(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	if env := Env(dir); env != nil {
		cmd.Env = WithEnv(os.Environ(), env)
	}
	return cmd
}

// WithEnv returns base without git tracing variables (which could print a
// credential header) and without any variable env sets, followed by env.
func WithEnv(base, env []string) []string {
	override := make(map[string]bool, len(env))
	for _, kv := range env {
		override[name(kv)] = true
	}
	out := make([]string, 0, len(base)+len(env))
	for _, kv := range base {
		n := name(kv)
		if override[n] || strings.HasPrefix(n, "GIT_TRACE") || n == "GIT_CURL_VERBOSE" || strings.HasPrefix(n, "GIT_CONFIG_") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, env...)
}

// ExtraHeaderEnv returns the variables that make git send header on every HTTP
// request to URLs under urlPrefix (for example "https://github.com/"), using
// GIT_CONFIG_COUNT (git 2.31+) so the value never appears in argv or config.
// It also disables credential helpers and terminal prompts.
func ExtraHeaderEnv(urlPrefix, header string) []string {
	pairs := [][2]string{
		{"http." + urlPrefix + ".extraheader", header},
		{"credential.helper", ""},
	}
	env := []string{"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_COUNT=" + strconv.Itoa(len(pairs))}
	for i, p := range pairs {
		n := strconv.Itoa(i)
		env = append(env, "GIT_CONFIG_KEY_"+n+"="+p[0], "GIT_CONFIG_VALUE_"+n+"="+p[1])
	}
	return env
}

// BasicAuthHeader returns an "Authorization: Basic" header value for user and
// password, the form GitHub accepts for an installation token
// (user "x-access-token").
func BasicAuthHeader(user, password string) string {
	return "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
}

func name(kv string) string {
	if i := strings.IndexByte(kv, '='); i >= 0 {
		return kv[:i]
	}
	return kv
}

func normalize(p string) (string, error) {
	abs, err := absPath(p)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

func within(p, root string) bool {
	if p == root {
		return true
	}
	if !strings.HasSuffix(root, string(filepath.Separator)) {
		root += string(filepath.Separator)
	}
	return strings.HasPrefix(p, root)
}
