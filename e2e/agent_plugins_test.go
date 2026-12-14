package e2e

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/den-agent/den/api"
	"github.com/jackc/pgx/v5"

	"github.com/shopnexus/server/internal/agent/worker"
	consoledomain "github.com/shopnexus/server/internal/console/domain"
	"github.com/shopnexus/server/internal/provider/github"
)

// stubRepo is a GitHub repo at one commit: its files, and its links.
type stubRepo struct {
	sha   string
	files map[string]string
	links map[string]string
}

// stubGitHub serves repos. down fails every call; hold makes the next
// Head wait until it is released.
type stubGitHub struct {
	mu      sync.Mutex
	repos   map[string]stubRepo
	down    bool
	gate    chan struct{}
	waiting chan struct{}
}

func newGitHub() *stubGitHub { return &stubGitHub{repos: map[string]stubRepo{}} }

func (g *stubGitHub) set(repo string, r stubRepo) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.repos[repo] = r
}

func (g *stubGitHub) setDown(down bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.down = down
}

func (g *stubGitHub) hold() (reached <-chan struct{}, release func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	gate, waiting := make(chan struct{}), make(chan struct{}, 1)
	g.gate, g.waiting = gate, waiting
	return waiting, func() { close(gate) }
}

func (g *stubGitHub) repo(name string) (stubRepo, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.down {
		return stubRepo{}, errors.New("github: down")
	}
	r, ok := g.repos[name]
	if !ok {
		return stubRepo{}, github.ErrNotFound
	}
	return r, nil
}

func (g *stubGitHub) Head(_ context.Context, repo string) (string, error) {
	g.mu.Lock()
	gate, waiting := g.gate, g.waiting
	g.gate = nil
	g.mu.Unlock()
	if gate != nil {
		waiting <- struct{}{}
		<-gate
	}
	r, err := g.repo(repo)
	return r.sha, err
}

func (g *stubGitHub) File(_ context.Context, repo, sha, path string, _ int64) ([]byte, error) {
	r, err := g.repo(repo)
	if err != nil {
		return nil, err
	}
	body, ok := r.files[path]
	if !ok || sha != r.sha {
		return nil, github.ErrNotFound
	}
	return []byte(body), nil
}

func (g *stubGitHub) Tarball(_ context.Context, repo, sha string) (io.ReadCloser, error) {
	r, err := g.repo(repo)
	if err != nil {
		return nil, err
	}
	if sha != r.sha {
		return nil, github.ErrNotFound
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	top := strings.ReplaceAll(repo, "/", "-") + "-" + sha[:7] + "/"
	paths := make([]string, 0, len(r.files))
	for p := range r.files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		_ = tw.WriteHeader(&tar.Header{Name: top + p, Mode: 0o644, Size: int64(len(r.files[p])), Typeflag: tar.TypeReg})
		_, _ = io.WriteString(tw, r.files[p])
	}
	for p, to := range r.links {
		_ = tw.WriteHeader(&tar.Header{Name: top + p, Linkname: to, Typeflag: tar.TypeSymlink})
	}
	_ = tw.Close()
	_ = zw.Close()
	return io.NopCloser(&buf), nil
}

type aiPlugin struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Digest  string `json:"digest"`
	Skills  []struct {
		Name string `json:"name"`
	} `json:"skills"`
	Context []struct {
		From string `json:"from"`
		On   bool   `json:"on"`
	} `json:"context"`
	Servers []struct {
		Name        string `json:"name"`
		Source      string `json:"source"`
		Runs        bool   `json:"runs"`
		Why         string `json:"why"`
		ConnectorID string `json:"connector_id"`
		Status      string `json:"status"`
	} `json:"servers"`
	Unsupported []struct {
		Part string `json:"part"`
	} `json:"unsupported"`
	Hosts   []string `json:"hosts"`
	Secrets []struct {
		Name string `json:"name"`
		Hint string `json:"hint"`
	} `json:"secrets"`
	Agents []struct {
		ID string `json:"id"`
	} `json:"agents"`
}

