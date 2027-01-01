// SPDX-License-Identifier: GPL-3.0-or-later

// Package server offers the tools over MCP. Every tool answers in compact text with a hard
// cap on its size and says when it cut something.
package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"git.ciepiela.org/dawid/agent-mcp/internal/board"
	"git.ciepiela.org/dawid/agent-mcp/internal/config"
	"git.ciepiela.org/dawid/agent-mcp/internal/forgejo"
	"git.ciepiela.org/dawid/agent-mcp/internal/heavy"
	"git.ciepiela.org/dawid/agent-mcp/internal/knowledge"
	"git.ciepiela.org/dawid/agent-mcp/internal/text"
)

// Output caps of the tools, in bytes.
const (
	searchCap = 8 << 10
	getCap    = 16 << 10
	ciCap     = 48 << 10
	prCap     = 12 << 10
	boardCap  = 16 << 10
	heavyCap  = 32 << 10
)

// Deps are the backends of the tools; tests put fakes in.
type Deps struct {
	Knowledge *knowledge.Index
	Forgejo   *forgejo.Client
	Board     *board.Board
	HeavyLock string
	Disabled  map[string]bool
	// Secrets never appear in an answer (the Forgejo token).
	Secrets []string
}

// FromConfig builds the backends of a configuration.
func FromConfig(c *config.Config) Deps {
	var k *knowledge.Index
	if c.KnowledgeDir != "" {
		k = knowledge.New(c.KnowledgeDir, c.KnowledgePaths)
	}
	return Deps{
		Knowledge: k,
		Forgejo:   forgejo.New(c.ForgejoURL, c.ForgejoToken, nil),
		Board:     board.New(board.ExecRunner(c.MulticaBin, c.MulticaWorkspaceID)),
		HeavyLock: c.HeavyLock,
		Disabled:  c.Disabled,
		Secrets:   []string{c.ForgejoToken},
	}
}

const instructions = `Compact answers instead of whole files and long logs:
knowledge_search / knowledge_get for the house rules and tool references,
ci_failures for why CI failed (the failing step's log end only),
pr_status for a pull request's state in one call,
board_context for a board issue with its sub-issues, comments and pull requests,
heavy_run for builds and test suites under the shared heavy lock.`

