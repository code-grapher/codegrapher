# Parked: multi-version code index, prototype and test

**Parked on 2026-12-25 by the owner.** Do not merge this branch. Do not delete it without asking the owner.

The decision and its reasons are on `main`, in [several versions in one index](https://github.com/code-grapher/codegrapher/blob/main/spec/features/versions-in-one-index/README.md#parked) and [shared usage of libraries](https://github.com/code-grapher/codegrapher/blob/main/spec/ideas/shared-library-usage.md#result-of-test-1).

| Folder | What it holds | How to run it |
|---|---|---|
| `prototypes/versions-in-one-index` | Builds a separate file with 13 versions of a public repository from ordinary indexes, and measures it | `run.sh <codegrapher v0.27.0> <work folder>`, about 80 seconds |
| `prototypes/upgrade-report-test` | Compares `codegrapher upgrade-report` with a build and a linter. `results.csv` has all 70 upgrades | `run-one.sh`, one upgrade at a time, about 15 seconds |

Both need Python 3 or Go, Git and the network. `run-one.sh` also needs `golangci-lint`. This is measuring code, not a start for the product.

**To pick it up again:** read the decision first. The owner proposes two indexes: the one of today for the current code, and an optional second one for versions. The prototype works that way.
