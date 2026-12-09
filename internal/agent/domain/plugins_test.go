package domain_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shopnexus/server/internal/agent/domain"
)

const sha = "f9f05cd988c247dce6c072eaf9ac6b162f2ffc4b"

// Each of the four source kinds becomes a directory of a GitHub repo at a
// commit; one elsewhere, unpinned or leaving the repo says why it is none.
func TestNormalizeSource(t *testing.T) {
	t.Parallel()
	other := strings.Repeat("a", 40)
	for _, c := range []struct {
		raw, root string
		want      domain.PluginSource
		why       string
	}{
		{raw: `"./plugins/tickets"`, want: domain.PluginSource{Repo: "acme/tools", Path: "plugins/tickets", SHA: sha}},
		{raw: `"tickets"`, root: "./plugins", want: domain.PluginSource{Repo: "acme/tools", Path: "plugins/tickets", SHA: sha}},
		{raw: `"./"`, want: domain.PluginSource{Repo: "acme/tools", SHA: sha}},
		{
			raw:  `{"source": "url", "url": "https://github.com/superdesigndev/superdesign-skill.git", "sha": "` + sha + `"}`,
			want: domain.PluginSource{Repo: "superdesigndev/superdesign-skill", SHA: sha},
		},
		{
			raw:  `{"source": "git-subdir", "url": "https://github.com/Acme/Mono", "path": "./tools/x", "sha": "` + other + `"}`,
			want: domain.PluginSource{Repo: "acme/mono", Path: "tools/x", SHA: other},
		},
		{raw: `{"source": "github", "repo": "acme/one", "sha": "` + other + `"}`, want: domain.PluginSource{Repo: "acme/one", SHA: other}},
		{raw: `{"source": "url", "url": "https://gitlab.com/acme/x.git", "sha": "` + sha + `"}`, why: "not a repo on github.com"},
		{raw: `{"source": "npm", "package": "@acme/x"}`, why: "not a GitHub repo"},
		{raw: `{"source": "github", "repo": "acme/one"}`, why: "pins no commit"},
		{raw: `{"source": "github", "repo": "acme/one", "sha": "main"}`, why: "not a full commit"},
		{raw: `"../outside"`, why: "leaves the marketplace's repo"},
	} {
		got, why := domain.NormalizeSource(json.RawMessage(c.raw), "acme/tools", sha, c.root)
		if got != c.want || (c.why == "") != (why == "") || !strings.Contains(why, c.why) {
			t.Errorf("NormalizeSource(%s) = %+v %q, want %+v %q", c.raw, got, why, c.want, c.why)
		}
	}
}

// An entry that is the whole manifest (strict false) keeps its manifest's
// fields; a bad name has no source.
func TestParseMarketplace(t *testing.T) {
	t.Parallel()
	m, err := domain.ParseMarketplace([]byte(`{"name": "acme", "metadata": {"description": "Tools."}, "plugins": [
  {"name": "inline", "source": "./", "strict": false, "skills": ["./skills/a"], "category": "x", "author": {"name": "Lan"}},
  {"name": "Bad_Name", "source": "./bad"}
]}`), "acme/tools", sha)
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "acme" || m.Description != "Tools." || len(m.Entries) != 2 || m.Entries[0].Author != "Lan" ||
		m.Entries[0].Source == nil || !strings.Contains(string(m.Entries[0].Manifest), `"skills"`) ||
		strings.Contains(string(m.Entries[0].Manifest), "category") || m.Entries[1].Source != nil || m.Entries[1].Why == "" {
		t.Fatalf("the marketplace %+v", m)
	}
	for in, want := range map[string]string{
		"Acme/Tools": "acme/tools", "https://github.com/acme/tools.git": "acme/tools", "github.com/acme/tools": "acme/tools",
		"gitlab.com/acme/tools": "", "acme": "", "acme/tools/x": "",
	} {
		if got := domain.RepoName(in); got != want {
			t.Errorf("RepoName(%q) = %q, want %q", in, got, want)
		}
	}
}
