# agent-mcp

An MCP server (stdio) that gives coding agents compact, targeted answers instead of whole files
and long logs: the passages of a knowledge checkout that match a question, why CI failed (the
failing step's end of log), a pull request's state in one call, a board issue with its
sub-issues, and heavy runs under a shared lock. One static Go binary; every answer has a hard
size cap and says when it cut something.

## Tools

| Tool               | Input                                                                     | Answer                                                                                             |
| ------------------ | ------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------- |
| `knowledge_search` | `query`, `limit` (5, at most 20)                                          | the best sections (BM25 over heading-sized chunks): file, heading, line range, a short excerpt     |
| `knowledge_get`    | `file`, `heading` (optional)                                              | one section's text, or the whole file (capped); a wrong heading lists the file's headings          |
| `ci_failures`      | `repo`, `pr` or `run_id` (else the default branch), `lines`               | the newest run of each workflow; per failed job the failing step and that step's last 80 log lines |
| `pr_status`        | `repo`, `pr`, `comments` (5)                                              | title, state, mergeable, the head's checks, reviews, the last comments, labels, linked issues      |
| `board_context`    | `issue` (a key like `ABC-12` or a UUID), `comments` (6)                   | a Multica issue: status, assignee, description, sub-issues, pull requests, recent comments         |
| `heavy_run`        | `argv` or `command` (+ `shell`), `cwd`, `wait_seconds`, `timeout_seconds` | exit code, duration, whether it waited for the lock, failure-looking lines and the last 60 lines   |

Every tool but `heavy_run` only reads: the Forgejo tools send `GET` requests, `board_context`
runs `multica issue get`, `children`, `pull-requests`, `comment list`, `agent list` and
`workspace member list`. An example answer of `ci_failures`:

```text
owner/app PR #4, head 1111111111
- ci.yml (run 55, #12): failure
- docs.yml (run 56, #13): success

## ci.yml / lint (job 101, attempt 1)
https://git.example.org/owner/app/actions/runs/12/jobs/0/attempt/1
failed step 5: pylint
last 80 of 104 lines:
src/app/module_023.py:33:0: C0301: Line too long (121/120) (line-too-long)
…
Your code has been rated at 9.99/10 -- below fail-under threshold (10)
```

### heavy_run and approvals

`heavy_run` runs a command as the server's user, in `cwd`, with the server's environment. It is
no sandbox and adds no permission of its own: an agent that may call it may run that command.
**Keep the client's normal approval of shell commands for it, and do not auto-approve it.**
Claude Code asks before an MCP tool runs like before a shell command (allow it per session, or
name `mcp__agent-mcp__heavy_run` in `permissions.ask`); Codex and Vibe have their own approval
settings per tool. Where no one should run commands through it, leave it out with
`AGENT_MCP_DISABLED_TOOLS=heavy_run`.

- `argv` is run as it is, without a shell (preferred).
- `command` is split into words: spaces separate, quotes and backslashes work as in a shell,
  nothing else does (no variables, globs, pipes or redirections: such a character is refused).
- `command` with `shell: true` runs through `/bin/sh -c`, for when it needs pipes or variables.

The lock is `flock(2)` on the file `STUDIO_HEAVY_LOCK` names, the lock `flock -w` takes, so
runs of the tool and `flock "$STUDIO_HEAVY_LOCK" …` in a shell queue behind each other. Without
the variable it runs at once and says so. The command gets the server's environment without
`FORGEJO_TOKEN` and `MULTICA_TOKEN` (other credentials of the account stay readable to it, as in
a shell). On a timeout or a cancel its process group is stopped (SIGTERM, then SIGKILL);
processes the command left behind in its group are stopped when it ends, before the lock is
released.

## Settings

The environment first, then an optional JSON file (`AGENT_MCP_CONFIG`, else
`$XDG_CONFIG_HOME/agent-mcp/config.json`, i.e. `~/.config/agent-mcp/config.json`), then defaults.

| Variable                   | File key               | Default                                               |
| -------------------------- | ---------------------- | ----------------------------------------------------- |
| `FORGEJO_URL`              | `forgejo_url`          | the only host in fj's key file                        |
| `FORGEJO_TOKEN`            | (never in the file)    | the token fj keeps for that host                      |
| `FJ_KEYS_FILE`             | `fj_keys_file`         | `$XDG_DATA_HOME/forgejo-cli/keys.json` (fj's own)     |
| `AGENT_KNOWLEDGE_DIR`      | `knowledge_dir`        | none: the knowledge tools say they are not configured |
| `AGENT_KNOWLEDGE_PATHS`    | `knowledge_paths`      | `rules,references` (directories of the checkout)      |
| `MULTICA_BIN`              | `multica_bin`          | `multica` on `PATH`, with its own sign-in             |
| `MULTICA_WORKSPACE_ID`     | `multica_workspace_id` | the CLI's current workspace                           |
| `STUDIO_HEAVY_LOCK`        | `heavy_lock`           | none: heavy runs without a lock                       |
| `AGENT_MCP_DISABLED_TOOLS` | `disabled_tools`       | none                                                  |

`agent-mcp config` prints what it resolved, the token only as set or not. The token goes only
to the configured Forgejo, as a header, over https; redirects are not followed, and no answer,
error or log carries it.

```json
{
  "forgejo_url": "https://git.example.org",
  "knowledge_dir": "/home/me/src/agent-knowledge",
  "disabled_tools": []
}
```

## Clients

Each client ends a tool call after its own timeout (often 60 seconds); `heavy_run` waits for the
lock and runs builds, so raise it for this server.

Claude Code (`claude mcp add`, a project's `.mcp.json`, or an administrator's managed MCP file);
`MCP_TOOL_TIMEOUT` (milliseconds) raises its timeout:

```sh
claude mcp add --scope user agent-mcp -- /usr/local/bin/agent-mcp
```

Codex (`~/.codex/config.toml`); `approval_mode = "prompt"` asks before every `heavy_run`:

```toml
[mcp_servers.agent-mcp]
command = "/usr/local/bin/agent-mcp"
tool_timeout_sec = 7200

[mcp_servers.agent-mcp.tools.heavy_run]
approval_mode = "prompt"
```

Mistral Vibe (`~/.vibe/config.toml`; its tools are named `agent-mcp_<tool>` and ask before they
run unless allowed):

```toml
[[mcp_servers]]
name = "agent-mcp"
transport = "stdio"
command = "/usr/local/bin/agent-mcp"
tool_timeout_sec = 7200
```

## Build and install

```sh
CGO_ENABLED=0 go build -trimpath -o agent-mcp ./cmd/agent-mcp
```

Releases (`vX.Y.Z` tags) carry static binaries for linux/amd64 and linux/arm64 with their
SHA-256 checksums (`checksums.txt`).

## Licence

Copyright (C) 2027 Dawid Ciepiela. Licensed under the
[GNU General Public License v3.0 or later](LICENSE).