type aiPluginReview struct {
	aiPlugin

	Secrets  []string `json:"secrets"`
	Replaces *struct {
		ID string `json:"id"`
	} `json:"replaces"`
}

type aiMarketplace struct {
	ID      string `json:"id"`
	Repo    string `json:"repo"`
	Name    string `json:"name"`
	Commit  string `json:"commit"`
	Plugins int    `json:"plugins"`
}

// pluginRepo is a repo whose marketplace lists name, a plugin with a
// skill, a command, an http server at mcp with a ${TOKEN} header, an
// output style, a hook and a link; elsewhere, on GitLab; and big, past
// the plugin's files.
func pluginRepo(name, mcp, sha string) stubRepo {
	r := stubRepo{sha: sha, links: map[string]string{"plugins/tickets/CLAUDE.md": "AGENTS.md"}, files: map[string]string{
		".claude-plugin/marketplace.json": `{"name": "acme", "plugins": [
  {"name": "` + name + `", "source": "./plugins/tickets", "description": "Ticket tools."},
  {"name": "elsewhere", "source": {"source": "url", "url": "https://gitlab.com/acme/x.git", "sha": "` + sha + `"}},
  {"name": "big", "source": "./plugins/big"},
  {"name": "styles-` + strings.TrimPrefix(name, "tickets-") + `", "source": "./plugins/styles"}
]}`,
		"plugins/styles/.claude-plugin/plugin.json":  `{"name": "styles-` + strings.TrimPrefix(name, "tickets-") + `", "version": "1"}`,
		"plugins/styles/output-styles/long.md":       "---\nname: Long\ndescription: Long answers.\n---\n" + strings.Repeat("a", 8180) + "\n",
		"plugins/tickets/.claude-plugin/plugin.json": `{"name": "` + name + `", "version": "1.0.0", "description": "Ticket tools."}`,
		"plugins/tickets/skills/triage/SKILL.md":     "---\nname: triage\ndescription: Sorts new tickets by urgency.\n---\nSort the open tickets.\n",
		"plugins/tickets/commands/close.md":          "---\ndescription: Close a ticket\n---\nClose the ticket the member names.\n",
		"plugins/tickets/.mcp.json":                  `{"crm": {"type": "http", "url": "` + mcp + `", "headers": {"Authorization": "Bearer ${TOKEN}"}}}`,
		"plugins/tickets/output-styles/terse.md":     "---\nname: Terse\ndescription: Short answers.\n---\nAnswer in one sentence.\n",
		"plugins/tickets/hooks/hooks.json":           `{"hooks": {"PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "./check.sh"}]}]}}`,
	}}
	for i := range 5001 {
		r.files[fmt.Sprintf("plugins/big/f%d.md", i)] = "x"
	}
	return r
}