// New returns the MCP server with the tools of d.
func New(version string, d Deps) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "agent-mcp", Version: version},
		&mcp.ServerOptions{Instructions: instructions})
	on := func(name string) bool { return !d.Disabled[name] }
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(false)}
	remote := &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(true)}

	if on("knowledge_search") {
		mcp.AddTool(s, &mcp.Tool{Name: "knowledge_search", Annotations: readOnly,
			Description: "Search the knowledge checkout (house rules, tool references) and return only the " +
				"best matching sections: file, heading, line range and a short excerpt. Follow up with " +
				"knowledge_get for a section's full text."},
			guard(d.Secrets, func(ctx context.Context, _ *mcp.CallToolRequest, in SearchIn) (*mcp.CallToolResult, any, error) {
				return d.search(in)
			}))
	}
	if on("knowledge_get") {
		mcp.AddTool(s, &mcp.Tool{Name: "knowledge_get", Annotations: readOnly,
			Description: "Fetch one section of a knowledge file by its heading (or the whole file, capped, " +
				"without a heading). file is the path knowledge_search shows, e.g. rules/testing.md."},
			guard(d.Secrets, func(ctx context.Context, _ *mcp.CallToolRequest, in GetIn) (*mcp.CallToolResult, any, error) {
				return d.get(in)
			}))
	}
	if on("ci_failures") {
		mcp.AddTool(s, &mcp.Tool{Name: "ci_failures", Annotations: remote,
			Description: "Why CI failed: the latest Actions run of each workflow for a pull request's head " +
				"(pr), one run (run_id), or else the default branch's head; for each failed job the " +
				"failing step and the last lines of that step's log (ANSI stripped, capped)."},
			guard(d.Secrets, func(ctx context.Context, _ *mcp.CallToolRequest, in CIIn) (*mcp.CallToolResult, any, error) {
				w := text.NewBuilder(ciCap)
				err := d.Forgejo.CIFailures(ctx, forgejo.CIOptions{Repo: in.Repo, PR: in.PR, RunID: in.RunID, Lines: in.Lines}, w)
				return result(w, err)
			}))
	}
	if on("pr_status") {
		mcp.AddTool(s, &mcp.Tool{Name: "pr_status", Annotations: remote,
			Description: "A pull request's state in one call: title, state, mergeable or conflicts, the head " +
				"commit's checks, reviews and requested changes, the last comments (truncated), labels " +
				"and the issues it names."},
			guard(d.Secrets, func(ctx context.Context, _ *mcp.CallToolRequest, in PRIn) (*mcp.CallToolResult, any, error) {
				w := text.NewBuilder(prCap)
				return result(w, d.Forgejo.PRStatus(ctx, in.Repo, in.PR, in.Comments, w))
			}))
	}
	if on("board_context") {
		mcp.AddTool(s, &mcp.Tool{Name: "board_context", Annotations: remote,
			Description: "A board (Multica) issue by key (ABC-123) or UUID: status, assignee, the description " +
				"(truncated), sub-issues with their status, linked pull requests and recent comments. " +
				"Read-only."},
			guard(d.Secrets, func(ctx context.Context, _ *mcp.CallToolRequest, in BoardIn) (*mcp.CallToolResult, any, error) {
				w := text.NewBuilder(boardCap)
				return result(w, d.Board.Context(ctx, in.Issue, in.Comments, w))
			}))
	}
	if on("heavy_run") {
		mcp.AddTool(s, &mcp.Tool{Name: "heavy_run",
			Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true), OpenWorldHint: ptr(true)},
			Description: "Run a heavy command (a build, a test suite, a linter over a tree) under the shared " +
				"heavy lock, one at a time across agents, and get back the exit code, the duration, " +
				"whether it waited, and the trimmed output (failure-looking lines and the last lines). " +
				"Give argv (run as is, preferred) or command (split into words, no shell; shell=true " +
				"runs it with sh -c). It runs as you would in a shell: approve it like a shell command."},
			guard(d.Secrets, func(ctx context.Context, _ *mcp.CallToolRequest, in HeavyIn) (*mcp.CallToolResult, any, error) {
				return d.heavy(ctx, in)
			}))
	}
	return s
}

// SearchIn is knowledge_search's input.
type SearchIn struct {
	Query string `json:"query" jsonschema:"words to look for, e.g. 'heavy lock' or 'renovate automerge'"`
	Limit int    `json:"limit,omitempty" jsonschema:"at most this many sections (default 5, at most 20)"`
}

// GetIn is knowledge_get's input.
type GetIn struct {
	File    string `json:"file" jsonschema:"the file as knowledge_search shows it, e.g. rules/testing.md"`
	Heading string `json:"heading,omitempty" jsonschema:"the section's heading (or a part of it); empty: the whole file"`
}

// CIIn is ci_failures' input.
type CIIn struct {
	Repo  string `json:"repo" jsonschema:"owner/name"`
	PR    int    `json:"pr,omitempty" jsonschema:"a pull request number: its head commit's runs"`
	RunID int64  `json:"run_id,omitempty" jsonschema:"an Actions run id (the API's id, not the run number)"`
	Lines int    `json:"lines,omitempty" jsonschema:"log lines per failed step (default 80, at most 300)"`
}

// PRIn is pr_status' input.
type PRIn struct {
	Repo     string `json:"repo" jsonschema:"owner/name"`
	PR       int    `json:"pr" jsonschema:"the pull request number"`
	Comments int    `json:"comments,omitempty" jsonschema:"the last this many comments (default 5, at most 20)"`
}

// BoardIn is board_context's input.
type BoardIn struct {
	Issue    string `json:"issue" jsonschema:"the issue key (e.g. HOME-42) or UUID"`
	Comments int    `json:"comments,omitempty" jsonschema:"recent comment threads to read (default 6, at most 20)"`
}

// HeavyIn is heavy_run's input.
type HeavyIn struct {
	Argv           []string `json:"argv,omitempty" jsonschema:"the command and its arguments, run without a shell (preferred)"`
	Command        string   `json:"command,omitempty" jsonschema:"a command line, split into words (quotes work; no variables, globs, pipes or redirections unless shell is true)"`
	Shell          bool     `json:"shell,omitempty" jsonschema:"run command with /bin/sh -c (only when it needs pipes, variables or globs)"`
	Cwd            string   `json:"cwd" jsonschema:"the absolute directory to run in"`
	WaitSeconds    int      `json:"wait_seconds,omitempty" jsonschema:"how long to wait for the lock (default 3600)"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty" jsonschema:"how long the command may run once it has the lock (default 3600, at most 21600)"`
}

