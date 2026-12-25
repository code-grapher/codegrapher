---
format: https://specscore.org/features-index-specification
---

# Features

Feature specifications for this project.

## Index

| Feature | Status | Description |
|---------|--------|-------------|
| [Version-gated reindex](version-gated-reindex/README.md) | Stable | Gate codegrapher sync on the scanner version stored in the index: same version performs an additive sync, a changed or missing version escalates to a full reindex. |
| [Whole-repo file-node indexing](whole-repo-file-nodes/README.md) | Stable | Emit a file-level node for every non-gitignored file, not only files in recognized source languages. |
| [WB Fleet Integration](wb-fleet-integration/README.md) | Draft | Fleet-safe CodeGrapher behavior for WB-managed repositories and worktrees. |
| [SpecsCore Source Traceability](specscore-source-traceability/README.md) | Stable | Connect accepted SpecsCore source directives to canonical Feature, REQ, AC, and scenario nodes. |
| [Automatic index freshness](automatic-index-freshness/README.md) | Stable | Keep CodeGrapher indexes current automatically through one observable incremental reconciliation engine, beginning with a foreground watch command. |
| [Authenticated browser API](live-daemon-api/README.md) | Stable | Expose the one repository owned by a foreground server or background daemon through a bounded, authenticated, versioned HTTP API that the CodeGrapher.dev repository browser can consume without learning local filesystem paths. |
| [Sync initialization on demand](sync-initialize-if-missing/README.md) | Stable | Let automation explicitly initialize an unindexed repository through the normal sync command, then use incremental reconciliation thereafter. |
| [Secure remote browser API](secure-remote-browser-api/README.md) | Implementing | Serve the browser API remotely only through an authority-matching, browser-trusted HTTPS endpoint. |
| [Short answers that say what they left out](bounded-answers/README.md) | Implementing | An agent asks who calls a function. It gets a short answer that starts with production code and says how many results it left out, so it neither runs out of context nor believes that 20 callers are all of them. |
| [Answers across cloned repositories](across-repos/README.md) | Implementing | I work in one repository. I ask who calls a shared function, and CodeGrapher also looks in the other repositories that I have cloned. Each keeps its own index, so I build nothing extra. |
| [Install](install/README.md) | Implementing | `codegrapher install` lists and installs the fleet CLIs relevant to codegrapher, and `codegrapher upgrade` reports and upgrades every installed catalog CLI plus codegrapher itself, both built entirely on the shared [CLI Install Command Library](https://github.com/strongo/cli-helpers/blob/main/spec/features/cli-install/README.md). `codegrapher self-update` is `codegrapher upgrade codegrapher`: both reach the identical library call, because codegrapher is always upgraded last and classified from its own self-update Config, never a `PATH` probe of its own binary. |
| [Test-writing context bundle](test-context/README.md) | Implementing | `codegrapher context <symbol...>` returns everything a test writer needs about a set of symbols in one bounded read: source, the types each symbol touches, its direct callees as signatures, existing tests that already exercise it, and (with `--for test`) the package's test helpers and fakes. One call replaces the turn-by-turn sequence of `node --source`, `node --relations`, and `callees` that a coverage-writing agent currently repeats per symbol. |
| [OpenFlange Integration](openflange-integration/README.md) | Draft | Index OpenFlange pipe manifests (`OPENFLANGE.md`), pipelines (`pipeline.yaml`), descriptive flows (`flow.yaml`), and source-code `openflange:` directives into the CodeGrapher knowledge graph, and perform deterministic static contract compatibility analysis across producer guarantees and consumer expectations. |
| [CodeGrapher Intelligence & Progressive Context Compiler](codegrapher-intelligence/README.md) | Draft | Compile lazy, dependency-freshness-verified intelligence nodes across three explicit knowledge layers (authoritative spec, deterministic graph, derived intelligence), expose progressive context compiler operations with bounded reuse scopes, and support five-level semantic change intelligence including OpenFlange flow comparisons. |
| [Cross-module Go references](cross-module-go-references/README.md) | Draft | Link Go references between the modules of one index, and keep those links equal to a fresh index after every sync. |
| [Several versions in one index](versions-in-one-index/README.md) | Approved | One index answers for the current code and for chosen earlier versions, such as releases. Each stored symbol and link says from which version to which it existed, so what did not change is stored once. |
| [Upgrade report for a library](upgrade-report/README.md) | Implementing | Before I upgrade a library, CodeGrapher lists which of its functions I use are gone, changed or deprecated in the other version. A library author gets the reverse: who uses a function, in which version. |
| [History of an element](element-history/README.md) | Approved | For a function, type or other symbol, CodeGrapher shows when it appeared, changed, moved or disappeared: in the CLI, the API and the browser. |

## Open Questions

None at this time.

---
*This document follows the https://specscore.org/features-index-specification*
