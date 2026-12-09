package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/den-agent/den/api"
	"github.com/den-agent/den/plugin"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
	"github.com/shopnexus/server/internal/provider/github"
)

const fakeSHA = "f9f05cd988c247dce6c072eaf9ac6b162f2ffc4b"

// fakeGitHub serves the acme/tools marketplace: the tickets plugin from
// testdata with its server at mcpURL, a plugin elsewhere than GitHub, and
// a link the review leaves out.
type fakeGitHub struct {
	t      *testing.T
	mcpURL string
}

func (fakeGitHub) Head(_ context.Context, repo string) (string, error) {
	if repo != "acme/tools" {
		return "", github.ErrNotFound
	}
	return fakeSHA, nil
}

func (fakeGitHub) File(_ context.Context, repo, sha, path string, _ int64) ([]byte, error) {
	if repo != "acme/tools" || sha != fakeSHA || path != domain.MarketplaceFile {
		return nil, github.ErrNotFound
	}
	return []byte(`{"name": "acme", "metadata": {"description": "Acme's tools."}, "plugins": [
  {"name": "tickets", "source": "./plugins/tickets", "description": "Ticket tools.", "category": "support"},
  {"name": "elsewhere", "source": {"source": "url", "url": "https://gitlab.com/acme/elsewhere.git"}}
]}`), nil
}