func (d Deps) search(in SearchIn) (*mcp.CallToolResult, any, error) {
	if d.Knowledge == nil {
		return nil, nil, errors.New("no knowledge checkout configured (AGENT_KNOWLEDGE_DIR)")
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 5
	}
	if limit > 20 {
		limit = 20
	}
	hits, total, err := d.Knowledge.Search(in.Query, limit)
	if err != nil {
		return nil, nil, err
	}
	w := text.NewBuilder(searchCap)
	if total == 0 {
		w.Printf("no section matches %q\n", in.Query)
		return result(w, nil)
	}
	w.Printf("%d of %d matching sections for %q:\n", len(hits), total, in.Query)
	for i, h := range hits {
		w.Printf("\n%d. %s:%d-%d  %s  (score %.1f)\n", i+1, h.File, h.StartLine, h.EndLine, h.Heading, h.Score)
		for _, e := range h.Excerpt {
			w.Printf("   %s\n", text.Cut(e, 240))
		}
	}
	return result(w, nil)
}

func (d Deps) get(in GetIn) (*mcp.CallToolResult, any, error) {
	if d.Knowledge == nil {
		return nil, nil, errors.New("no knowledge checkout configured (AGENT_KNOWLEDGE_DIR)")
	}
	secs, outline, err := d.Knowledge.Get(in.File, in.Heading)
	if err != nil {
		if len(outline) > 0 {
			err = fmt.Errorf("%w; its headings: %s", err, text.Cut(strings.Join(outline, " | "), 2000))
		}
		return nil, nil, err
	}
	w := text.NewBuilder(getCap)
	for i, s := range secs {
		if i > 0 {
			w.WriteString("\n")
		}
		w.Printf("%s:%d-%d  %s\n", s.File, s.StartLine, s.EndLine, s.Heading)
		for _, l := range s.Lines {
			w.WriteString(l + "\n")
			if w.Truncated() {
				break
			}
		}
	}
	return result(w, nil)
}

func (d Deps) heavy(ctx context.Context, in HeavyIn) (*mcp.CallToolResult, any, error) {
	res, err := heavy.Run(ctx, heavy.Request{
		Argv:    in.Argv,
		Command: in.Command,
		Shell:   in.Shell,
		Cwd:     in.Cwd,
		Wait:    time.Duration(in.WaitSeconds) * time.Second,
		Timeout: time.Duration(in.TimeoutSeconds) * time.Second,
		Lock:    d.HeavyLock,
	})
	if err != nil {
		return nil, nil, err
	}
	w := text.NewBuilder(heavyCap)
	res.Format(w)
	r := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: w.String()}}}
	r.IsError = res.Failed()
	return r, nil, nil
}

func result(w *text.Builder, err error) (*mcp.CallToolResult, any, error) {
	if err != nil {
		return nil, nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: w.String()}}}, nil, nil
}

// errorCap bounds an error's text: errors may quote an argument.
const errorCap = 2 << 10

// guard wraps a handler: an error becomes a capped error result, and no answer carries one of
// secrets (the Forgejo token), whatever a log or a comment quoted.
func guard[In any](secrets []string, h mcp.ToolHandlerFor[In, any]) mcp.ToolHandlerFor[In, any] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		res, out, err := h(ctx, req, in)
		if err != nil {
			res = &mcp.CallToolResult{IsError: true,
				Content: []mcp.Content{&mcp.TextContent{Text: text.Cut(err.Error(), errorCap)}}}
		}
		if res != nil {
			for _, c := range res.Content {
				if tc, ok := c.(*mcp.TextContent); ok {
					tc.Text = redact(tc.Text, secrets)
				}
			}
		}
		return res, out, nil
	}
}

func redact(s string, secrets []string) string {
	for _, v := range secrets {
		if len(v) >= 8 {
			s = strings.ReplaceAll(s, v, "[redacted]")
		}
	}
	return s
}

func ptr[T any](v T) *T { return &v }
