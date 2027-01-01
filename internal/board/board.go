// SPDX-License-Identifier: GPL-3.0-or-later

// Package board condenses a Multica issue through the multica command's JSON output, with the
// command's own sign-in and workspace: the issue, its sub-issues, its recent comments and its
// linked pull requests. It only reads; v1 writes nothing to the board.
package board

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"git.ciepiela.org/dawid/agent-mcp/internal/text"
)

// Caps of board_context.
const (
	descriptionBytes = 1500
	commentBytes     = 400
	DefaultComments  = 6
	MaxComments      = 20
	maxChildren      = 40
	maxOutput        = 16 << 20
	namesTTL         = 10 * time.Minute
)

// Runner runs the multica command with args and returns its standard output.
type Runner func(ctx context.Context, args ...string) ([]byte, error)

// Board reads issues through a Runner.
type Board struct {
	run Runner

	mu      sync.Mutex
	names   map[string]string
	namesAt time.Time
}

// New returns a Board on run.
func New(run Runner) *Board { return &Board{run: run} }

// ExecRunner runs bin (with --workspace-id when workspace is set) without a shell and with
// the environment of the server, which carries the command's sign-in.
func ExecRunner(bin, workspace string) Runner {
	return func(ctx context.Context, args ...string) ([]byte, error) {
		if workspace != "" {
			args = append(args, "--workspace-id", workspace)
		}
		ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...) // #nosec G204 -- fixed subcommands, a checked issue id
		var stdout, stderr capped
		stdout.max, stderr.max = maxOutput, 4096
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		cmd.Env = environ()
		if err := cmd.Run(); err != nil {
			msg := text.OneLine(stderr.b.String(), 300)
			if msg == "" {
				msg = err.Error()
			}
			return nil, fmt.Errorf("multica %s: %s", strings.Join(args[:min(2, len(args))], " "), msg)
		}
		if stdout.over {
			return nil, errors.New("multica: the output is too large")
		}
		return stdout.b.Bytes(), nil
	}
}

// environ is the server's environment without FORGEJO_TOKEN: multica needs its own sign-in,
// not the server's Forgejo token.
func environ() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "FORGEJO_TOKEN=") {
			env = append(env, kv)
		}
	}
	return env
}

type capped struct {
	b    bytes.Buffer
	max  int
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.b.Len(); room < len(p) {
		c.over = true
		if room > 0 {
			c.b.Write(p[:room])
		}
		return len(p), nil
	}
	return c.b.Write(p)
}

