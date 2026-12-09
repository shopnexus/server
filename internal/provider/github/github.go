// Package github reads public GitHub repos at a commit: the commit of the
// default branch, one file, and the repo's files as a gzipped tarball.
package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

var (
	// ErrNotFound is a repo, commit or file GitHub does not have, or
	// does not show without a sign-in.
	ErrNotFound = errors.New("github: not found")
	// ErrUnavailable is GitHub not answering, or answering with an error.
	ErrUnavailable = errors.New("github: did not answer")
	// ErrTooLarge is a file over the size it was read with.
	ErrTooLarge = errors.New("github: too large")
)

// The hosts the reads go to.
const (
	apiURL      = "https://api.github.com"
	rawURL      = "https://raw.githubusercontent.com"
	codeloadURL = "https://codeload.github.com"
)

// userAgent is what GitHub's API is told the client is, which it requires.
const userAgent = "console-agent-plugins"

// Client reads repos with HTTP, a client that reaches only public
// addresses; the caller's ctx bounds each read.
type Client struct {
	HTTP *http.Client
}

// Head is the commit of repo's default branch, repo being owner/name.
func (c Client) Head(ctx context.Context, repo string) (string, error) {
	res, err := c.get(ctx, apiURL+"/repos/"+repo+"/commits/HEAD", "application/vnd.github.sha")
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(res.Body, 128))
	if err != nil {
		return "", fmt.Errorf("%w: read the commit: %w", ErrUnavailable, err)
	}
	return strings.TrimSpace(string(b)), nil
}

// File reads the file at path in repo at the commit sha, at most limit
// bytes.
func (c Client) File(ctx context.Context, repo, sha, path string, limit int64) ([]byte, error) {
	res, err := c.get(ctx, rawURL+"/"+repo+"/"+sha+"/"+escapePath(path), "")
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	switch {
	case err != nil:
		return nil, fmt.Errorf("%w: read %s: %w", ErrUnavailable, path, err)
	case int64(len(b)) > limit:
		return nil, fmt.Errorf("%w: %s is over %d bytes", ErrTooLarge, path, limit)
	}
	return b, nil
}

// Tarball opens repo's files at the commit sha as a gzipped tar, whose
// entries are under one top folder; the caller closes it.
func (c Client) Tarball(ctx context.Context, repo, sha string) (io.ReadCloser, error) {
	res, err := c.get(ctx, codeloadURL+"/"+repo+"/tar.gz/"+sha, "")
	if err != nil {
		return nil, err
	}
	return res.Body, nil
}

func (c Client) get(ctx context.Context, u, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("github: build the request: %w", err)
	}
	req.Header.Set("User-Agent", userAgent)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	switch res.StatusCode {
	case http.StatusOK:
		return res, nil
	case http.StatusNotFound, http.StatusUnprocessableEntity:
		_ = res.Body.Close()
		return nil, fmt.Errorf("%w: %s", ErrNotFound, req.URL.Path)
	default:
		_ = res.Body.Close()
		return nil, fmt.Errorf("%w: %s: status %d", ErrUnavailable, req.URL.Path, res.StatusCode)
	}
}

// escapePath escapes each part of a path in a repo.
func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}
