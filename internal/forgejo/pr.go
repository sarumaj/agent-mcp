// SPDX-License-Identifier: GPL-3.0-or-later

package forgejo

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"git.ciepiela.org/dawid/agent-mcp/internal/text"
)

// Caps of pr_status.
const (
	DefaultComments = 5
	MaxComments     = 20
	commentBytes    = 400
	bodyBytes       = 600
)

// PRStatus writes a pull request's state in one answer: title, state, mergeability, the
// head's checks, reviews, the last comments, labels and the issues it names.
func (c *Client) PRStatus(ctx context.Context, repoArg string, number, comments int, w *text.Builder) error {
	repo, err := c.splitRepo(repoArg)
	if err != nil {
		return err
	}
	if number <= 0 {
		return fmt.Errorf("pr must be a pull request number")
	}
	if comments <= 0 {
		comments = DefaultComments
	}
	if comments > MaxComments {
		comments = MaxComments
	}
	var p Pull
	if err := c.getJSON(ctx, fmt.Sprintf("repos/%s/pulls/%d", repo, number), nil, &p); err != nil {
		return err
	}
	state := p.State
	switch {
	case p.Merged:
		state = "merged"
		if p.MergedAt != nil {
			state += " " + *p.MergedAt
		}
	case p.Draft && p.State == "open":
		state = "open (draft)"
	}
	w.Printf("%s#%d: %s\n", repo, p.Number, p.Title)
	w.Printf("state: %s; by %s; %s <- %s; +%d -%d in %d files\n", state, p.User.Login,
		p.Base.Ref, branch(p), p.Additions, p.Deletions, p.ChangedFiles)
	if p.State == "open" && !p.Merged {
		if p.Mergeable {
			w.WriteString("mergeable: yes\n")
		} else {
			w.WriteString("mergeable: NO (conflicts with the base, or not yet checked)\n")
		}
	}
	if len(p.Labels) > 0 {
		var names []string
		for _, l := range p.Labels {
			names = append(names, l.Name)
		}
		w.Printf("labels: %s\n", strings.Join(names, ", "))
	}
	if len(p.Requested) > 0 {
		var names []string
		for _, u := range p.Requested {
			names = append(names, u.Login)
		}
		w.Printf("review requested from: %s\n", strings.Join(names, ", "))
	}
	if links := LinkedIssues(p.Title + "\n" + p.Body); len(links) > 0 {
		w.Printf("linked: %s\n", strings.Join(links, ", "))
	}
	w.Printf("url: %s\n", p.HTMLURL)

	// Checks of the head commit.
	if p.Head.Sha != "" {
		var cs CombinedStatus
		if err := c.getJSON(ctx, fmt.Sprintf("repos/%s/commits/%s/status", repo, p.Head.Sha), nil, &cs); err != nil {
			w.Printf("checks: %v\n", err)
		} else {
			writeChecks(&cs, p.Head.Sha, w)
		}
	}

	// Reviews.
	var reviews []Review
	if err := c.getJSON(ctx, fmt.Sprintf("repos/%s/pulls/%d/reviews", repo, number), nil, &reviews); err != nil {
		w.Printf("reviews: %v\n", err)
	} else {
		writeReviews(reviews, w)
	}

	// The last comments.
	if p.Comments > 0 {
		var list []Comment
		if err := c.getJSON(ctx, fmt.Sprintf("repos/%s/issues/%d/comments", repo, number), nil, &list); err != nil {
			w.Printf("comments: %v\n", err)
		} else {
			from := 0
			if len(list) > comments {
				from = len(list) - comments
			}
			w.Printf("comments: %d", len(list))
			if from > 0 {
				w.Printf(" (the last %d)", comments)
			}
			w.WriteString("\n")
			for _, cm := range list[from:] {
				w.Printf("- %s %s: %s\n", cm.User.Login, day(cm.CreatedAt), text.OneLine(cm.Body, commentBytes))
			}
		}
	}
	if b := strings.TrimSpace(p.Body); b != "" {
		w.Printf("description: %s\n", text.OneLine(b, bodyBytes))
	}
	return nil
}