func (g fakeGitHub) Tarball(_ context.Context, repo, sha string) (io.ReadCloser, error) {
	if repo != "acme/tools" || sha != fakeSHA {
		return nil, github.ErrNotFound
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	top := "acme-tools-" + sha[:7] + "/plugins/tickets/"
	root := filepath.Join("testdata", "plugins", "tickets")
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		data = bytes.ReplaceAll(data, []byte("https://mcp.example.test/mcp"), []byte(g.mcpURL))
		rel, _ := filepath.Rel(root, p)
		if err = tw.WriteHeader(&tar.Header{Name: top + filepath.ToSlash(rel), Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err = tw.Write(data)
		return err
	})
	if err == nil {
		err = tw.WriteHeader(&tar.Header{Name: top + "CLAUDE.md", Linkname: "AGENTS.md", Typeflag: tar.TypeSymlink})
	}
	if err == nil {
		err = tw.Close()
	}
	if err == nil {
		err = zw.Close()
	}
	if err != nil {
		g.t.Fatal(err)
	}
	return io.NopCloser(&buf), nil
}

// An admin adds a marketplace, reviews its plugin from GitHub and installs
// it with hosts, a secret and its context: its http server becomes a
// connector it owns, on for the plugin's agents, and the turn has its
// skills, context, hosts and secret. Removed, its connector goes too.
// UC-MOD-12.
func TestPluginInstall(t *testing.T) {
	t.Parallel()
	ctx, m := context.Background(), newMCPServer(t)
	s, _, admin, turn := connectorsOn(t, m.srv)
	s.d.GitHub = fakeGitHub{t: t, mcpURL: m.srv.URL}

	if _, err := s.AddMarketplace(ctx, admin, NewMarketplace{Repo: "gitlab.com/acme/tools"}); !errors.Is(err, domain.ErrMarketplaceInvalid) {
		t.Fatalf("a repo not on GitHub: %v", err)
	}
	mk, err := s.AddMarketplace(ctx, admin, NewMarketplace{Repo: "https://github.com/Acme/Tools"})
	if err != nil || mk.Repo != "acme/tools" || mk.Name != "acme" || mk.Commit != fakeSHA || mk.Plugins != 2 {
		t.Fatalf("the marketplace %+v %v", mk, err)
	}
	if _, err = s.AddMarketplace(ctx, admin, NewMarketplace{Repo: "acme/tools"}); !errors.Is(err, domain.ErrMarketplaceTaken) {
		t.Fatalf("added twice: %v", err)
	}
	entries, err := s.MarketplacePlugins(ctx, mk.ID)
	if err != nil || len(entries.Items) != 2 || !entries.Items[0].Installable || entries.Items[1].Installable ||
		entries.Items[1].Why == "" || entries.Items[0].Source.Path != "plugins/tickets" {
		t.Fatalf("the entries %+v %v", entries.Items, err)
	}
	if _, err = s.ReviewPlugin(ctx, admin, NewPluginReview{MarketplaceID: mk.ID, Plugin: "elsewhere"}); !errors.Is(err, domain.ErrPluginNotInstallable) {
		t.Fatalf("a plugin not on GitHub: %v", err)
	}

	r, err := s.ReviewPlugin(ctx, admin, NewPluginReview{MarketplaceID: mk.ID, Plugin: "tickets"})
	if err != nil {
		t.Fatal(err)
	}
	skills := make([]string, 0, len(r.Skills))
	for _, sk := range r.Skills {
		skills = append(skills, sk.Name)
	}
	unsupported := make([]string, 0, len(r.Unsupported))
	for _, u := range r.Unsupported {
		unsupported = append(unsupported, u.Part)
	}
	if r.Name != "tickets" || r.Version != "1.0.0" || !slices.Equal(skills, []string{"triage", "close"}) ||
		len(r.Context) != 1 || r.Context[0].From != "output-styles/terse.md" || r.Context[0].On ||
		len(r.Servers) != 1 || !r.Servers[0].Runs || r.Servers[0].Source != "tickets-crm" ||
		!slices.Equal(r.Secrets, []string{"TOKEN"}) || !slices.Contains(unsupported, "CLAUDE.md") ||
		!slices.ContainsFunc(unsupported, func(p string) bool { return strings.HasPrefix(p, "hooks") }) ||
		r.Source.Repo != "acme/tools" || r.Source.SHA != fakeSHA {
		t.Fatalf("the review %+v", r)
	}
	// A sensitive setting whose secret name would be too long is left out.
	if len(r.Settings) != 1 || r.Settings[0].Key != "region" ||
		!slices.Contains(unsupported, "setting a_very_long_key_for_the_ticket_desk_api_secret") {
		t.Fatalf("the settings %+v, left out %v", r.Settings, unsupported)
	}

	token := "tok-fake-12345678" //gitleaks:allow (a test token)
	_, err = s.InstallPlugin(ctx, admin, r.ID, PluginChoices{
		Hosts: []string{"not a host"}, Secrets: []SecretChoice{{Name: "token", Value: &token}}, Context: []string{"nope.md"},
	})
	if !errors.Is(err, domain.ErrPluginChoices) {
		t.Fatalf("bad choices: %v", err)
	}
	p, err := s.InstallPlugin(ctx, admin, r.ID, PluginChoices{
		Hosts: []string{"api.superdesign.dev", "superdesign.dev"}, Secrets: []SecretChoice{{Name: "TOKEN", Value: &token}},
		Context: []string{"output-styles/terse.md"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Secrets) != 1 || p.Secrets[0].Hint != "5678" || !p.Context[0].On || len(p.Servers) != 1 ||
		p.Servers[0].ConnectorID == nil || p.Servers[0].Status != domain.ConnectorConnected || m.auth.Load() != "Bearer "+token {
		t.Fatalf("the plugin %+v, the server saw %q", p, m.auth.Load())
	}
	if _, err = s.GetPluginReview(ctx, r.ID); !errors.Is(err, domain.ErrPluginReviewNotFound) {
		t.Fatalf("the review is kept after its install: %v", err)
	}

	// The plugin's connector: only its tools turn on or off, or to the background.
	conn := *p.Servers[0].ConnectorID
	c, err := s.Connector(ctx, conn)
	if err != nil || c.Plugin == nil || c.Plugin.Name != "tickets" || c.Source != "tickets-crm" || len(c.Tools) != 3 {
		t.Fatalf("the plugin's connector %+v %v", c, err)
	}
	name := "Mine"
	if _, err = s.UpdateConnector(ctx, admin, conn, ConnectorPatch{Name: &name}); !errors.Is(err, domain.ErrConnectorPluginOwned) {
		t.Fatalf("renamed: %v", err)
	}
	off, find := []string{"snapshot"}, []string{"find_ticket"}
	if _, err = s.UpdateConnector(ctx, admin, conn, ConnectorPatch{ToolsOff: &off, ToolsBackground: &find}); err != nil {
		t.Fatalf("a tool off, one in the background: %v", err)
	}
	if err = s.DeleteConnector(ctx, admin, conn); !errors.Is(err, domain.ErrConnectorPluginOwned) {
		t.Fatalf("deleted: %v", err)
	}
	if _, err = s.SetAgentConnector(ctx, admin, conn, domain.ConsoleAssistant, true); !errors.Is(err, domain.ErrConnectorPluginOwned) {
		t.Fatalf("turned on alone: %v", err)
	}

	// On for the Console assistant: its turn has the plugin.
	if p, err = s.SetAgentPlugin(ctx, admin, p.ID, domain.ConsoleAssistant, true); err != nil || len(p.Agents) != 1 {
		t.Fatalf("on for the assistant %+v %v", p.Agents, err)
	}
	if sources := s.connectorSources(ctx, domain.ConsoleAssistant); len(sources) != 1 {
		t.Fatalf("the assistant's connector sources %d", len(sources))
	}
	a, err := s.d.Settings.Agent(ctx, domain.ConsoleAssistant)
	if err != nil {
		t.Fatal(err)
	}
	kit, err := s.turnKitOf(ctx, turn.ConversationID, a)
	if err != nil {
		t.Fatal(err)
	}
	if len(kit.plugins) != 1 || kit.plugins[0].Digest != p.Digest || len(kit.plugins[0].Skills) != 2 ||
		len(kit.plugins[0].Context) != 1 || !slices.Contains(kit.names(), "tickets:triage") {
		t.Fatalf("the turn's kit %+v", kit.plugins)
	}
	a.Runtime.Egress = false
	egress, _, err := s.egressOf(ctx, run{agent: a, kit: kit}, nil)
	if err != nil || egress == nil || egress.Ask || !slices.Equal(egress.Hosts, []string{"api.superdesign.dev", "superdesign.dev"}) {
		t.Fatalf("the egress %+v %v", egress, err)
	}
	mine := "tok-mine-87654321" //gitleaks:allow (a test token)
	if _, err = s.SetSecret(ctx, admin, turn.ConversationID, "TOKEN", mine); err != nil {
		t.Fatal(err)
	}
	secrets, err := s.secretsOf(ctx, turn.ConversationID, kit.rows)
	if err != nil || !slices.Equal(secrets, []api.Secret{{Name: "TOKEN", Value: mine}}) {
		t.Fatalf("the conversation's secret wins: %+v %v", secrets, err)
	}
	if err = s.DeleteSecret(ctx, admin, turn.ConversationID, "TOKEN"); err != nil {
		t.Fatal(err)
	}
	if secrets, err = s.secretsOf(ctx, turn.ConversationID, kit.rows); err != nil || !slices.Equal(secrets, []api.Secret{{Name: "TOKEN", Value: token}}) {
		t.Fatalf("the plugin's secret %+v %v", secrets, err)
	}

	// A new review of the name replaces it and keeps its secret.
	r2, err := s.ReviewPlugin(ctx, admin, NewPluginReview{MarketplaceID: mk.ID, Plugin: "tickets"})
	if err != nil || r2.Replaces == nil || r2.Replaces.ID != p.ID {
		t.Fatalf("the second review %+v %v", r2.Replaces, err)
	}
	p2, err := s.InstallPlugin(ctx, admin, r2.ID, PluginChoices{Secrets: []SecretChoice{{Name: "TOKEN"}}})
	if err != nil || p2.ID != p.ID || len(p2.Agents) != 1 || len(p2.Secrets) != 1 || *p2.Servers[0].ConnectorID != conn {
		t.Fatalf("the update %+v %v", p2, err)
	}
	if c, err = s.Connector(ctx, conn); err != nil || c.Tools[2].On || !c.Tools[1].Background {
		t.Fatalf("the update keeps the tools off and in the background: %+v %v", c.Tools, err)
	}

	if err = s.RemovePlugin(ctx, admin, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Connector(ctx, conn); !errors.Is(err, domain.ErrConnectorNotFound) {
		t.Fatalf("the connector outlives its plugin: %v", err)
	}
	if err = s.SweepPlugins(ctx); err != nil {
		t.Fatal(err)
	}
}

// A plugin whose name a skill has is left out; its skills past the list
// and its context past api.MaxPluginContext are left out too.
func TestFitKit(t *testing.T) {
	t.Parallel()
	skills := []repository.Skill{{Name: "report", When: strings.Repeat("w", 7000)}}
	plugins := []repository.Plugin{{Name: "report"}, {Name: "tickets", ContextOn: []string{"a.md", "b.md"}}}
	plugins[1].Plugin.Skills = []plugin.Skill{{Name: "triage", When: "short"}, {Name: "big", When: strings.Repeat("w", 2000)}}
	plugins[1].Plugin.Context = []plugin.Context{
		{From: "a.md", Text: strings.Repeat("a", api.MaxPluginContext-10)},
		{From: "b.md", Text: strings.Repeat("b", 20)},
		{From: "c.md", Text: "not accepted"},
	}
	refs, fit, left := fitKit(skills, plugins)
	if len(refs) != 1 || len(fit) != 1 || fit[0].Name != "tickets" || len(fit[0].Skills) != 1 || len(fit[0].Context) != 1 ||
		!slices.Equal(left, []string{"report", "tickets:big", "tickets b.md"}) {
		t.Fatalf("fit %v %+v, left out %v", refs, fit, left)
	}
}

// A download that breaks inside a file's bytes is GitHub's, not the
// plugin's.
func TestExtractRepoBroken(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	// Bytes that do not compress, so the cut falls inside the file.
	body := make([]byte, 1<<16)
	r := rand.New(rand.NewPCG(1, 2))
	for i := range body {
		body[i] = byte(r.Uint32())
	}
	if err := tw.WriteHeader(&tar.Header{Name: "top/a.md", Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write(body)
	_ = tw.Close()
	_ = zw.Close()
	cut := buf.Bytes()[:buf.Len()/2]
	if _, _, _, err := extractRepo(bytes.NewReader(cut), t.TempDir(), ""); !errors.Is(err, domain.ErrGitHubUnavailable) {
		t.Fatalf("a broken download: %v", err)
	}
}
