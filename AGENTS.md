# agent-mcp

An MCP server on stdio for coding agents: compact answers from a knowledge checkout, Forgejo's
Actions and pull requests, the Multica board, and heavy runs under a shared lock. One static Go
binary on the official MCP Go SDK.

## Layout

- `cmd/agent-mcp/`: the command (`serve`, the default; `config`; `version`).
- `internal/config/`: the environment, the optional JSON file (unknown keys refused) and the
  defaults; the Forgejo token from `FORGEJO_TOKEN` or fj's key file, never from the file.
- `internal/server/`: the tools, their input schemas and output caps.
- `internal/knowledge/`: Markdown cut at headings, BM25 ranking, rebuilt when a file changes.
- `internal/forgejo/`: read-only API client; `ci.go` (`ci_failures`), `pr.go` (`pr_status`).
- `internal/board/`: `board_context` through the `multica` command's JSON output.
- `internal/heavy/`: `heavy_run`: flock(2) on the lock file, process groups, trimmed output.
- `internal/text/`: ANSI stripping and the size caps.
- `e2e/`: the built binary over stdio against live services (skipped without `AGENT_MCP_E2E`).
- `scripts/`: the release build (`dist.sh`, `publish.sh`).

## Rules

- General, for anyone: no names of one deployment (hosts, people, domains) in code, docs or
  examples; examples use `example.org`.
- Every tool but `heavy_run` only reads: `GET` requests, read-only `multica` subcommands.
- No token in logs, errors or output; errors of decoding a key file never quote it.
- Every answer has a byte cap and says when it cut something.
- Commands run without a shell (fixed argument lists); `heavy_run` uses a shell only with
  `shell: true`. It is no sandbox: the client's approval is the guard (README).
- Tests use fakes in the recorded shapes of the real APIs (testdata/, values replaced by example
  ones) and no network listener (some sandboxes refuse loopback).
- Dependencies stay minimal: the SDK and the standard library; `CGO_ENABLED=0`.
- SPDX header `// SPDX-License-Identifier: GPL-3.0-or-later` on every source file.
- Commits are Conventional Commits; releases are tagged from them and CHANGELOG.md is written
  with them.
- Markdown: lines of at most 100 characters (tables and code excepted), tables aligned.

## Checks

```sh
test -z "$(gofmt -s -l .)"
go vet ./...
go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0 run
go test -race ./...
go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...
npx --yes markdownlint-cli2@0.25.0 "**/*.md" "#**/testdata/**"
npx --yes cspell@10.7.0 --no-progress "**/*.md"
```

The live check, read-only (heavy_run runs `true`):

```sh
AGENT_MCP_E2E=1 AGENT_MCP_E2E_REPO=owner/name AGENT_MCP_E2E_PR=12 AGENT_MCP_E2E_RUN=345 \
  AGENT_MCP_E2E_ISSUE=ABC-1 AGENT_KNOWLEDGE_DIR=/path/to/checkout go test -v ./e2e/
```
