// Package docsite reads the docs site's plain copy: its index, /llms.txt,
// and each page as Markdown at its path with .md.
package docsite

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
)

// ErrUnavailable is a site that did not answer, or answered with an error.
var ErrUnavailable = errors.New("docsite: did not answer")

const (
	// maxIndexBytes and maxPageBytes cap what one answer may hold.
	maxIndexBytes = 1 << 20
	maxPageBytes  = 2 << 20
)

// Index is /llms.txt: the site's title and summary, and its pages in
// sections, in the site's order.
type Index struct {
	Title    string
	Summary  string
	Sections []Section
}

// Section is a heading of the index and the pages under it.
type Section struct {
	Name  string
	Pages []Page
}

// Page is one page: its title, its path on the site, with the trailing
// slash, and its description.
type Page struct {
	Title       string
	Path        string
	Description string
}

// Client reads the site at URL, its root on the internal network, with
// HTTP, whose timeout bounds each read.
type Client struct {
	URL  string
	HTTP *http.Client
}

// Index reads and parses /llms.txt.
func (c Client) Index(ctx context.Context) (Index, error) {
	body, err := c.get(ctx, "/llms.txt", maxIndexBytes)
	if err != nil {
		return Index{}, err
	}
	return ParseIndex(body), nil
}

// Page reads a page's Markdown, given its path.
func (c Client) Page(ctx context.Context, path string) ([]byte, error) {
	return c.get(ctx, strings.TrimSuffix(path, "/")+".md", maxPageBytes)
}

func (c Client) get(ctx context.Context, path string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(c.URL, "/")+path, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("docsite: build the request: %w", err)
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrUnavailable, path, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: %s: status %d", ErrUnavailable, path, res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrUnavailable, path, err)
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("docsite: %s is over %d bytes", path, limit)
	}
	return body, nil
}

// entry is an index line: - [title](path), with an optional ": description".
var entry = regexp.MustCompile(`^- \[([^\]]*)\]\(([^)\s]+)\)(?::\s*(.*))?$`)

// ParseIndex reads an llms.txt. Lines it does not know are skipped.
func ParseIndex(body []byte) Index {
	var x Index
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 0, 64<<10), maxIndexBytes)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "## "):
			x.Sections = append(x.Sections, Section{Name: strings.TrimSpace(line[3:])})
		case strings.HasPrefix(line, "# ") && x.Title == "":
			x.Title = strings.TrimSpace(line[2:])
		case strings.HasPrefix(line, "> ") && x.Summary == "" && len(x.Sections) == 0:
			x.Summary = strings.TrimSpace(line[2:])
		default:
			if m := entry.FindStringSubmatch(line); m != nil && len(x.Sections) > 0 {
				s := &x.Sections[len(x.Sections)-1]
				s.Pages = append(s.Pages, Page{Title: m[1], Path: m[2], Description: strings.TrimSpace(m[3])})
			}
		}
	}
	return x
}
