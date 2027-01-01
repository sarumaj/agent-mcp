// SPDX-License-Identifier: GPL-3.0-or-later

package forgejo

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"
	"time"

	"git.ciepiela.org/dawid/agent-mcp/internal/text"
)

// Caps of ci_failures.
const (
	DefaultLogLines = 80
	MaxLogLines     = 300
	maxLineBytes    = 400
	maxJobBytes     = 16 << 10
	maxLogBytes     = 64 << 20 // a log past this is read no further
	maxFailedJobs   = 6
)

// CIOptions selects what ci_failures looks at: a pull request's head, a run, or else the
// head of the default branch.
type CIOptions struct {
	Repo  string
	PR    int
	RunID int64
	Lines int
}

// CIFailures writes the failed jobs of the selected runs, each with the failing step and the
// end of that step's log, into w.
func (c *Client) CIFailures(ctx context.Context, o CIOptions, w *text.Builder) error {
	repo, err := c.splitRepo(o.Repo)
	if err != nil {
		return err
	}
	lines := o.Lines
	if lines <= 0 {
		lines = DefaultLogLines
	}
	if lines > MaxLogLines {
		lines = MaxLogLines
	}

	var runs []Run
	switch {
	case o.RunID > 0:
		var r Run
		if err := c.getJSON(ctx, fmt.Sprintf("repos/%s/actions/runs/%d", repo, o.RunID), nil, &r); err != nil {
			return err
		}
		runs = []Run{r}
		w.Printf("%s run %d\n", repo, o.RunID)
	default:
		sha, what, err := c.headSha(ctx, repo, o.PR)
		if err != nil {
			return err
		}
		runs, err = c.latestRuns(ctx, repo, sha)
		if err != nil {
			return err
		}
		w.Printf("%s %s, head %s\n", repo, what, short(sha))
		if len(runs) == 0 {
			w.WriteString("no Actions runs for this commit\n")
			return nil
		}
	}

	var failed []Run
	for _, r := range runs {
		w.Printf("- %s (run %d, #%d): %s\n", r.WorkflowID, r.ID, r.Index, r.Status)
		if r.Status == "failure" {
			failed = append(failed, r)
		}
	}
	if len(failed) == 0 {
		w.WriteString("no failed runs\n")
		return nil
	}
	shown := 0
	for _, r := range failed {
		var jobs []Job
		if err := c.getJSON(ctx, fmt.Sprintf("repos/%s/actions/runs/%d/jobs", repo, r.ID), nil, &jobs); err != nil {
			return err
		}
		for _, j := range jobs {
			if j.Status != "failure" {
				continue
			}
			if shown == maxFailedJobs {
				w.Printf("[more failed jobs left out: at most %d are shown]\n", maxFailedJobs)
				return nil
			}
			shown++
			if err := c.writeJob(ctx, repo, r, j.ID, lines, w); err != nil {
				w.Printf("\n## %s / %s: %v\n", r.WorkflowID, j.Name, err)
			}
		}
	}
	if shown == 0 {
		w.WriteString("the failed runs have no failed job (cancelled or not started)\n")
	}
	return nil
}

// headSha returns the commit to look at: the pull request's head, else the default branch's.
func (c *Client) headSha(ctx context.Context, repo string, pr int) (string, string, error) {
	if pr > 0 {
		var p Pull
		if err := c.getJSON(ctx, fmt.Sprintf("repos/%s/pulls/%d", repo, pr), nil, &p); err != nil {
			return "", "", err
		}
		return p.Head.Sha, fmt.Sprintf("PR #%d", pr), nil
	}
	var r struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := c.getJSON(ctx, "repos/"+repo, nil, &r); err != nil {
		return "", "", err
	}
	var b struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if err := c.getJSON(ctx, fmt.Sprintf("repos/%s/branches/%s", repo, url.PathEscape(r.DefaultBranch)), nil, &b); err != nil {
		return "", "", err
	}
	return b.Commit.ID, "branch " + r.DefaultBranch, nil
}

// latestRuns returns the newest run of each workflow for sha. The list needs page with limit
// (limit alone is ignored and returns every run).
func (c *Client) latestRuns(ctx context.Context, repo, sha string) ([]Run, error) {
	var list struct {
		Runs []Run `json:"workflow_runs"`
	}
	q := url.Values{"head_sha": {sha}, "limit": {"50"}, "page": {"1"}}
	if err := c.getJSON(ctx, fmt.Sprintf("repos/%s/actions/runs", repo), q, &list); err != nil {
		return nil, err
	}
	latest := map[string]Run{}
	for _, r := range list.Runs {
		if r.CommitSha != "" && r.CommitSha != sha {
			continue
		}
		if cur, ok := latest[r.WorkflowID]; !ok || r.ID > cur.ID {
			latest[r.WorkflowID] = r
		}
	}
	out := make([]Run, 0, len(latest))
	for _, r := range latest {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].WorkflowID < out[j].WorkflowID })
	return out, nil
}

