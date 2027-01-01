// SPDX-License-Identifier: GPL-3.0-or-later

package board

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"git.ciepiela.org/dawid/agent-mcp/internal/text"
)

// fakeRunner answers the multica subcommands board_context uses with testdata/, recorded from
// multica 0.17's JSON output (ids, names and text replaced).
func fakeRunner(t *testing.T, calls *[]string) Runner {
	files := map[string]string{
		"issue get APP-10": "issue_get.json",
		"issue get dddddddd-0000-4000-8000-000000000009":           "parent_get.json",
		"issue children dddddddd-0000-4000-8000-000000000001":      "children.json",
		"issue pull-requests dddddddd-0000-4000-8000-000000000001": "pull_requests.json",
		"issue comment list dddddddd-0000-4000-8000-000000000001":  "comments.json",
		"agent list":            "agents.json",
		"workspace member list": "members.json",
	}
	return func(_ context.Context, args ...string) ([]byte, error) {
		*calls = append(*calls, strings.Join(args, " "))
		for k, f := range files {
			if strings.HasPrefix(strings.Join(args, " "), k+" ") {
				return os.ReadFile("testdata/" + f)
			}
		}
		return nil, errors.New("multica: unknown command")
	}
}

func TestContext(t *testing.T) {
	var calls []string
	b := New(fakeRunner(t, &calls))
	w := text.NewBuilder(16 << 10)
	if err := b.Context(context.Background(), "APP-10", 0, w); err != nil {
		t.Fatal(err)
	}
	out := w.String()
	for _, want := range []string{
		"APP-10: Drive the release",
		"status: merged; priority: medium; assignee: Lead (agent)",
		"labels: release",
		"parent: APP-1 Parent issue (in_progress)",
		"## Goal",
		"[description truncated: 1500 of",
		"sub-issues: 3 (1 done, merged or cancelled)",
		"- APP-12 [in_progress] Step two (Coder (agent))",
		"- APP-13 [backlog] Step three (nobody)",
		"- owner/app#13 merged: docs: record the release plan; checks failure (1 failed)",
		"1 system notes left out",
		"- owner 2027-01-01 10:22: @Lead Thanks for the plan. Please revise it.",
		"- Lead (agent) 2027-01-01 10:23 (reply): Revised plan.",
		"- member 2027-01-01 11:21 (reply): Answered",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "warm task env") {
		t.Error("a system note is shown")
	}
	if len(out) > 4000 {
		t.Errorf("output is %d bytes", len(out))
	}
	// The names are looked up once and kept.
	_ = b.Context(context.Background(), "APP-10", 2, text.NewBuilder(16<<10))
	n := 0
	for _, c := range calls {
		if c == "agent list --output json" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("agent list ran %d times", n)
	}
	if !strings.Contains(strings.Join(calls, "\n"), "--recent 2") {
		t.Errorf("comments=2 was not passed: %v", calls)
	}
}

func TestContextRefusesBadIDs(t *testing.T) {
	var calls []string
	b := New(fakeRunner(t, &calls))
	for _, id := range []string{"", "--help", "APP-10; rm", "../x", "APP-"} {
		if err := b.Context(context.Background(), id, 0, text.NewBuilder(1024)); err == nil {
			t.Errorf("%q was accepted", id)
		}
	}
	if len(calls) != 0 {
		t.Errorf("multica ran: %v", calls)
	}
	if err := b.Context(context.Background(), "APP-99", 0, text.NewBuilder(1024)); err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Errorf("err = %v", err)
	}
}

func TestExecRunner(t *testing.T) {
	out, err := ExecRunner("echo", "ws-1")(context.Background(), "issue", "get", "APP-1")
	if err != nil || strings.TrimSpace(string(out)) != "issue get APP-1 --workspace-id ws-1" {
		t.Errorf("out=%q err=%v", out, err)
	}
	_, err = ExecRunner("false", "")(context.Background(), "issue", "get")
	if err == nil || !strings.Contains(err.Error(), "multica issue get") {
		t.Errorf("err = %v", err)
	}
}
