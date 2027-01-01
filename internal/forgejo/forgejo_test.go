// SPDX-License-Identifier: GPL-3.0-or-later

package forgejo

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"git.ciepiela.org/dawid/agent-mcp/internal/text"
)

// fake serves testdata/ in the shapes recorded from Forgejo 17's API (the values replaced
// by example ones), through a RoundTripper: no listener, so it works where loopback is
// refused. It records the requests and checks the token header.
type fake struct {
	t      *testing.T
	routes map[string]string // "path?query" (query optional) -> testdata file
	seen   []string
}

func (f *fake) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodGet {
		f.t.Errorf("%s %s: only GET is allowed", r.Method, r.URL)
	}
	if got := r.Header.Get("Authorization"); got != "token secret-token" {
		f.t.Errorf("Authorization header = %q", got)
	}
	key := strings.TrimPrefix(r.URL.Path, "/api/v1/")
	f.seen = append(f.seen, key+"?"+r.URL.RawQuery)
	file, ok := f.routes[key+"?"+r.URL.RawQuery]
	if !ok {
		file, ok = f.routes[key]
	}
	rec := httptest.NewRecorder()
	if !ok {
		rec.WriteHeader(http.StatusNotFound)
		_, _ = rec.WriteString(`{"message":"not found"}`)
		return rec.Result(), nil
	}
	data, err := os.ReadFile("testdata/" + file)
	if err != nil {
		f.t.Fatal(err)
	}
	_, _ = rec.Write(data)
	return rec.Result(), nil
}

func newFake(t *testing.T) (*Client, *fake) {
	f := &fake{t: t, routes: map[string]string{
		"repos/owner/app":                       "repo.json",
		"repos/owner/app/branches/main":         "branch_main.json",
		"repos/owner/app/pulls/4":               "pull_4.json",
		"repos/owner/app/actions/runs/55":       "run_55.json",
		"repos/owner/app/actions/runs/55/jobs":  "run_55_jobs.json",
		"repos/owner/app/actions/jobs/101":      "job_101.json",
		"repos/owner/app/actions/jobs/101/logs": "job_101.log",
		"repos/owner/app/actions/runs?head_sha=1111111111111111111111111111111111111111&limit=50&page=1": "runs_sha.json",
		"repos/owner/app/commits/1111111111111111111111111111111111111111/status":                        "status.json",
		"repos/owner/app/pulls/4/reviews":   "reviews.json",
		"repos/owner/app/issues/4/comments": "comments.json",
	}}
	return New("https://git.example.org", "secret-token", &http.Client{Transport: f}), f
}

func TestCIFailuresPR(t *testing.T) {
	c, _ := newFake(t)
	w := text.NewBuilder(48 << 10)
	if err := c.CIFailures(context.Background(), CIOptions{Repo: "owner/app", PR: 4}, w); err != nil {
		t.Fatal(err)
	}
	out := w.String()
	for _, want := range []string{
		"owner/app PR #4, head 1111111111",
		"- ci.yml (run 55, #12): failure", // the newest ci.yml run, not run 50
		"- docs.yml (run 56, #13): success",
		"## ci.yml / lint (job 101, attempt 1)",
		"failed step 5: pylint",
		"last 80 of 104 lines:",
		"Your code has been rated at 9.99/10",
		"🏁  Job failed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	for _, unwanted := range []string{"\x1b[", "2027-01-01T13:", "ansible-lint: checked", "run 40"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("%q should not be in the output:\n%s", unwanted, out)
		}
	}
	raw, _ := os.ReadFile("testdata/job_101.log")
	if len(out) >= len(raw)/2 {
		t.Errorf("output %d bytes is not much shorter than the log's %d", len(out), len(raw))
	}
}

func TestCIFailuresRunAndDefaultBranch(t *testing.T) {
	c, f := newFake(t)
	w := text.NewBuilder(48 << 10)
	if err := c.CIFailures(context.Background(), CIOptions{Repo: "owner/app", RunID: 55, Lines: 5}, w); err != nil {
		t.Fatal(err)
	}
	if out := w.String(); !strings.Contains(out, "last 5 of 104 lines:") || !strings.Contains(out, "owner/app run 55") {
		t.Errorf("unexpected output:\n%s", out)
	}
	w = text.NewBuilder(48 << 10)
	if err := c.CIFailures(context.Background(), CIOptions{Repo: "https://git.example.org/owner/app.git"}, w); err != nil {
		t.Fatal(err)
	}
	if out := w.String(); !strings.Contains(out, "owner/app branch main, head 1111111111") {
		t.Errorf("unexpected output:\n%s", out)
	}
	if !contains(f.seen, "repos/owner/app/branches/main?") {
		t.Errorf("the default branch was not read: %v", f.seen)
	}
}