// writeJob writes one failed job: its failing step and the last lines of that step's log.
func (c *Client) writeJob(ctx context.Context, repo string, r Run, jobID int64, lines int, w *text.Builder) error {
	var j Job
	if err := c.getJSON(ctx, fmt.Sprintf("repos/%s/actions/jobs/%d", repo, jobID), nil, &j); err != nil {
		return err
	}
	step := failingStep(j.Steps)
	w.Printf("\n## %s / %s (job %d, attempt %d)\n", r.WorkflowID, j.Name, j.ID, j.Attempt)
	if j.HTMLURL != "" {
		w.Printf("%s\n", j.HTMLURL)
	}
	var from, to time.Time
	if step != nil {
		w.Printf("failed step %d: %s\n", step.Number, step.Name)
		from, _ = time.Parse(time.RFC3339, step.Started)
		to, _ = time.Parse(time.RFC3339, step.Stopped)
	} else {
		w.WriteString("failed step: not known (no steps in the API), the end of the job's log:\n")
	}
	body, err := c.get(ctx, fmt.Sprintf("repos/%s/actions/jobs/%d/logs", repo, jobID), nil)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	lr := &io.LimitedReader{R: body, N: maxLogBytes}
	tail, total, inStep := TailLog(lr, from, to, lines)
	if lr.N <= 0 {
		w.Printf("(the log is longer than %d MiB: read up to there)\n", maxLogBytes>>20)
	}
	if step != nil && inStep == 0 {
		// No line carries a time inside the step: fall back to the end of the job's log.
		w.WriteString("(no log line in the step's time window; the end of the job's log)\n")
	}
	if len(tail) < total {
		w.Printf("last %d of %d lines:\n", len(tail), total)
	}
	jb := text.NewBuilder(maxJobBytes)
	for _, l := range tail {
		jb.WriteString(l + "\n")
	}
	w.WriteString("```\n" + strings.TrimSuffix(jb.String(), "\n") + "\n```\n")
	return nil
}

// failingStep picks the first failed step that is not the runner's own bookkeeping ("Set up
// job", "Complete job"), else the first failed one.
func failingStep(steps []Step) *Step {
	var first *Step
	for i := range steps {
		s := &steps[i]
		if s.Status != "failure" {
			continue
		}
		if first == nil {
			first = s
		}
		if s.Name != "Complete job" && s.Name != "Set up job" {
			return s
		}
	}
	return first
}

// TailLog reads a job log (each line "<RFC3339Nano time> <text>") and returns the last n
// lines whose time lies in [from, to] (a second's slack on both ends), without their time,
// ANSI escapes or over-long ends. With a zero from, or when no line falls in the window,
// it returns the log's last n lines. total is the number of lines the window (or log) has,
// inStep the number inside the window.
func TailLog(r io.Reader, from, to time.Time, n int) (tail []string, total, inStep int) {
	window := !from.IsZero()
	if window {
		from = from.Add(-time.Second)
		if to.IsZero() {
			to = time.Now()
		}
		to = to.Add(time.Second)
	}
	stepRing := newRing(n)
	allRing := newRing(n)
	allTotal := 0
	var last time.Time
	_ = text.Lines(r, 4<<10, func(raw string) {
		ts, rest := splitTime(raw)
		if !ts.IsZero() {
			last = ts
		}
		line := text.Cut(strings.TrimRight(text.StripANSI(rest), " \t"), maxLineBytes)
		allTotal++
		allRing.add(line)
		if window && !last.IsZero() && !last.Before(from) && !last.After(to) {
			inStep++
			stepRing.add(line)
		}
	})
	if window && inStep > 0 {
		return stepRing.lines(), inStep, inStep
	}
	return allRing.lines(), allTotal, inStep
}

func splitTime(line string) (time.Time, string) {
	sp := strings.IndexByte(line, ' ')
	if sp < 20 || sp > 40 {
		return time.Time{}, line
	}
	t, err := time.Parse(time.RFC3339Nano, line[:sp])
	if err != nil {
		return time.Time{}, line
	}
	return t, line[sp+1:]
}

type ring struct {
	buf  []string
	next int
	full bool
}

func newRing(n int) *ring { return &ring{buf: make([]string, n)} }

func (r *ring) add(s string) {
	if len(r.buf) == 0 {
		return
	}
	r.buf[r.next] = s
	r.next = (r.next + 1) % len(r.buf)
	if r.next == 0 {
		r.full = true
	}
}

func (r *ring) lines() []string {
	if !r.full {
		return append([]string(nil), r.buf[:r.next]...)
	}
	return append(append([]string(nil), r.buf[r.next:]...), r.buf[:r.next]...)
}

func short(sha string) string {
	if len(sha) > 10 {
		return sha[:10]
	}
	return sha
}
