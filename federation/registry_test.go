package federation

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/specscore/specscore-cli/pkg/projectdef"
)

func initGitRepo(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); os.IsNotExist(err) {
		runGit("init")
		runGit("config", "user.email", "test@example.com")
		runGit("config", "user.name", "Test User")
	}
	for rel, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit("add", ".")
	runGit("commit", "-m", "commit")
	return runGit("rev-parse", "HEAD")
}

func TestRegistryParsingAndNoSpecscoreProjectsAutoDiscovery(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()

	reg, err := NewRegistryFromFlags(
		[]string{"acme/alpha=" + dirA + ",github.com/acme/beta=" + dirB},
		"acme/ignored=/tmp/ignored",
	)
	if err != nil {
		t.Fatalf("NewRegistryFromFlags: %v", err)
	}
	if _, got, ok, _, _ := reg.Lookup("github.com/acme/alpha"); !ok || got != dirA {
		t.Fatalf("Lookup acme/alpha got (%q, %v), want %q", got, ok, dirA)
	}
	if _, got, ok, _, _ := reg.Lookup("acme/beta"); !ok || got != dirB {
		t.Fatalf("Lookup acme/beta got (%q, %v), want %q", got, ok, dirB)
	}
	if _, _, ok, _, _ := reg.Lookup("acme/ignored"); ok {
		t.Fatal("explicit flag should override env fallback rather than silently merging ignored env")
	}

	// CODEGRAPH_REPOS fallback when flags are empty.
	regEnv, err := NewRegistryFromFlags(nil, "acme/alpha="+dirA)
	if err != nil {
		t.Fatalf("NewRegistryFromFlags env: %v", err)
	}
	if _, got, ok, _, _ := regEnv.Lookup("github.com/acme/alpha"); !ok || got != dirA {
		t.Fatalf("env Lookup got (%q, %v)", got, ok)
	}

	// Malformed specs must return error.
	if _, err := NewRegistryFromFlags([]string{"missing-equals"}, ""); err == nil {
		t.Fatal("expected error for malformed repo spec")
	}

	// Verify specscore.yaml projects: is NOT auto-discovered.
	emptyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(emptyDir, "specscore.yaml"), []byte("projects:\n  - "+dirA+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	regNil, err := NewRegistryFromFlags(nil, "")
	if err != nil || regNil != nil {
		t.Fatalf("expected nil registry without --repos/CODEGRAPH_REPOS, got (%v, %v)", regNil, err)
	}
}

func TestRegistryVerifyPinAndCrossRepoResolution(t *testing.T) {
	remoteDir := t.TempDir()
	commit1 := initGitRepo(t, remoteDir, map[string]string{
		"flows/billing.flow.yaml": `spec: openflange.org/flow/v0.1
id: billing-flow
mode: declared
systems:
  ingestor:
    kind: pipe
    outputs:
      events:
        kind: records
        guarantees:
          id: ingestor-guarantees
          completeness:
            id: zero-preserved
            includeZeroValues: true
  biller:
    kind: pipe
    inputs:
      events:
        from: ingestor.outputs.events
        expectations:
          id: biller-expectations
          completeness:
            id: assume-zeros
            includeZeroValues: true
flows:
  - id: ingestor-to-biller
    from: ingestor.outputs.events
    to: biller.inputs.events
`,
		"billing.meaning.yaml": `format: meaning/draft-1
id: billing
name: Billing
concepts:
  - id: posted-tx
    kind: event
    labels: {en: Posted transaction}
    description: A posted billing transaction.
`,
		"billing.modelspec.hcl": `entity "Invoice" {
  key = ["id"]
  property "id" { type = "uuid" }
}
`,
		"spec/features/billing/README.md": `---
format: https://specscore.org/feature-specification
status: Approved
---
# Feature: Billing

**Status:** Approved

## Behavior

#### REQ: zero-values

Zero values are preserved.

## Acceptance Criteria

### AC: zeros-kept

**Requirements:** billing#req:zero-values

**Given** a zero amount
**When** processed
**Then** kept.
`,
	})

	reg, err := NewRegistry(map[string]string{
		"acme/contracts": remoteDir,
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	// 1. Symbolic HEAD pin must be rejected.
	headStatus := reg.VerifyPin("github.com/acme/contracts", "HEAD")
	if headStatus.Status != StatusInvalidPin {
		t.Fatalf("expected StatusInvalidPin for HEAD, got %+v", headStatus)
	}

	// 2. Unmapped repo -> StatusInconclusiveOffline.
	unmapped := reg.VerifyPin("github.com/acme/unknown", commit1)
	if unmapped.Status != StatusInconclusiveOffline {
		t.Fatalf("expected StatusInconclusiveOffline for unmapped repo, got %+v", unmapped)
	}

	// 3. Missing pin -> StatusInconclusiveOffline.
	missingPin := reg.VerifyPin("github.com/acme/contracts", "")
	if missingPin.Status != StatusInconclusiveOffline {
		t.Fatalf("expected StatusInconclusiveOffline for missing pin, got %+v", missingPin)
	}

	// 4. Verified exact commit SHA -> resolves all 5 OpenFlange fragments, Meaning, Spec, ModelSpec.
	ofPins := []projectdef.RepoPin{{Repo: "github.com/acme/contracts", Ref: commit1}}
	for _, frag := range []string{
		"",
		"#system:ingestor",
		"#port:ingestor.outputs.events",
		"#flow:ingestor-to-biller",
		"#guarantee:zero-preserved",
		"#expectation:assume-zeros",
	} {
		uri := "openflange://github.com/acme/contracts/billing-flow" + frag
		res, err := reg.ResolveOpenFlange(uri, ofPins)
		if err != nil {
			t.Fatalf("ResolveOpenFlange(%s) err: %v", uri, err)
		}
		if res.PinStatus.Status != StatusVerified {
			t.Fatalf("ResolveOpenFlange(%s) status = %+v", uri, res.PinStatus)
		}
		if res.Node == nil || res.Document == nil {
			t.Fatalf("ResolveOpenFlange(%s) missing node/doc: %+v", uri, res)
		}
	}

	mRes, err := reg.ResolveMeaning("meaning://github.com/acme/contracts/posted-tx?ref="+commit1, nil)
	if err != nil || mRes.PinStatus.Status != StatusVerified || mRes.Concept == nil {
		t.Fatalf("ResolveMeaning got (%+v, %v)", mRes, err)
	}

	sRes, err := reg.ResolveSpec("specscore://github.com/acme/contracts/spec/features/billing?ref="+commit1+"#ac:zeros-kept", nil)
	if err != nil || sRes.PinStatus.Status != StatusVerified || sRes.Doc == nil {
		t.Fatalf("ResolveSpec got (%+v, %v)", sRes, err)
	}

	msRes, err := reg.ResolveModelSpec("modelspec://github.com/acme/contracts/billing.Invoice?ref="+commit1, nil)
	if err != nil || msRes.PinStatus.Status != StatusVerified || msRes.Node == nil {
		t.Fatalf("ResolveModelSpec got (%+v, %v)", msRes, err)
	}

	// 5. Advance remoteDir HEAD to commit2; pin to commit1 MUST fail with StatusPinMismatch!
	commit2 := initGitRepo(t, remoteDir, map[string]string{
		"README.md": "v2\n",
	})
	if commit2 == commit1 {
		t.Fatal("expected distinct commit2")
	}
	regAfter, err := NewRegistry(map[string]string{"acme/contracts": remoteDir})
	if err != nil {
		t.Fatal(err)
	}
	mismatch := regAfter.VerifyPin("github.com/acme/contracts", commit1)
	if mismatch.Status != StatusPinMismatch || mismatch.ExpectedPin != commit1 || mismatch.ActualHEAD != commit2 {
		t.Fatalf("expected StatusPinMismatch(expected=%s, actual=%s), got %+v", commit1, commit2, mismatch)
	}
	resMismatch, err := regAfter.ResolveOpenFlange("openflange://github.com/acme/contracts/billing-flow?ref="+commit1, nil)
	if err != nil || resMismatch.PinStatus.Status != StatusPinMismatch {
		t.Fatalf("expected ResolveOpenFlange pin_mismatch without silent match, got (%+v, %v)", resMismatch, err)
	}
}

func TestRegistryFindConsumerFlows(t *testing.T) {
	prodDir := t.TempDir()
	prodCommit := initGitRepo(t, prodDir, map[string]string{
		"flows/orders.flow.yaml": `spec: openflange.org/flow/v0.1
id: orders-stream
mode: declared
systems:
  orders:
    kind: pipe
    outputs:
      created:
        kind: records
        guarantees:
          units: cents
`,
	})

	consDir := t.TempDir()
	_ = initGitRepo(t, consDir, map[string]string{
		"flows/checkout.flow.yaml": `spec: openflange.org/flow/v0.1
id: checkout-consumer
mode: declared
pins:
  - repo: github.com/acme/orders-svc
    ref: ` + prodCommit + `
systems:
  upstream_orders:
    kind: pipe
    pipe: openflange://github.com/acme/orders-svc/orders-stream#port:orders.outputs.created
    outputs:
      created:
        kind: records
        guarantees:
          units: eur
  checkout:
    kind: pipe
    inputs:
      orders:
        from: upstream_orders.outputs.created
        expectations:
          units: cents
flows:
  - id: orders-to-checkout
    from: upstream_orders.outputs.created
    to: checkout.inputs.orders
`,
	})

	reg, err := NewRegistry(map[string]string{
		"github.com/acme/checkout-svc": consDir,
	})
	if err != nil {
		t.Fatal(err)
	}

	matches := reg.FindConsumerFlows("github.com/acme/orders-svc", prodCommit, []string{"orders-stream", "orders.outputs.created"})
	if len(matches) != 1 {
		t.Fatalf("expected 1 consumer flow match, got %d (%+v)", len(matches), matches)
	}
	if matches[0].PinStatus.Status != StatusVerified {
		t.Fatalf("expected StatusVerified on consumer flow, got %+v", matches[0].PinStatus)
	}
	if matches[0].Compat == nil || matches[0].Compat.CriticalBreaks == 0 {
		t.Fatalf("expected critical break surfaced in consumer flow compat report, got %+v", matches[0].Compat)
	}

	// If local HEAD advances away from consumer's pinned commit, FindConsumerFlows reports pin_mismatch.
	prodCommit2 := initGitRepo(t, prodDir, map[string]string{"README.md": "bumped\n"})
	mismatched := reg.FindConsumerFlows("github.com/acme/orders-svc", prodCommit2, []string{"orders-stream"})
	if len(mismatched) != 1 || mismatched[0].PinStatus.Status != StatusPinMismatch {
		t.Fatalf("expected pin_mismatch when local HEAD != consumer pin, got %+v", mismatched)
	}
}
