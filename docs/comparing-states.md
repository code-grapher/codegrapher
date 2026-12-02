# Compare two Git states

From the repository root, compare the tips of two local branches, two commits, or a revision with the local checkout. CodeGrapher reads Git objects and extracts the changed files on demand. The CLI works before `codegrapher init` and leaves the branch, staging area and persistent index untouched.

```sh
codegrapher compare --base main --head feature/service-fee
codegrapher compare --path ./orders --base HEAD~1 --head HEAD --format json
codegrapher compare --path ./orders --base HEAD --head WORKTREE
```

The default comparison is `HEAD` to `WORKTREE`. The latter includes staged, unstaged and unignored untracked files as they appear on disk. Use a fetched remote-tracking ref such as `origin/main` when needed. Comparisons use the two named endpoints directly. Choose the merge-base commit explicitly when reviewing only work since divergence.

## Read the result

The [order pricing example](examples/order-pricing-comparison.json) comes from comparing [the original function](../compare/testdata/before.go.txt) with [a branch that charges a service fee](../compare/testdata/after.go.txt). The function's signature stays the same, but its body changes and it gains two named call references.

- `files` lists Git paths added, removed or modified. A rename appears as removal and addition. Submodules and CodeGrapher index data are excluded.
- `symbols` gives before/after declaration names, kinds, file paths, signatures when available and 1-based line ranges. Matching uses the file, kind and qualified name, then declaration order for duplicate names. A moved line alone has no effect; a declaration body or documentation edit can appear as modified.
- `relationships` describes changes in distinct connections within changed source files. `evidence: extracted` identifies direct edges between nodes in a file. `evidence: reference` identifies a target by the name captured in source, including a named call. These references can be ambiguous across files. The comparison does not resolve an unchanged file's callers against a newly changed global index.
- `base.commit` and `head.commit` identify the resolved commits. For `WORKTREE`, this field identifies the checkout's HEAD; the result also reflects local files read during the request. Reopening a WORKTREE comparison reads the checkout again.
- Empty arrays mean no changes of that kind. Source files over 1 MiB and unparsed files have no symbol detail; warnings identify size limits, nonregular source files and reported extraction diagnostics. Comparisons accept at most 512 changed paths and 32 MiB of parsed source across both sides.

## Consume a comparison

Import `github.com/specscore/codegrapher/compare` and call `compare.Repository(ctx, root, base, head)`, or read schema-version-1 JSON from the CLI. The authenticated [browser API](../api/README.md) advertises the `compare` capability at `GET /codegrapher/v1/status`. Use the opaque ID returned by its repositories endpoint.

```text
GET /codegrapher/v1/repositories/{repositoryId}/compare?base=main&head=feature%2Fservice-fee
```

The response has the same shape as the CLI's JSON. The generated browser client exposes `compareRepository`. A server handles one comparison at a time; it returns 503 when busy and 413 when the input exceeds the overall limits.
