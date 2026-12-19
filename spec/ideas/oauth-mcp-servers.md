---
format: https://specscore.org/idea-specification
status: Draft
---

# Idea: Private and public OAuth MCP servers

**Status:** Draft
**Date:** 2026-12-16
**Owner:** alex
**Promotes To:** —
**Supersedes:** —
**Related Ideas:** —

## Problem Statement

How Might We let AI coding agents reach CodeGrapher's code graph through MCP servers that users sign in to with OAuth, both as a private server the user self-hosts and as a public server hosted by CodeGrapher?

## Context

Tracked as [code-grapher/codegrapher#92](https://github.com/code-grapher/codegrapher/issues/92).

Alexander (2026-12-16): "code graph MCP is the most relevant to us. We should
target it and also implement private & public OAuth MCP servers (private self
hosted, public hosted by us)". He also asked to create a GitHub issue and a
SpecsCore idea on the MCP server for CodeGrapher.

MCP is the Model Context Protocol, the protocol AI coding agents use to call
tools.

Today CodeGrapher has a local MCP server: `codegrapher serve --mcp`
(`internal/cli/serve.go`, flag help "Serve MCP over stdio"). It is a JSON-RPC
2.0 loop over newline-delimited JSON on the MCP stdio transport
(`mcp/server.go`), reading from standard input and writing to standard output
(`server.Serve(runCtx, os.Stdin, ...)` in `internal/cli/serve.go`), on the
same machine as the agent. The code has no OAuth MCP server, private or public.

## Recommended Direction

Implement two OAuth MCP servers:

1. **Private, self-hosted.** The operator runs it themselves and signs in with OAuth.
2. **Public, hosted by CodeGrapher.** CodeGrapher hosts it, and users sign in with OAuth.

The local stdio server (`codegrapher serve --mcp`) stays as it is.

No further design decisions have been made. Undecided points are listed under
Open Questions.

## Alternatives Considered

None recorded yet.

## MVP Scope

TBD. The MVP is not defined yet; the OAuth flow, identity provider, index
scope, access and pricing questions under Open Questions need answers first.

## Not Doing (and Why)

- Changing or removing the local stdio MCP server (`codegrapher serve --mcp`) — it stays as it is (#92)
- Website claims about the OAuth servers before they exist — the CodeGrapher website should describe only the local MCP server until these servers exist (#92)

## Key Assumptions to Validate

| Tier | Assumption | How to validate |
|------|------------|-----------------|
| Must-be-true | None recorded yet. | TBD once the open questions are answered. |

## SpecsCore Integration

- **New Features this would create:** TBD at spec time
- **Existing Features affected:** none recorded yet
- **Dependencies:** [#92](https://github.com/code-grapher/codegrapher/issues/92)

## Open Questions

- Which OAuth flow and identity provider does each server use?
- Does the private server serve one repository index or several?
- Who can reach the public hosted server, and how is a repository connected to it?
- Is the public server a paid or a free service?

---
*This document follows the https://specscore.org/idea-specification*
