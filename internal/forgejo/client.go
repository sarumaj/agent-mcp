// SPDX-License-Identifier: GPL-3.0-or-later

// Package forgejo reads pull requests and Actions runs through Forgejo's API (v1) and
// condenses them: the failed step's end of log, a pull request's state in one answer.
// It only reads (GET); it never re-runs, cancels, comments or merges.
package forgejo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"git.ciepiela.org/dawid/agent-mcp/internal/text"
)

// maxJSON caps a JSON response read into memory.
const maxJSON = 16 << 20

// Client is a read-only Forgejo API client.
type Client struct {
	base  string // https://host, without /api/v1
	token string
	http  *http.Client
}

// New returns a client of the instance at base, with token (empty: anonymous). hc may be nil.
func New(base, token string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	// Redirects are not followed: the token goes to the configured instance alone (Go keeps
	// the header for a subdomain, or from https to http on the same host).
	own := *hc
	own.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{base: strings.TrimRight(base, "/"), token: token, http: &own}
}

// Configured reports whether an instance URL is set.
func (c *Client) Configured() bool { return c != nil && c.base != "" }

var repoPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// splitRepo checks "owner/name" (a URL of the repository is accepted too).
func (c *Client) splitRepo(repo string) (string, error) {
	repo = strings.TrimSpace(repo)
	repo = strings.TrimPrefix(repo, c.base+"/")
	repo = strings.TrimSuffix(strings.TrimSuffix(repo, "/"), ".git")
	if !repoPattern.MatchString(repo) || strings.Contains(repo, "..") {
		return "", fmt.Errorf("repo %q is not owner/name", text.Cut(repo, 100))
	}
	return repo, nil
}

// APIError is a response of the API other than 2xx.
type APIError struct {
	Status int
	Path   string
}

func (e *APIError) Error() string {
	switch e.Status {
	case http.StatusUnauthorized:
		return fmt.Sprintf("forgejo: %s: 401 unauthorized (check the token)", e.Path)
	case http.StatusNotFound:
		return fmt.Sprintf("forgejo: %s: 404 not found (or no access)", e.Path)
	}
	if e.Status/100 == 3 {
		return fmt.Sprintf("forgejo: %s: HTTP %d redirect, not followed (check FORGEJO_URL)", e.Path, e.Status)
	}
	return fmt.Sprintf("forgejo: %s: HTTP %d", e.Path, e.Status)
}

// get performs GET /api/v1/<path> and returns the body, at most limit bytes (the rest is
// discarded, truncated reports it).
func (c *Client) get(ctx context.Context, path string, q url.Values) (io.ReadCloser, error) {
	if !c.Configured() {
		return nil, errors.New("no Forgejo configured (FORGEJO_URL)")
	}
	u := c.base + "/api/v1/" + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("forgejo: %s: bad request", path)
	}
	req.Header.Set("Accept", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "token "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// url.Error names the URL, which holds no secret (the token is a header).
		return nil, fmt.Errorf("forgejo: %s: %w", path, unwrapURL(err))
	}
	if resp.StatusCode/100 != 2 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		return nil, &APIError{Status: resp.StatusCode, Path: path}
	}
	return resp.Body, nil
}

func unwrapURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

func (c *Client) getJSON(ctx context.Context, path string, q url.Values, v any) error {
	body, err := c.get(ctx, path, q)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	if err := json.NewDecoder(io.LimitReader(body, maxJSON)).Decode(v); err != nil {
		return fmt.Errorf("forgejo: %s: unexpected response", path)
	}
	return nil
}

// The shapes below are the fields of Forgejo's API (v1) the tools read.

// User is a user as the API names one.
type User struct {
	Login string `json:"login"`
}

// Label is an issue or pull request label.
type Label struct {
	Name string `json:"name"`
}

// Pull is a pull request (GET repos/{o}/{r}/pulls/{n}).
type Pull struct {
	Number       int     `json:"number"`
	Title        string  `json:"title"`
	Body         string  `json:"body"`
	State        string  `json:"state"`
	Draft        bool    `json:"draft"`
	Mergeable    bool    `json:"mergeable"`
	Merged       bool    `json:"merged"`
	MergedAt     *string `json:"merged_at"`
	HTMLURL      string  `json:"html_url"`
	User         User    `json:"user"`
	Labels       []Label `json:"labels"`
	Comments     int     `json:"comments"`
	Additions    int     `json:"additions"`
	Deletions    int     `json:"deletions"`
	ChangedFiles int     `json:"changed_files"`
	UpdatedAt    string  `json:"updated_at"`
	Requested    []User  `json:"requested_reviewers"`
	Head         struct {
		Ref   string `json:"ref"`
		Label string `json:"label"`
		Sha   string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

// Run is an Actions run (GET repos/{o}/{r}/actions/runs).
type Run struct {
	ID         int64  `json:"id"`
	Index      int64  `json:"index_in_repo"`
	Title      string `json:"title"`
	WorkflowID string `json:"workflow_id"`
	Status     string `json:"status"`
	Event      string `json:"event"`
	CommitSha  string `json:"commit_sha"`
	PrettyRef  string `json:"prettyref"`
	HTMLURL    string `json:"html_url"`
	Created    string `json:"created"`
}

// Job is a run's job (GET …/actions/runs/{id}/jobs, a bare array; GET …/actions/jobs/{id}
// with its steps).
type Job struct {
	ID      int64  `json:"id"`
	RunID   int64  `json:"run_id"`
	Name    string `json:"name"`
	Status  string `json:"status"`
	Attempt int    `json:"attempt"`
	HTMLURL string `json:"html_url"`
	Steps   []Step `json:"steps"`
}

// Step is a job's step.
type Step struct {
	Number  int    `json:"number"`
	Name    string `json:"name"`
	Status  string `json:"status"`
	Started string `json:"started"`
	Stopped string `json:"stopped"`
}

// CombinedStatus is GET repos/{o}/{r}/commits/{sha}/status.
type CombinedStatus struct {
	State    string `json:"state"`
	Statuses []struct {
		Context     string `json:"context"`
		Status      string `json:"status"`
		Description string `json:"description"`
		TargetURL   string `json:"target_url"`
	} `json:"statuses"`
}

// Review is GET repos/{o}/{r}/pulls/{n}/reviews.
type Review struct {
	User        User   `json:"user"`
	State       string `json:"state"`
	Body        string `json:"body"`
	Stale       bool   `json:"stale"`
	Dismissed   bool   `json:"dismissed"`
	Official    bool   `json:"official"`
	Comments    int    `json:"comments_count"`
	SubmittedAt string `json:"submitted_at"`
}

// Comment is GET repos/{o}/{r}/issues/{n}/comments.
type Comment struct {
	ID        int64  `json:"id"`
	User      User   `json:"user"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}
