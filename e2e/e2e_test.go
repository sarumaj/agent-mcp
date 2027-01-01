// SPDX-License-Identifier: GPL-3.0-or-later

// Package e2e runs the built binary as an MCP client would: over stdio, against the live
// services of the environment it runs in. It only reads (heavy_run runs `true`).
//
//	AGENT_MCP_E2E=1 AGENT_MCP_E2E_REPO=owner/name AGENT_MCP_E2E_PR=12 \
//	  AGENT_MCP_E2E_RUN=345 AGENT_MCP_E2E_ISSUE=ABC-1 AGENT_KNOWLEDGE_DIR=… go test ./e2e/ -v
//
// Without AGENT_MCP_E2E the test is skipped; each part without its variable too.
package e2e

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestLive(t *testing.T) {
	if os.Getenv("AGENT_MCP_E2E") == "" {
		t.Skip("AGENT_MCP_E2E is not set")
	}
	bin := filepath.Join(t.TempDir(), "agent-mcp")
	build := exec.Command("go", "build", "-o", bin, "../cmd/agent-mcp")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "0"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: exec.Command(bin)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()

	call := func(name string, args map[string]any) string {
		t.Helper()
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var b strings.Builder
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				b.WriteString(tc.Text)
			}
		}
		out := b.String()
		t.Logf("%s %v (%d bytes, error=%v):\n%s", name, args, len(out), res.IsError, out)
		if res.IsError {
			t.Errorf("%s: tool error", name)
		}
		return out
	}

	if os.Getenv("AGENT_KNOWLEDGE_DIR") != "" {
		if out := call("knowledge_search", map[string]any{"query": "heavy lock", "limit": 3}); !strings.Contains(out, ".md:") {
			t.Errorf("knowledge_search: no passage")
		}
		call("knowledge_get", map[string]any{"file": "rules/README.md"})
	}
	repo := os.Getenv("AGENT_MCP_E2E_REPO")
	if repo != "" {
		if pr, _ := strconv.Atoi(os.Getenv("AGENT_MCP_E2E_PR")); pr > 0 {
			call("pr_status", map[string]any{"repo": repo, "pr": pr})
			call("ci_failures", map[string]any{"repo": repo, "pr": pr})
		}
		if run, _ := strconv.Atoi(os.Getenv("AGENT_MCP_E2E_RUN")); run > 0 {
			call("ci_failures", map[string]any{"repo": repo, "run_id": run})
		}
	}
	if issue := os.Getenv("AGENT_MCP_E2E_ISSUE"); issue != "" {
		call("board_context", map[string]any{"issue": issue})
	}
	call("heavy_run", map[string]any{"argv": []string{"true"}, "cwd": t.TempDir(), "wait_seconds": 5})
}