var (
	keyPattern  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,19}-[0-9]{1,9}$`)
	uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// The shapes of multica's JSON output that board_context reads.

type issue struct {
	ID           string  `json:"id"`
	Identifier   string  `json:"identifier"`
	Title        string  `json:"title"`
	Description  *string `json:"description"`
	Status       string  `json:"status"`
	StatusName   string  `json:"status_name"`
	Priority     string  `json:"priority"`
	AssigneeType *string `json:"assignee_type"`
	AssigneeID   *string `json:"assignee_id"`
	ParentID     *string `json:"parent_issue_id"`
	UpdatedAt    string  `json:"updated_at"`
	Labels       []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

type children struct {
	Total  int `json:"total"`
	Stages []struct {
		Name   string  `json:"name"`
		Issues []issue `json:"issues"`
	} `json:"stages"`
	Unstaged []issue `json:"unstaged"`
}

type comment struct {
	ID         string `json:"id"`
	AuthorType string `json:"author_type"`
	AuthorID   string `json:"author_id"`
	Content    string `json:"content"`
	Type       string `json:"type"`
	CreatedAt  string `json:"created_at"`
	ParentID   string `json:"parent_id"`
}

type pulls struct {
	PullRequests []struct {
		Number    int     `json:"number"`
		Title     string  `json:"title"`
		State     string  `json:"state"`
		HTMLURL   string  `json:"html_url"`
		RepoOwner string  `json:"repo_owner"`
		RepoName  string  `json:"repo_name"`
		Checks    *string `json:"checks_conclusion"`
		Failed    int     `json:"checks_failed"`
	} `json:"pull_requests"`
}

// Context writes the issue's board context into w.
func (b *Board) Context(ctx context.Context, id string, comments int, w *text.Builder) error {
	id = strings.TrimSpace(id)
	if !keyPattern.MatchString(id) && !uuidPattern.MatchString(id) {
		return fmt.Errorf("issue %q is neither a key (ABC-123) nor a UUID", id)
	}
	if comments <= 0 {
		comments = DefaultComments
	}
	if comments > MaxComments {
		comments = MaxComments
	}
	out, err := b.run(ctx, "issue", "get", id, "--output", "json")
	if err != nil {
		return err
	}
	var is issue
	// The id goes back into multica's arguments: only a UUID, never something flag-shaped.
	if err := json.Unmarshal(out, &is); err != nil || !uuidPattern.MatchString(is.ID) {
		return errors.New("multica issue get: unexpected output")
	}
	names := b.lookupNames(ctx)

	status := is.Status
	if is.StatusName != "" && !strings.EqualFold(is.StatusName, is.Status) {
		status += " (" + is.StatusName + ")"
	}
	w.Printf("%s: %s\n", is.Identifier, is.Title)
	w.Printf("status: %s; priority: %s; assignee: %s; updated %s\n", status, orDash(is.Priority),
		assignee(is.AssigneeType, is.AssigneeID, names), is.UpdatedAt)
	if len(is.Labels) > 0 {
		var l []string
		for _, x := range is.Labels {
			l = append(l, x.Name)
		}
		w.Printf("labels: %s\n", strings.Join(l, ", "))
	}
	if is.ParentID != nil && uuidPattern.MatchString(*is.ParentID) {
		parent := *is.ParentID
		if out, err := b.run(ctx, "issue", "get", parent, "--output", "json", "--fields", "identifier,title,status"); err == nil {
			var p issue
			if json.Unmarshal(out, &p) == nil && p.Identifier != "" {
				parent = fmt.Sprintf("%s %s (%s)", p.Identifier, p.Title, p.Status)
			}
		}
		w.Printf("parent: %s\n", parent)
	}
	if is.Description != nil && strings.TrimSpace(*is.Description) != "" {
		d := strings.TrimSpace(*is.Description)
		w.WriteString("\ndescription:\n")
		w.WriteString(text.Cut(d, descriptionBytes))
		if len(d) > descriptionBytes {
			w.Printf("\n[description truncated: %d of %d bytes]", descriptionBytes, len(d))
		}
		w.WriteString("\n")
	}

	if out, err := b.run(ctx, "issue", "children", is.ID, "--output", "json"); err != nil {
		w.Printf("\nsub-issues: %v\n", err)
	} else {
		writeChildren(out, names, w)
	}
	if out, err := b.run(ctx, "issue", "pull-requests", is.ID, "--output", "json"); err != nil {
		w.Printf("\npull requests: %v\n", err)
	} else {
		var p pulls
		if json.Unmarshal(out, &p) == nil && len(p.PullRequests) > 0 {
			w.WriteString("\npull requests:\n")
			for _, pr := range p.PullRequests {
				checks := ""
				if pr.Checks != nil && *pr.Checks != "" {
					checks = "; checks " + *pr.Checks
				}
				if pr.Failed > 0 {
					checks += fmt.Sprintf(" (%d failed)", pr.Failed)
				}
				w.Printf("- %s/%s#%d %s: %s%s\n", pr.RepoOwner, pr.RepoName, pr.Number, pr.State,
					text.OneLine(pr.Title, 120), checks)
			}
		}
	}
	args := []string{"issue", "comment", "list", is.ID, "--output", "json", "--compact", "--recent", fmt.Sprint(comments)}
	if out, err := b.run(ctx, args...); err != nil {
		w.Printf("\ncomments: %v\n", err)
	} else {
		writeComments(out, comments, names, w)
	}
	return nil
}

func writeChildren(out []byte, names map[string]string, w *text.Builder) {
	var ch children
	if json.Unmarshal(out, &ch) != nil {
		w.WriteString("\nsub-issues: unexpected output\n")
		return
	}
	var all []issue
	for _, s := range ch.Stages {
		all = append(all, s.Issues...)
	}
	all = append(all, ch.Unstaged...)
	if len(all) == 0 {
		return
	}
	done := 0
	for _, c := range all {
		if c.Status == "done" || c.Status == "merged" || c.Status == "cancelled" {
			done++
		}
	}
	w.Printf("\nsub-issues: %d (%d done, merged or cancelled)\n", len(all), done)
	for i, c := range all {
		if i == maxChildren {
			w.Printf("[%d more sub-issues left out]\n", len(all)-maxChildren)
			break
		}
		w.Printf("- %s [%s] %s (%s)\n", c.Identifier, c.Status, text.OneLine(c.Title, 120),
			assignee(c.AssigneeType, c.AssigneeID, names))
	}
}

func writeComments(out []byte, n int, names map[string]string, w *text.Builder) {
	var list []comment
	if json.Unmarshal(out, &list) != nil {
		// Newer CLIs may wrap the list.
		var wrapped struct {
			Comments []comment `json:"comments"`
		}
		if json.Unmarshal(out, &wrapped) != nil {
			w.WriteString("\ncomments: unexpected output\n")
			return
		}
		list = wrapped.Comments
	}
	var kept []comment
	system := 0
	for _, c := range list {
		if c.Type == "system" {
			system++
			continue
		}
		kept = append(kept, c)
	}
	if len(kept) == 0 {
		return
	}
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].CreatedAt < kept[j].CreatedAt })
	from := 0
	if len(kept) > n {
		from = len(kept) - n
	}
	w.Printf("\nrecent comments (the last %d of the %d most recent threads", len(kept)-from, n)
	if system > 0 {
		w.Printf("; %d system notes left out", system)
	}
	w.WriteString("):\n")
	for _, c := range kept[from:] {
		reply := ""
		if c.ParentID != "" {
			reply = " (reply)"
		}
		who := names[c.AuthorID]
		if who == "" {
			who = c.AuthorType
		}
		w.Printf("- %s %s%s: %s\n", who, day(c.CreatedAt), reply, text.OneLine(c.Content, commentBytes))
	}
}

// lookupNames maps the ids of agents and members to their names, for ten minutes.
func (b *Board) lookupNames(ctx context.Context) map[string]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.names != nil && time.Since(b.namesAt) < namesTTL {
		return b.names
	}
	names := map[string]string{}
	if out, err := b.run(ctx, "agent", "list", "--output", "json"); err == nil {
		var agents []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if json.Unmarshal(out, &agents) == nil {
			for _, a := range agents {
				names[a.ID] = a.Name + " (agent)"
			}
		}
	}
	if out, err := b.run(ctx, "workspace", "member", "list", "--output", "json"); err == nil {
		var members []struct {
			UserID string `json:"user_id"`
			Name   string `json:"name"`
		}
		if json.Unmarshal(out, &members) == nil {
			for _, m := range members {
				names[m.UserID] = m.Name
			}
		}
	}
	b.names, b.namesAt = names, time.Now()
	return names
}

func assignee(typ, id *string, names map[string]string) string {
	if id == nil || *id == "" {
		return "nobody"
	}
	if n := names[*id]; n != "" {
		return n
	}
	t := "?"
	if typ != nil {
		t = *typ
	}
	return t + " " + (*id)[:min(8, len(*id))]
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func day(ts string) string {
	if len(ts) >= 16 {
		return strings.Replace(ts[:16], "T", " ", 1)
	}
	return ts
}
