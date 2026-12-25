package golib

import (
	"bytes"
	"go/build"
	"io"
	"path"
	"runtime"
	"strings"
)

// Platforms is a set of the platforms below, with and without cgo.
type Platforms uint32

// knownPlatforms stand for all: one for each system that libraries tell apart.
var knownPlatforms = []struct{ os, arch string }{
	{"linux", "amd64"}, {"linux", "arm64"}, {"darwin", "arm64"}, {"windows", "amd64"}, {"freebsd", "amd64"}, {"js", "wasm"},
}

// PlatformsOf returns the platforms on which a normal build uses a file. There
// are none for a file that needs a build tag, such as ignore.
func PlatformsOf(name string, data []byte) Platforms {
	var out Platforms
	ctx := build.Default
	ctx.BuildTags = nil
	ctx.JoinPath = path.Join
	ctx.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }
	for i, p := range knownPlatforms {
		ctx.GOOS, ctx.GOARCH = p.os, p.arch
		for cgo := range 2 {
			ctx.CgoEnabled = cgo == 1
			// A file whose head cannot be read may belong to any.
			if ok, err := ctx.MatchFile(path.Dir(name), path.Base(name)); ok || err != nil {
				out |= 1 << (2*i + cgo)
			}
		}
	}
	return out
}

// Here returns the platform of this machine, or else those with its system.
func Here() Platforms {
	var out Platforms
	for i, p := range knownPlatforms {
		if p.os == runtime.GOOS {
			if p.arch == runtime.GOARCH {
				return 3 << (2 * i)
			}
			out |= 3 << (2 * i)
		}
	}
	return out
}

// built returns the declarations that a normal build can use, and on which
// platforms there is one.
func built(decls []*Decl) (out []*Decl, on Platforms) {
	for _, d := range decls {
		if d.on != 0 {
			out = append(out, d)
			on |= d.on
		}
	}
	return out, on
}

// names lists the systems in a set.
func (p Platforms) names() string {
	var out []string
	for i, known := range knownPlatforms {
		if p>>(2*i)&3 != 0 && (len(out) == 0 || out[len(out)-1] != known.os) {
			out = append(out, known.os)
		}
	}
	return strings.Join(out, ", ")
}
