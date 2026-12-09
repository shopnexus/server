// Package searxng searches the web through a SearXNG instance on the
// internal network, by its JSON API (GET /search?format=json).
package searxng

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// ErrUnavailable is an instance that did not answer, or answered with an
// error: try again later.
var ErrUnavailable = errors.New("searxng: did not answer")

// maxAnswerBytes caps an answer; a page of results is tens of kilobytes.
const maxAnswerBytes = 4 << 20

// Result is one result, in the order SearXNG ranked it.
type Result struct {
	Title   string
	URL     string
	Content string
}

// Client searches at URL, the instance's root, with HTTP, whose timeout
// bounds a search.
type Client struct {
	URL  string
	HTTP *http.Client
}

// Search returns the results for query, best first; none is an empty
// list. A failed or slow search is ErrUnavailable.
func (c Client) Search(ctx context.Context, query string) ([]Result, error) {
	q := url.Values{"q": {query}, "format": {"json"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(c.URL, "/")+"/search?"+q.Encode(), http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("searxng: build the request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	res, err := c.HTTP.Do(req)
	if err != nil {
		// The URL holds the query, which stays out of the error and the logs.
		if ue := (*url.Error)(nil); errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: status %d", ErrUnavailable, res.StatusCode)
	}
	var body struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err = json.NewDecoder(io.LimitReader(res.Body, maxAnswerBytes)).Decode(&body); err != nil {
		return nil, fmt.Errorf("%w: read the answer: %w", ErrUnavailable, err)
	}
	out := make([]Result, 0, len(body.Results))
	for _, r := range body.Results {
		out = append(out, Result{Title: r.Title, URL: r.URL, Content: r.Content})
	}
	return out, nil
}