func branch(p Pull) string {
	ref := p.Head.Ref
	if strings.HasPrefix(ref, "refs/pull/") && p.Head.Label != "" {
		ref = p.Head.Label
	}
	return ref
}

func writeChecks(cs *CombinedStatus, sha string, w *text.Builder) {
	if len(cs.Statuses) == 0 {
		w.Printf("checks (%s): none\n", short(sha))
		return
	}
	count := map[string]int{}
	for _, s := range cs.Statuses {
		count[s.Status]++
	}
	var parts []string
	for _, k := range []string{"success", "failure", "error", "pending", "warning"} {
		if count[k] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", count[k], k))
		}
	}
	w.Printf("checks (%s): %s, %s\n", short(sha), cs.State, strings.Join(parts, ", "))
	for _, s := range cs.Statuses {
		if s.Status == "success" {
			continue
		}
		w.Printf("- %s: %s", s.Context, s.Status)
		if s.Description != "" {
			w.Printf(" (%s)", text.OneLine(s.Description, 120))
		}
		w.WriteString("\n")
	}
}

func writeReviews(reviews []Review, w *text.Builder) {
	// The latest review of each reviewer counts; requested changes stay until they review again.
	latest := map[string]Review{}
	var order []string
	for _, r := range reviews {
		if r.State == "PENDING" || r.State == "REQUEST_REVIEW" {
			continue
		}
		if _, ok := latest[r.User.Login]; !ok {
			order = append(order, r.User.Login)
		}
		if r.State == "COMMENT" {
			if prev, ok := latest[r.User.Login]; ok && (prev.State == "APPROVED" || prev.State == "REQUEST_CHANGES") {
				continue
			}
		}
		latest[r.User.Login] = r
	}
	if len(order) == 0 {
		w.WriteString("reviews: none\n")
		return
	}
	sort.Strings(order)
	w.WriteString("reviews:\n")
	for _, u := range order {
		r := latest[u]
		state := strings.ToLower(strings.ReplaceAll(r.State, "_", " "))
		if r.Stale {
			state += " (stale)"
		}
		if r.Dismissed {
			state += " (dismissed)"
		}
		w.Printf("- %s: %s", u, state)
		if r.Comments > 0 {
			w.Printf(", %d inline comments", r.Comments)
		}
		if b := strings.TrimSpace(r.Body); b != "" {
			w.Printf(": %s", text.OneLine(b, commentBytes))
		}
		w.WriteString("\n")
	}
}

func day(ts string) string {
	if len(ts) >= 16 {
		return strings.Replace(ts[:16], "T", " ", 1)
	}
	return ts
}

var (
	closing  = regexp.MustCompile(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)\s*:?\s+((?:[\w.-]+/[\w.-]+)?#\d+)`)
	repoRef  = regexp.MustCompile(`(?:^|[\s(\[])((?:[\w.-]+/[\w.-]+)?#\d+)\b`)
	boardKey = regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,9}-\d+\b`)
)

// notBoard are prefixes of "ABC-123" words that are no board keys.
var notBoard = map[string]bool{"CVE": true, "CWE": true, "GHSA": true, "GO": true, "ISO": true,
	"RFC": true, "SHA": true, "UTF": true, "TLS": true, "HTTP": true, "PR": true}

// LinkedIssues lists the issues a title and body name: closing references first ("closes
// #12"), then other "#n" and "owner/repo#n" references, then board keys ("HOME-42").
func LinkedIssues(s string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for _, m := range closing.FindAllStringSubmatch(s, -1) {
		add(m[1] + " (closes)")
		seen[m[1]] = true
	}
	for _, m := range repoRef.FindAllStringSubmatch(s, -1) {
		add(m[1])
	}
	for _, m := range boardKey.FindAllString(s, -1) {
		if !notBoard[m[:strings.IndexByte(m, '-')]] {
			add(m)
		}
	}
	if len(out) > 15 {
		out = append(out[:15], "…")
	}
	return out
}
