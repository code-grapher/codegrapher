package extract

import (
	"os"
	"path/filepath"
	"testing"
)

// repoRoot is two levels up from this package dir (internal/extract).
const repoRoot = "../.."

// readRepoFile reads a file relative to the repo root, failing the test if it
// cannot be read.
func readRepoFile(t *testing.T, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot, rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return b
}

func TestDetectSpecsCore(t *testing.T) {
	// A real SpecsCore artifact under spec/ with the specscore frontmatter.
	artifactPath := "spec/ideas/specscore-artifact-extraction.md"
	if got := DetectSpecsCore(artifactPath, readRepoFile(t, artifactPath)); !got {
		t.Errorf("DetectSpecsCore(%q) = false, want true", artifactPath)
	}

	// A plain repo-root README is not a SpecsCore artifact.
	if got := DetectSpecsCore("README.md", readRepoFile(t, "README.md")); got {
		t.Errorf("DetectSpecsCore(README.md) = true, want false")
	}

	// A .go file is never a SpecsCore artifact (wrong extension).
	if got := DetectSpecsCore("internal/extract/detect.go", []byte("package extract\n")); got {
		t.Errorf("DetectSpecsCore(.go) = true, want false")
	}

	// A .md under spec/ but WITHOUT the specscore format frontmatter.
	plainUnderSpec := "---\ntitle: notes\n---\n\n# Notes\n"
	if got := DetectSpecsCore("spec/features/notes.md", []byte(plainUnderSpec)); got {
		t.Errorf("DetectSpecsCore(spec md without frontmatter) = true, want false")
	}

	// A SpecsCore-frontmatter .md NOT under a spec/ tree is not classified.
	if got := DetectSpecsCore("docs/notes.md", readRepoFile(t, artifactPath)); got {
		t.Errorf("DetectSpecsCore(.md outside spec/) = true, want false")
	}
}