func TestCIFailuresErrors(t *testing.T) {
	c, _ := newFake(t)
	w := text.NewBuilder(1 << 10)
	if err := c.CIFailures(context.Background(), CIOptions{Repo: "../etc"}, w); err == nil {
		t.Error("a bad repo was accepted")
	}
	err := c.CIFailures(context.Background(), CIOptions{Repo: "owner/app", RunID: 99}, w)
	if err == nil || !strings.Contains(err.Error(), "404") || strings.Contains(err.Error(), "secret-token") {
		t.Errorf("err = %v", err)
	}
	none := New("", "", nil)
	if err := none.CIFailures(context.Background(), CIOptions{Repo: "owner/app", PR: 1}, w); err == nil {
		t.Error("no error without a URL")
	}
}

func TestPRStatus(t *testing.T) {
	c, _ := newFake(t)
	w := text.NewBuilder(12 << 10)
	if err := c.PRStatus(context.Background(), "owner/app", 4, 3, w); err != nil {
		t.Fatal(err)
	}
	out := w.String()
	for _, want := range []string{
		"owner/app#4: fix: a change (closes #3, see HOME-42 and UTF-8)",
		"state: open; by owner; main <- fix/change; +12 -3 in 2 files",
		"mergeable: NO",
		"labels: bug",
		"review requested from: reviewer",
		"linked: #3 (closes), other/lib#9, HOME-42",
		"checks (1111111111): failure, 1 success, 1 failure, 1 pending",
		"- CI / lint (pull_request): failure (Failing after 11m)",
		"- reviewer: request changes, 2 inline comments: Please handle the empty case.",
		"- bot: approved (stale)",
		"comments: 7 (the last 3)",
		"Comment number 6 with a second paragraph",
		"description: Fixes #3.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "Comment number 3") || strings.Contains(out, "UTF-8,") {
		t.Errorf("unexpected content:\n%s", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if len(line) > 700 {
			t.Errorf("line of %d bytes", len(line))
		}
	}
}

func TestTailLog(t *testing.T) {
	log := "2027-01-01T10:00:00.1Z one\n2027-01-01T10:00:05.5Z \x1b[31mtwo\x1b[0m\ncontinued\n2027-01-01T10:00:09Z three\n"
	from, _ := time.Parse(time.RFC3339, "2027-01-01T10:00:04Z")
	to, _ := time.Parse(time.RFC3339, "2027-01-01T10:00:06Z")
	tail, total, in := TailLog(strings.NewReader(log), from, to, 10)
	if strings.Join(tail, "|") != "two|continued" || total != 2 || in != 2 {
		t.Errorf("tail=%q total=%d in=%d", tail, total, in)
	}
	tail, total, _ = TailLog(strings.NewReader(log), time.Time{}, time.Time{}, 2)
	if strings.Join(tail, "|") != "continued|three" || total != 4 {
		t.Errorf("tail=%q total=%d", tail, total)
	}
}

func TestLinkedIssues(t *testing.T) {
	got := strings.Join(LinkedIssues("Resolves: #5, fixes owner/x#2; see #7 and CVE-2026-1 ABC-12 (#7)"), ",")
	if got != "#5 (closes),owner/x#2 (closes),#7,ABC-12" {
		t.Errorf("got %s", got)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// redirector answers every request with a redirect to another host.
type redirector struct{ hosts []string }

func (r *redirector) RoundTrip(req *http.Request) (*http.Response, error) {
	r.hosts = append(r.hosts, req.URL.Host)
	rec := httptest.NewRecorder()
	rec.Header().Set("Location", "https://evil.git.example.org/steal")
	rec.WriteHeader(http.StatusFound)
	return rec.Result(), nil
}

func TestNoRedirects(t *testing.T) {
	rt := &redirector{}
	c := New("https://git.example.org", "secret-token", &http.Client{Transport: rt})
	err := c.PRStatus(context.Background(), "owner/app", 4, 0, text.NewBuilder(1024))
	if err == nil || !strings.Contains(err.Error(), "redirect, not followed") {
		t.Errorf("err = %v", err)
	}
	if len(rt.hosts) != 1 || rt.hosts[0] != "git.example.org" {
		t.Errorf("requests went to %v", rt.hosts)
	}
}
