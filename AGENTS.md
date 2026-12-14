# Agent instructions for kb-mcp-go

## Project truth

- PostgreSQL is the canonical knowledge store. Markdown under `KB_PATH` is a deterministic export, never a competing source of truth.
- Chunk identity is the surrogate `chunk_id`. Never key content by file path plus heading slug.
- A chunk may be placed in multiple documents through `chunk_placements`; project membership belongs to documents, not chunks.
- Writes must go through typed operations (`finding`, `lesson`, `about`, `handoff`, `plan`, `doc`, etc.). Do not add a generic “write arbitrary markdown path” API.
- Keep the MCP surface text-compatible with the Crystal implementation unless the user explicitly approves a breaking change. The existing deliberate fixes are documented in `README.md`: multiword handbook aliases, ticket-body search previews, and filesystem traversal rejection.

## Scope boundaries

- Core compatibility: chunks, documents/placements, tags, topics, projects, search/read/write/update/delete, tickets/items.
- Personal extensions live in separately named files/tools: handbook/assets, CV, timelog, usage/weekly/triage, changelog helpers, and project merge. `KB_PERSONAL_EXTENSIONS=false` (or YAML `personal_extensions: false`) must hide them without breaking the 30 core knowledge operations.
- The dashboard, questions JSON API, curation CLI, and duplicate-scan CLI are separate surfaces; do not mix them into the MCP tool layer accidentally.

## Local rules

- Use `mise exec --` for project commands. Go is pinned in `.mise.toml`.
- Never read or print `.env*` files.
- Bug fix workflow: failing test first, fix second, show the focused test green.
- No magic numbers without a comment explaining the source of the value.
- Comment non-obvious invariants, especially schema compatibility rules.
- Commit only when asked.

## Verification

Useful focused checks:

```bash
mise exec -- go test ./internal/...
mise exec -- go test ./cmd/...
mise exec -- go vet ./...
mise exec -- go build ./cmd/kb-mcp
```

For database-backed behavior, prefer a temporary `kb_mcp_test_*` database. Never run tests against the production `kb_mcp` database unless the test is read-only and explicitly marked as such.
