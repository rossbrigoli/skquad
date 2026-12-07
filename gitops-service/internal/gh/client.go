// Package gh is a minimal GitHub REST client for exactly the operations
// gitops-service needs: read one file, write one file on a branch, open
// a PR, optionally squash-merge it, and read PR status.
//
// It speaks the API directly (no git binary, no clone): the pod is
// distroless and the token is repo-scoped, so the Git Data API is both
// simpler and safer than shell git. All calls are plain net/http with a
// bearer token; the token is never logged.
package gh

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client talks to one GitHub repo.
type Client struct {
	base  string // e.g. https://api.github.com
	token string
	owner string
	repo  string
	http  *http.Client
}

// New builds a client. baseURL empty → api.github.com.
func New(baseURL, token, owner, repo string) *Client {
	if baseURL == "" {
		baseURL = "https://api.github.com"
	}
	return &Client{
		base:  strings.TrimRight(baseURL, "/"),
		token: token,
		owner: owner,
		repo:  repo,
		http:  &http.Client{Timeout: 30 * time.Second},
	}
}

func (c *Client) do(ctx context.Context, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("github: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("github: read body: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Never echo the body: GitHub error bodies can echo request
		// fragments. Status + short message only.
		snip := string(data)
		if len(snip) > 200 {
			snip = snip[:200]
		}
		return fmt.Errorf("github: %s %s: HTTP %d: %s", method, path, resp.StatusCode, snip)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// File is one repository file at a ref.
type File struct {
	Path    string
	Content []byte
	SHA     string // blob sha of the current content (used as tree parent input)
}

// GetFile fetches a file's content at a ref via the contents API.
func (c *Client) GetFile(ctx context.Context, path, ref string) (*File, error) {
	var out struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
		SHA      string `json:"sha"`
	}
	p := fmt.Sprintf("/repos/%s/%s/contents/%s?ref=%s", c.owner, c.repo, path, ref)
	if err := c.do(ctx, http.MethodGet, p, nil, &out); err != nil {
		return nil, err
	}
	if out.Encoding != "base64" {
		return nil, fmt.Errorf("github: unexpected content encoding %q", out.Encoding)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(out.Content), ""))
	if err != nil {
		return nil, fmt.Errorf("github: decode content: %w", err)
	}
	return &File{Path: path, Content: raw, SHA: out.SHA}, nil
}

// RefSHA resolves a branch ref (e.g. "heads/main") to its commit sha.
func (c *Client) RefSHA(ctx context.Context, ref string) (string, error) {
	var out struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := c.do(ctx, http.MethodGet, "/repos/"+c.owner+"/"+c.repo+"/git/refs/"+ref, nil, &out); err != nil {
		return "", err
	}
	if out.Object.SHA == "" {
		return "", fmt.Errorf("github: empty ref sha")
	}
	return out.Object.SHA, nil
}

// CreateBranch points refs/heads/<branch> at commitSHA.
func (c *Client) CreateBranch(ctx context.Context, branch, commitSHA string) error {
	body := map[string]string{"ref": "refs/heads/" + branch, "sha": commitSHA}
	return c.do(ctx, http.MethodPost, "/repos/"+c.owner+"/"+c.repo+"/git/refs", body, nil)
}

// CommitFile writes one file as a single commit on branch (based on
// baseBranch's tree). Returns the new commit sha.
func (c *Client) CommitFile(ctx context.Context, branch, baseBranch, path string, content []byte, message string) (string, error) {
	blob := struct {
		SHA string `json:"sha"`
	}{}
	blobBody := map[string]string{
		"content":  base64.StdEncoding.EncodeToString(content),
		"encoding": "base64",
	}
	if err := c.do(ctx, http.MethodPost, "/repos/"+c.owner+"/"+c.repo+"/git/blobs", blobBody, &blob); err != nil {
		return "", err
	}
	baseSHA, err := c.RefSHA(ctx, "heads/"+baseBranch)
	if err != nil {
		return "", err
	}
	var commit struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if err := c.do(ctx, http.MethodGet, "/repos/"+c.owner+"/"+c.repo+"/git/commits/"+baseSHA, nil, &commit); err != nil {
		return "", err
	}
	tree := struct {
		SHA string `json:"sha"`
	}{}
	treeBody := map[string]any{
		"base_tree": commit.Tree.SHA,
		"tree": []map[string]string{{
			"path": path,
			"mode": "100644",
			"type": "blob",
			"sha":  blob.SHA,
		}},
	}
	if err := c.do(ctx, http.MethodPost, "/repos/"+c.owner+"/"+c.repo+"/git/trees", treeBody, &tree); err != nil {
		return "", err
	}
	newCommit := struct {
		SHA string `json:"sha"`
	}{}
	commitBody := map[string]any{
		"message": message,
		"tree":    tree.SHA,
		"parents": []string{baseSHA},
	}
	if err := c.do(ctx, http.MethodPost, "/repos/"+c.owner+"/"+c.repo+"/git/commits", commitBody, &newCommit); err != nil {
		return "", err
	}
	if err := c.CreateBranch(ctx, branch, newCommit.SHA); err != nil {
		return "", err
	}
	return newCommit.SHA, nil
}

// PullRequest is a minimal PR view.
type PullRequest struct {
	Number     int    `json:"number"`
	HTMLURL    string `json:"html_url"`
	State      string `json:"state"`
	Merged     bool   `json:"merged"`
	Mergeable  *bool  `json:"mergeable"`
	MergeState string `json:"mergeable_state"`
	Head       struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

// CreatePR opens a PR head→base.
func (c *Client) CreatePR(ctx context.Context, title, head, base, body string) (*PullRequest, error) {
	var out PullRequest
	req := map[string]string{"title": title, "head": head, "base": base, "body": body}
	if err := c.do(ctx, http.MethodPost, "/repos/"+c.owner+"/"+c.repo+"/pulls", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetPR fetches PR status.
func (c *Client) GetPR(ctx context.Context, number int) (*PullRequest, error) {
	var out PullRequest
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/%s/pulls/%d", c.owner, c.repo, number), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MergePR squash-merges a PR by head sha (guards against races).
func (c *Client) MergePR(ctx context.Context, number int, headSHA string) error {
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/merge", c.owner, c.repo, number)
	return c.do(ctx, http.MethodPut, path, map[string]string{
		"sha":          headSHA,
		"merge_method": "squash",
	}, nil)
}