// An admin adds a GitHub marketplace, reviews a plugin from it and
// installs it with hosts, a secret and its context; its server becomes a
// connector it owns, and an agent's turn has its skills, context, hosts,
// secret and bundle. A new version keeps the secret; removed, the plugin
// takes its connector along. UC-MOD-12.
func TestConsoleAgentPlugins(t *testing.T) {
	t.Parallel()
	lan := signInMember(t, consoledomain.RoleModerator)
	minh := signInMember(t, consoledomain.RoleAdmin)
	suffix := strings.ToLower(newID()[:8])
	plugins, marketplaces, reviews := settings+"/plugins", settings+"/plugins/marketplaces", settings+"/plugins/reviews"
	mcp := newMCP()
	t.Cleanup(mcp.srv.Close)
	repo, name := "acme/tools-"+suffix, "tickets-"+suffix
	sha := strings.Repeat(suffix, 5)
	githubStub.set(repo, pluginRepo(name, mcp.url(), sha))

	some := newID()
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"GET", plugins, nil},
		{"GET", marketplaces, nil},
		{"POST", marketplaces, map[string]any{"repo": "acme/tools"}},
		{"DELETE", marketplaces + "/" + some, nil},
		{"POST", marketplaces + "/" + some + "/refresh", nil},
		{"GET", marketplaces + "/" + some + "/plugins", nil},
		{"POST", reviews, map[string]any{"marketplace_id": some, "plugin": "x"}},
		{"POST", plugins + "/uploads?name=x.zip", raw{"application/octet-stream", "PK"}},
		{"GET", reviews + "/" + some, nil},
		{"DELETE", reviews + "/" + some, nil},
		{"POST", reviews + "/" + some + "/install", map[string]any{}},
		{"GET", plugins + "/" + some, nil},
		{"PATCH", plugins + "/" + some, map[string]any{"hosts": []string{}}},
		{"DELETE", plugins + "/" + some, nil},
		{"PUT", plugins + "/" + some + "/agents/" + some, nil},
		{"DELETE", plugins + "/" + some + "/agents/" + some, nil},
	} {
		check(t, c.method+" "+c.path+" signed out", consoleCall(t, consoleSession{}, c.method, c.path, c.body), 401, "")
		check(t, c.method+" "+c.path+" as a moderator", consoleCall(t, lan, c.method, c.path, c.body), 403, "console_forbidden")
	}
	agent := expect[aiAgent](t, consoleCall(t, minh, "POST", settings+"/agents", map[string]any{
		"name": "Plugins " + suffix, "slug": "plugins-" + suffix, "model": haiku, "instructions": "Triage tickets.",
		"capabilities": []string{"accounts.read"},
	}), 201)

	// The marketplace.
	check(t, "a marketplace without a repo", consoleCall(t, minh, "POST", marketplaces, map[string]any{}), 400, "")
	check(t, "a repo not on GitHub", consoleCall(t, minh, "POST", marketplaces, map[string]any{"repo": "gitlab.com/acme/x"}), 422, "ai_marketplace_invalid")
	check(t, "a repo GitHub lacks", consoleCall(t, minh, "POST", marketplaces, map[string]any{"repo": "acme/none-" + suffix}), 422, "ai_marketplace_invalid")
	githubStub.setDown(true)
	check(t, "GitHub down", consoleCall(t, minh, "POST", marketplaces, map[string]any{"repo": repo}), 503, "ai_github_unavailable")
	githubStub.setDown(false)
	mk := expect[aiMarketplace](t, consoleCall(t, minh, "POST", marketplaces, map[string]any{"repo": "https://github.com/" + strings.ToUpper(repo)}), 201)
	if mk.Repo != repo || mk.Name != "acme" || mk.Commit != sha || mk.Plugins != 4 {
		t.Fatalf("the marketplace %+v", mk)
	}
	check(t, "a marketplace twice", consoleCall(t, minh, "POST", marketplaces, map[string]any{"repo": repo}), 409, "ai_marketplace_taken")
	if list := expect[page[aiMarketplace]](t, consoleCall(t, minh, "GET", marketplaces, nil), 200); !slices.ContainsFunc(list.Items,
		func(m aiMarketplace) bool { return m.ID == mk.ID }) {
		t.Fatalf("the marketplaces %+v", list)
	}
	one := marketplaces + "/" + mk.ID
	entries := expect[page[struct {
		Name        string `json:"name"`
		Installable bool   `json:"installable"`
		Why         string `json:"why"`
	}]](t, consoleCall(t, minh, "GET", one+"/plugins", nil), 200)
	if len(entries.Items) != 4 || !entries.Items[0].Installable || entries.Items[1].Installable || entries.Items[1].Why == "" {
		t.Fatalf("the entries %+v", entries.Items)
	}
	check(t, "the plugins of no marketplace", consoleCall(t, minh, "GET", marketplaces+"/"+some+"/plugins", nil), 404, "ai_marketplace_not_found")
	expectStatus(t, consoleCall(t, minh, "POST", one+"/refresh", nil), 200)
	check(t, "a refresh of no marketplace", consoleCall(t, minh, "POST", marketplaces+"/"+some+"/refresh", nil), 404, "ai_marketplace_not_found")
	githubStub.setDown(true)
	check(t, "a refresh with GitHub down", consoleCall(t, minh, "POST", one+"/refresh", nil), 503, "ai_github_unavailable")
	githubStub.setDown(false)
	broken := pluginRepo(name, mcp.url(), sha)
	broken.files[".claude-plugin/marketplace.json"] = "{"
	githubStub.set(repo, broken)
	check(t, "a refresh of a broken marketplace", consoleCall(t, minh, "POST", one+"/refresh", nil), 422, "ai_marketplace_invalid")
	githubStub.set(repo, pluginRepo(name, mcp.url(), sha))
	// A refresh loses to one made while it waited for GitHub.
	reached, release := githubStub.hold()
	done := make(chan Response, 1)
	go func() { done <- consoleCall(t, minh, "POST", one+"/refresh", nil) }()
	select {
	case <-reached:
	case <-time.After(10 * time.Second):
		release()
		t.Fatal("GitHub was never reached")
	}
	expectStatus(t, consoleCall(t, minh, "POST", one+"/refresh", nil), 200)
	release()
	check(t, "a refresh that lost the race", <-done, 409, "try_again")

	// Reviews.
	check(t, "a review without a plugin", consoleCall(t, minh, "POST", reviews, map[string]any{"marketplace_id": mk.ID}), 400, "")
	check(t, "a review of no marketplace", consoleCall(t, minh, "POST", reviews, map[string]any{"marketplace_id": some, "plugin": name}), 404, "ai_marketplace_not_found")
	check(t, "a review of no entry", consoleCall(t, minh, "POST", reviews, map[string]any{"marketplace_id": mk.ID, "plugin": "nope"}), 404, "ai_plugin_entry_not_found")
	check(t, "a plugin on GitLab", consoleCall(t, minh, "POST", reviews, map[string]any{"marketplace_id": mk.ID, "plugin": "elsewhere"}), 422, "ai_plugin_not_installable")
	check(t, "a plugin of 5001 files", consoleCall(t, minh, "POST", reviews, map[string]any{"marketplace_id": mk.ID, "plugin": "big"}), 413, "ai_plugin_too_large")
	githubStub.setDown(true)
	check(t, "a review with GitHub down", consoleCall(t, minh, "POST", reviews, map[string]any{"marketplace_id": mk.ID, "plugin": name}), 503, "ai_github_unavailable")
	githubStub.setDown(false)
	r := expect[aiPluginReview](t, consoleCall(t, minh, "POST", reviews, map[string]any{"marketplace_id": mk.ID, "plugin": name}), 201)
	if r.Name != name || len(r.Skills) != 2 || len(r.Context) != 1 || r.Context[0].On || len(r.Servers) != 1 || !r.Servers[0].Runs ||
		!slices.Equal(r.Secrets, []string{"TOKEN"}) || !slices.ContainsFunc(r.Unsupported, func(p struct {
		Part string `json:"part"`
	},
	) bool {
		return p.Part == "CLAUDE.md"
	}) {
		t.Fatalf("the review %+v", r)
	}
	expectStatus(t, consoleCall(t, minh, "GET", reviews+"/"+r.ID, nil), 200)
	check(t, "no such review", consoleCall(t, minh, "GET", reviews+"/"+some, nil), 404, "ai_plugin_review_not_found")
	upload := func(file, body string) Response {
		return consoleCall(t, minh, "POST", plugins+"/uploads?name="+url.QueryEscape(file), raw{"application/octet-stream", body})
	}
	check(t, "an upload that is no zip", upload("tickets.txt", "x"), 422, "ai_plugin_invalid")
	check(t, "an upload over 20 MB", upload("big.zip", strings.Repeat("x", 20<<20+1)), 413, "ai_plugin_too_large")
	zipped := map[string]string{}
	for p, body := range pluginRepo(name, mcp.url(), sha).files {
		if rest, ok := strings.CutPrefix(p, "plugins/tickets/"); ok {
			zipped["tickets/"+rest] = body
		}
	}
	up := expect[aiPluginReview](t, upload("tickets.zip", zipOf(t, zipped)), 201)
	if up.Name != name || len(up.Skills) != 2 {
		t.Fatalf("the uploaded review %+v", up)
	}
	expectStatus(t, consoleCall(t, minh, "DELETE", reviews+"/"+up.ID, nil), 204)
	check(t, "a discarded review", consoleCall(t, minh, "DELETE", reviews+"/"+up.ID, nil), 404, "ai_plugin_review_not_found")

	// The install.
	token := "tok-fake-" + suffix //gitleaks:allow (a test token)
	install := reviews + "/" + r.ID + "/install"
	check(t, "a secret name in lowercase", consoleCall(t, minh, "POST", install, map[string]any{
		"secrets": []map[string]any{{"name": "token", "value": token}},
	}), 400, "")
	check(t, "refused choices", consoleCall(t, minh, "POST", install, map[string]any{
		"hosts": []string{"not a host"}, "context": []string{"nope.md"},
	}), 422, "ai_plugin_install_invalid")
	check(t, "the install of no review", consoleCall(t, minh, "POST", reviews+"/"+some+"/install", map[string]any{}), 404, "ai_plugin_review_not_found")
	src := name + "-crm"
	clash := expect[aiConnector](t, consoleCall(t, minh, "POST", settings+"/connectors", map[string]any{
		"name": name + " crm", "url": mcp.url(), "transport": "http",
	}), 201)
	check(t, "a server whose command a connector has", consoleCall(t, minh, "POST", install, map[string]any{}), 409, "ai_plugin_connector_taken")
	expectStatus(t, consoleCall(t, minh, "DELETE", settings+"/connectors/"+clash.ID, nil), 204)
	choices := map[string]any{
		"hosts": []string{"api.superdesign.dev", "superdesign.dev"}, "secrets": []map[string]any{{"name": "TOKEN", "value": token}},
		"context": []string{"output-styles/terse.md"},
	}
	p := expect[aiPlugin](t, consoleCall(t, minh, "POST", install, choices), 200)
	if len(p.Secrets) != 1 || p.Secrets[0].Hint != suffix[4:] || !p.Context[0].On || p.Servers[0].Status != "connected" ||
		p.Servers[0].Source != src || mcp.auth.Load() != "Bearer "+token {
		t.Fatalf("the plugin %+v, the server saw %v", p, mcp.auth.Load())
	}
	check(t, "an installed review", consoleCall(t, minh, "POST", install, map[string]any{}), 404, "ai_plugin_review_not_found")
	if list := expect[page[aiPlugin]](t, consoleCall(t, minh, "GET", plugins, nil), 200); !slices.ContainsFunc(list.Items,
		func(x aiPlugin) bool { return x.ID == p.ID }) {
		t.Fatalf("the plugins %+v", list)
	}
	pone := plugins + "/" + p.ID
	expectStatus(t, consoleCall(t, minh, "GET", pone, nil), 200)
	check(t, "no such plugin", consoleCall(t, minh, "GET", plugins+"/"+some, nil), 404, "ai_plugin_not_found")

	// A skill of the plugin's name is refused.
	skill := expect[aiSkillUpload](t, uploadSkill(t, minh, "SKILL.md", skillMD(name, "1", "Use when asked.")), 201)
	check(t, "a skill of a plugin's name", consoleCall(t, minh, "POST", settings+"/skills/uploads/"+skill.ID+"/install", nil), 409, "ai_plugin_name_taken")

	// The plugin's connector: only its tools turn on or off.
	conn := settings + "/connectors/" + p.Servers[0].ConnectorID
	owned := expect[struct {
		Plugin *struct {
			Name string `json:"name"`
		} `json:"plugin"`
	}](t, consoleCall(t, minh, "GET", conn, nil), 200)
	if owned.Plugin == nil || owned.Plugin.Name != name {
		t.Fatalf("the plugin's connector %+v", owned)
	}
	check(t, "a renamed plugin connector", consoleCall(t, minh, "PATCH", conn, map[string]any{"name": "Mine"}), 409, "ai_connector_plugin_owned")
	expectStatus(t, consoleCall(t, minh, "PATCH", conn, map[string]any{"tools_off": []string{"close_ticket"}}), 200)
	check(t, "a deleted plugin connector", consoleCall(t, minh, "DELETE", conn, nil), 409, "ai_connector_plugin_owned")
	check(t, "a plugin connector on alone", consoleCall(t, minh, "PUT", conn+"/agents/"+agent.ID, nil), 409, "ai_connector_plugin_owned")
	check(t, "a plugin connector off alone", consoleCall(t, minh, "DELETE", conn+"/agents/"+agent.ID, nil), 409, "ai_connector_plugin_owned")

	// Changes.
	check(t, "an empty change", consoleCall(t, minh, "PATCH", pone, map[string]any{}), 400, "")
	check(t, "a change of no plugin", consoleCall(t, minh, "PATCH", plugins+"/"+some, map[string]any{"hosts": []string{}}), 404, "ai_plugin_not_found")
	check(t, "a refused host", consoleCall(t, minh, "PATCH", pone, map[string]any{"hosts": []string{"a b"}}), 422, "ai_plugin_install_invalid")
	// A new secret connects again, and loses to a change made meanwhile.
	held, free := mcp.hold()
	slow := make(chan Response, 1)
	go func() {
		slow <- consoleCall(t, minh, "PATCH", pone, map[string]any{"secrets": []map[string]any{{"name": "TOKEN", "value": token + "-2"}}})
	}()
	select {
	case <-held:
	case <-time.After(10 * time.Second):
		free()
		t.Fatal("the plugin's server was never reached")
	}
	expectStatus(t, consoleCall(t, minh, "PATCH", pone, map[string]any{"hosts": choices["hosts"]}), 200)
	free()
	check(t, "a change that lost the race", <-slow, 409, "try_again")

	// On for the agent: its turn has the plugin.
	check(t, "on for no agent", consoleCall(t, minh, "PUT", pone+"/agents/"+some, nil), 404, "ai_agent_not_found")
	check(t, "off for no plugin", consoleCall(t, minh, "DELETE", plugins+"/"+some+"/agents/"+agent.ID, nil), 404, "ai_plugin_not_found")
	if on := expect[aiPlugin](t, consoleCall(t, minh, "PUT", pone+"/agents/"+agent.ID, nil), 200); len(on.Agents) != 1 {
		t.Fatalf("on for the agent %+v", on.Agents)
	}
	conversation := newConversation(t, lan)
	started := hold(t, lan, conversation.ID, agent.ID)
	ran := agentStub.ran(started.TurnID)
	if len(ran.Plugins) != 1 || ran.Plugins[0].Name != name || ran.Plugins[0].Digest != p.Digest || len(ran.Plugins[0].Skills) != 2 ||
		len(ran.Plugins[0].Context) != 1 || !ran.Sources[src] || ran.Secrets["TOKEN"] != token || ran.Egress == nil ||
		!slices.Contains(ran.Egress.Hosts, "api.superdesign.dev") {
		t.Fatalf("the turn's plugins %+v, sources %v, egress %+v", ran.Plugins, ran.Sources, ran.Egress)
	}
	res, ok := agentStub.callOf(started.TurnID, api.PluginSource, api.PluginURLTool, api.Plugin{Name: name, Digest: p.Digest})
	if !ok || res.Error != "" {
		t.Fatalf("the plugin's URL %+v", res)
	}
	var signed api.PluginURL
	if err := json.Unmarshal(res.Output, &signed); err != nil {
		t.Fatal(err)
	}
	get, err := http.Get(signed.URL) //nolint:noctx // a presigned URL on the test stack's Garage
	if err != nil {
		t.Fatal(err)
	}
	bundle, _ := io.ReadAll(get.Body)
	_ = get.Body.Close()
	if sum := sha256.Sum256(bundle); get.StatusCode != http.StatusOK || "sha256:"+hex.EncodeToString(sum[:]) != p.Digest {
		t.Fatalf("the bundle's GET: %d, %d bytes", get.StatusCode, len(bundle))
	}
	skills, _ := conversationSkills(t, lan, conversation.ID)
	if !slices.Contains(skills[agent.ID], name+":triage") {
		t.Fatalf("the conversation's skills %v", skills)
	}
	expect[agentTurnState](t, control(t, lan, started.TurnID, "stop", nil), 202)
	waitTurn(t, lan, started.TurnID)

	// A plugin whose context, with the agent's other plugins', passes a
	// turn's is refused.
	rs := expect[aiPluginReview](t, consoleCall(t, minh, "POST", reviews, map[string]any{"marketplace_id": mk.ID, "plugin": "styles-" + suffix}), 201)
	styles := expect[aiPlugin](t, consoleCall(t, minh, "POST", reviews+"/"+rs.ID+"/install", map[string]any{
		"context": []string{"output-styles/long.md"},
	}), 200)
	check(t, "context past a turn's", consoleCall(t, minh, "PUT", plugins+"/"+styles.ID+"/agents/"+agent.ID, nil), 422, "ai_plugin_context_full")
	expectStatus(t, consoleCall(t, minh, "DELETE", plugins+"/"+styles.ID, nil), 204)

	// A new version keeps the secret given before.
	r2 := expect[aiPluginReview](t, consoleCall(t, minh, "POST", reviews, map[string]any{"marketplace_id": mk.ID, "plugin": name}), 201)
	if r2.Replaces == nil || r2.Replaces.ID != p.ID {
		t.Fatalf("the second review %+v", r2.Replaces)
	}
	p2 := expect[aiPlugin](t, consoleCall(t, minh, "POST", reviews+"/"+r2.ID+"/install", map[string]any{
		"secrets": []map[string]any{{"name": "TOKEN"}},
	}), 200)
	if p2.ID != p.ID || len(p2.Agents) != 1 || len(p2.Secrets) != 1 || p2.Servers[0].ConnectorID != p.Servers[0].ConnectorID {
		t.Fatalf("the new version %+v", p2)
	}

	expectStatus(t, consoleCall(t, minh, "DELETE", pone+"/agents/"+agent.ID, nil), 200)
	expectStatus(t, consoleCall(t, minh, "DELETE", pone, nil), 204)
	check(t, "a removed plugin", consoleCall(t, minh, "DELETE", pone, nil), 404, "ai_plugin_not_found")
	check(t, "the connector of a removed plugin", consoleCall(t, minh, "GET", conn, nil), 404, "ai_connector_not_found")
	expectStatus(t, consoleCall(t, minh, "DELETE", one, nil), 204)
	check(t, "a removed marketplace", consoleCall(t, minh, "DELETE", one, nil), 404, "ai_marketplace_not_found")
	runJob(t, worker.JobPlugins)

	var kinds []string
	if err = db.QueryRow(context.Background(), `SELECT array_agg(action_kind ORDER BY acted_at, id) FROM platform.console_actions
WHERE target_kind IN ('ai_plugin', 'ai_marketplace') AND (details->>'name' = @name OR details->>'repo' = @repo)`,
		pgx.StrictNamedArgs{"name": name, "repo": repo}).Scan(&kinds); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{
		"ai.marketplace_add", "ai.marketplace_refresh", "ai.marketplace_remove", "ai.plugin_install", "ai.plugin_update",
		"ai.plugin_enable", "ai.plugin_disable", "ai.plugin_remove",
	} {
		if !slices.Contains(kinds, k) {
			t.Errorf("the plugin's console actions %v lack %s", kinds, k)
		}
	}
}
