// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"git.ciepiela.org/dawid/agent-mcp/internal/board"
	"git.ciepiela.org/dawid/agent-mcp/internal/forgejo"
	"git.ciepiela.org/dawid/agent-mcp/internal/knowledge"
)

// forgejoFake serves the forgejo package's recorded fixtures without a listener.
type forgejoFake map[string]string

func (f forgejoFake) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	file, ok := f[strings.TrimPrefix(r.URL.Path, "/api/v1/")]
	if !ok {
		rec.WriteHeader(http.StatusNotFound)
		return rec.Result(), nil
	}
	data, err := os.ReadFile("../forgejo/testdata/" + file)
	if err != nil {
		return nil, err
	}
	_, _ = rec.Write(data)
	return rec.Result(), nil
}

func deps(t *testing.T) Deps {
	fj := forgejoFake{
		"repos/owner/app/pulls/4":                                                 "pull_4.json",
		"repos/owner/app/actions/runs":                                            "runs_sha.json",
		"repos/owner/app/actions/runs/55/jobs":                                    "run_55_jobs.json",
		"repos/owner/app/actions/jobs/101":                                        "job_101.json",
		"repos/owner/app/actions/jobs/101/logs":                                   "job_101.log",
		"repos/owner/app/pulls/4/reviews":                                         "reviews.json",
		"repos/owner/app/issues/4/comments":                                       "comments.json",
		"repos/owner/app/commits/1111111111111111111111111111111111111111/status": "status.json",
	}
	boardFiles := map[string]string{
		"issue get APP-10": "issue_get.json",
		"issue children":   "children.json",
		"agent list":       "agents.json",
	}
	run := func(_ context.Context, args ...string) ([]byte, error) {
		cmd := strings.Join(args, " ")
		for k, f := range boardFiles {
			if strings.HasPrefix(cmd, k) {
				return os.ReadFile("../board/testdata/" + f)
			}
		}
		return nil, errors.New("not recorded")
	}
	return Deps{
		Knowledge: knowledge.New("../knowledge/testdata/kb", []string{"rules", "references"}),
		Forgejo:   forgejo.New("https://git.example.org", "t", &http.Client{Transport: fj}),
		Board:     board.New(run),
		Disabled:  map[string]bool{},
	}
}

func connect(t *testing.T, d Deps) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	st, ct := mcp.NewInMemoryTransports()
	if _, err := New("test", d).Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func TestProtocol(t *testing.T) {
	cs := connect(t, deps(t))
	ctx := context.Background()
	if r := cs.InitializeResult(); r.ServerInfo.Name != "agent-mcp" || !strings.Contains(r.Instructions, "heavy_run") {
		t.Errorf("initialize = %+v", r)
	}
	list, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range list.Tools {
		names = append(names, tl.Name)
		if tl.Description == "" || tl.InputSchema == nil {
			t.Errorf("%s has no description or schema", tl.Name)
		}
		if tl.Name != "heavy_run" && (tl.Annotations == nil || !tl.Annotations.ReadOnlyHint) {
			t.Errorf("%s is not marked read-only", tl.Name)
		}
	}
	sort.Strings(names)
	if got := strings.Join(names, ","); got != "board_context,ci_failures,heavy_run,knowledge_get,knowledge_search,pr_status" {
		t.Errorf("tools = %s", got)
	}

	for _, c := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"knowledge_search", map[string]any{"query": "heavy lock"}, "rules/resources.md:10-14  Resources > Heavy runs"},
		{"knowledge_get", map[string]any{"file": "references/forgejo.md", "heading": "Runs"}, "needs page with limit"},
		{"ci_failures", map[string]any{"repo": "owner/app", "pr": 4}, "failed step 5: pylint"},
		{"pr_status", map[string]any{"repo": "owner/app", "pr": 4}, "mergeable: NO"},
		{"board_context", map[string]any{"issue": "APP-10"}, "sub-issues: 3"},
		{"heavy_run", map[string]any{"argv": []string{"echo", "hello"}, "cwd": t.TempDir()}, "exit 0 in"},
	} {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: c.tool, Arguments: c.args})
		if err != nil {
			t.Fatalf("%s: %v", c.tool, err)
		}
		out := res.Content[0].(*mcp.TextContent).Text
		if res.IsError || !strings.Contains(out, c.want) {
			t.Errorf("%s: error=%v, missing %q in\n%s", c.tool, res.IsError, c.want, out)
		}
	}

	// Tool errors come back as error results, not protocol errors.
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"knowledge_get", map[string]any{"file": "../../etc/passwd"}},
		{"ci_failures", map[string]any{"repo": "not a repo"}},
		{"board_context", map[string]any{"issue": "--help"}},
		{"heavy_run", map[string]any{"argv": []string{"false"}, "cwd": t.TempDir()}},
		{"heavy_run", map[string]any{"command": "echo $HOME", "cwd": t.TempDir()}},
	} {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: c.tool, Arguments: c.args})
		if err != nil {
			t.Fatalf("%s: %v", c.tool, err)
		}
		if !res.IsError {
			t.Errorf("%s %v: no error result", c.tool, c.args)
		}
	}
	// A missing required argument is refused by the schema.
	if res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "pr_status", Arguments: map[string]any{"repo": "owner/app"}}); err == nil && !res.IsError {
		t.Error("pr_status without pr was accepted")
	}
}

func TestDisabledTools(t *testing.T) {
	d := deps(t)
	d.Disabled = map[string]bool{"heavy_run": true}
	list, err := connect(t, d).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range list.Tools {
		if tl.Name == "heavy_run" {
			t.Error("heavy_run is offered although disabled")
		}
	}
}

func TestNoBackends(t *testing.T) {
	cs := connect(t, Deps{Forgejo: forgejo.New("", "", nil), Board: board.New(nil)})
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "knowledge_search", Arguments: map[string]any{"query": "x"}})
	if err != nil || !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "AGENT_KNOWLEDGE_DIR") {
		t.Errorf("res=%+v err=%v", res, err)
	}
}

func TestErrorsCappedAndSecretsRedacted(t *testing.T) {
	d := deps(t)
	d.Secrets = []string{"hello-secret"}
	cs := connect(t, d)
	ctx := context.Background()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "board_context", Arguments: map[string]any{"issue": strings.Repeat("x", 100000)}})
	if err != nil || !res.IsError || len(res.Content[0].(*mcp.TextContent).Text) > errorCap {
		t.Errorf("err=%v, %d bytes", err, len(res.Content[0].(*mcp.TextContent).Text))
	}
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "heavy_run", Arguments: map[string]any{"argv": []string{"echo", "hello-secret"}, "cwd": t.TempDir()}})
	if err != nil || strings.Contains(res.Content[0].(*mcp.TextContent).Text, "hello-secret") {
		t.Errorf("the secret is in the answer: %v", res.Content[0].(*mcp.TextContent).Text)
	}
}
