package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/den-agent/den/client"

	"github.com/shopnexus/server/internal/agent/domain"
)

const (
	// maxWebTitle and maxWebSnippet cap a result's text, in characters.
	maxWebTitle   = 200
	maxWebSnippet = 400
)

// webSearchInput is web search's input.
type webSearchInput struct {
	Query string `json:"query" jsonschema:"what to search for, in the words a page would use, such as lịch nghỉ Tết GHTK 2027"`
}

// webResult is one result the model reads.
type webResult struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
}

// webResults is web search's answer, best first.
type webResults struct {
	Results []webResult `json:"results"`
}

// webSource is the web command, whose search runs a call of web search.
// With mask, a personal value in the results reaches the model as a mark
// of its kind alone: public text takes no secret and no name to reveal.
func webSource(search func(ctx context.Context, in webSearchInput) (webResults, error), mask bool) *client.Source {
	t := client.NewTool("search", "Search the web: the top results, each with its title, URL and a snippet.", search,
		client.Description(fmt.Sprintf("At most %d results. Read a result's page with fetch <url>; the query must hold no personal data or secret.",
			domain.MaxWebResults)))
	t.Spec.ReadOnly = true
	if mask {
		run := t.Run
		t.Run = func(ctx context.Context, input json.RawMessage) (client.Result, error) {
			res, err := run(ctx, input)
			if err == nil {
				res.JSON = maskPersonal(res.JSON)
			}
			return res, err
		}
	}
	return client.NewSource(domain.WebSource, t)
}

// searchWeb runs a call of web search for a run. Its errors are what the
// model reads; a search engine that does not answer is one, and the turn
// goes on. A query that holds a personal value or one of the turn's
// secrets never leaves the server. The results' hosts join found, unless
// a subagent searched.
func (s *Agent) searchWeb(ctx context.Context, found *webHosts, g *turnGuard, in webSearchInput) (webResults, error) {
	q := strings.TrimSpace(in.Query)
	switch {
	case q == "":
		return webResults{}, errors.New("the query is empty")
	case utf8.RuneCountInString(q) > domain.MaxWebQuery:
		return webResults{}, fmt.Errorf("the query is longer than %d characters", domain.MaxWebQuery)
	case g.holds(q):
		return webResults{}, errors.New("the query holds personal data or a secret, which must not reach a search engine; search without it")
	}
	got, err := s.d.Web.Search(ctx, q)
	if err != nil {
		s.d.Log.WarnContext(ctx, "agent: search the web", "err", err)
		return webResults{}, errors.New("the web search did not answer; try again later, or answer without it")
	}
	grants := client.CallOf(ctx).Agent == ""
	out := webResults{Results: []webResult{}}
	for _, r := range got {
		if len(out.Results) == domain.MaxWebResults {
			break
		}
		u, ok := webURL(r.URL)
		if !ok {
			continue
		}
		if grants {
			found.add(u)
		}
		out.Results = append(out.Results, webResult{Title: clip(r.Title, maxWebTitle), URL: r.URL, Snippet: clip(r.Content, maxWebSnippet)})
	}
	return out, nil
}

// clip is s cut to at most n characters, with an ellipsis when cut.
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:n-1])) + "…"
}

// webHosts are the hosts of a run's search results, which its commands
// reach without asking while the turn holds no secret. A run lives in one
// process, so they stay with it in memory.
type webHosts struct {
	mu    sync.Mutex
	hosts map[string]bool // host:port
}

func newWebHosts() *webHosts { return &webHosts{hosts: map[string]bool{}} }

// webURL is raw when it is an http or https URL with a host and no user.
func webURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
		return nil, false
	}
	return u, true
}

// add keeps u's host on 443 and 80, or on the one of them u names; a URL
// on another port adds nothing.
func (h *webHosts) add(u *url.URL) {
	ports := []string{"443", "80"}
	switch p := u.Port(); p {
	case "":
	case "443", "80":
		ports = []string{p}
	default:
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range ports {
		h.hosts[net.JoinHostPort(strings.ToLower(u.Hostname()), p)] = true
	}
}

// has says whether a result named host on port; a run without web search
// has none.
func (h *webHosts) has(host string, port int) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hosts[net.JoinHostPort(strings.ToLower(host), strconv.Itoa(port))]
}
