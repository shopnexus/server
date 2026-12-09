package e2e

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/den-agent/den/api"
	"github.com/jackc/pgx/v5"
	"github.com/klauspost/compress/zstd"
	restate "github.com/restatedev/sdk-go"
	"github.com/restatedev/sdk-go/ingress"

	"github.com/shopnexus/server/internal/agent/worker"
	consoledomain "github.com/shopnexus/server/internal/console/domain"
)

// docsPublic is the docs site's public address, which the docs skill links.
const docsPublic = "https://docs.e2e.test"

// stubDocs is the docs site's plain copy: /llms.txt and each page as
// Markdown. down answers 503; edition changes the COD page.
type stubDocs struct {
	srv     *httptest.Server
	mu      sync.Mutex
	down    bool
	edition int
}

const docsIndex = `# Test Docs

> How the system works.

## Marketplace

- [The COD deal](/en/marketplace/cod-deal/): From a price to the door.
- [Glossary](/en/get-started/glossary/)

## Vietnamese

- [Giao dịch COD](/vi/marketplace/cod-deal/): Từ giá đến cửa.
`

func newDocs() *stubDocs {
	d := &stubDocs{}
	d.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		down, edition := d.down, d.edition
		d.mu.Unlock()
		if down {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/llms.txt":
			_, _ = io.WriteString(w, docsIndex)
		case "/en/marketplace/cod-deal.md":
			_, _ = fmt.Fprintf(w, "# The COD deal\n\nThe buyer who refuses at the door pays nothing. Edition %d.\n", edition)
		case "/en/get-started/glossary.md":
			_, _ = io.WriteString(w, "# Glossary\n\nCOD: cash on delivery.\n")
		default:
			http.NotFound(w, r)
		}
	}))
	return d
}

func (d *stubDocs) url() string { return d.srv.URL }

func (d *stubDocs) set(down bool, edition int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.down, d.edition = down, edition
}

type aiSkill struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	When        string   `json:"when"`
	Requires    []string `json:"requires"`
	Source      string   `json:"source"`
	Digest      string   `json:"digest"`
	FileCount   int      `json:"file_count"`
	Catalog     int      `json:"catalog_bytes"`
	InstalledBy string   `json:"installed_by"`
	UpdatedAt   string   `json:"updated_at"`
	Agents      []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"agents"`
}

type aiSkillUpload struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version"`
	When    string `json:"when"`
	SkillMD string `json:"skill_md"`
	Digest  string `json:"digest"`
	Files   []struct {
		Path string `json:"path"`
	} `json:"files"`
	Replaces *struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	} `json:"replaces"`
}

func (s aiSkill) on(agent string) bool {
	return slices.ContainsFunc(s.Agents, func(a struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	},
	) bool {
		return a.ID == agent
	})
}

// skillMD is a SKILL.md of name.
func skillMD(name, version, when string) string {
	return "---\nname: " + name + "\ndescription: File a lost parcel claim with the carrier.\nmetadata:\n  when: " + when +
		"\n  version: \"" + version + "\"\n  requires: jq\n---\n\n# Claim\n\n1. Read the ticket.\n"
}

func uploadSkill(t *testing.T, s consoleSession, file, body string) Response {
	t.Helper()
	return consoleCall(t, s, "POST", settings+"/skills/uploads?name="+url.QueryEscape(file), raw{"application/octet-stream", body})
}

// zipOfOrdered zips files in their order.
func zipOfOrdered(t *testing.T, files [][2]string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		w, err := zw.Create(f[0])
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, f[1])
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// conversationSkills is a conversation's skills, by agent.
func conversationSkills(t *testing.T, s consoleSession, conversation string) (byAgent map[string][]string, title string) {
	t.Helper()
	detail := expect[struct {
		Title  string `json:"title"`
		Skills []struct {
			AgentID string `json:"agent_id"`
			Skills  []struct {
				Name string `json:"name"`
			} `json:"skills"`
		} `json:"skills"`
	}](t, consoleCall(t, s, "GET", agentPath+"/conversations/"+conversation, nil), 200)
	out := map[string][]string{}
	for _, a := range detail.Skills {
		out[a.AgentID] = []string{}
		for _, sk := range a.Skills {
			out[a.AgentID] = append(out[a.AgentID], sk.Name)
		}
	}
	return out, detail.Title
}

// zipOf zips files, by path.
func zipOf(t *testing.T, files map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, body)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func listSkills(t *testing.T, s consoleSession) []aiSkill {
	t.Helper()
	return expect[struct {
		Items []aiSkill `json:"items"`
		Max   int       `json:"catalog_max_bytes"`
	}](t, consoleCall(t, s, "GET", settings+"/skills", nil), http.StatusOK).Items
}

// docsSkill is the docs skill, when the job wrote it.
func docsSkill(t *testing.T, s consoleSession) (aiSkill, bool) {
	t.Helper()
	items := listSkills(t, s)
	i := slices.IndexFunc(items, func(x aiSkill) bool { return x.Name == "docs" })
	if i < 0 {
		return aiSkill{}, false
	}
	return items[i], true
}

// skillURL asks for the bundle of a turn's skill as the runtime does, and
// downloads it.
func skillBundle(t *testing.T, turn string, sk api.Skill) ([]byte, stubResult) {
	t.Helper()
	res, ok := agentStub.callOf(turn, api.SkillSource, api.SkillURLTool, sk)
	if !ok {
		t.Fatal("the turn does not hold")
	}
	if res.Error != "" {
		return nil, res
	}
	var out api.SkillURL
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatal(err)
	}
	get, err := http.Get(out.URL) //nolint:noctx // a presigned URL on the test stack's Garage
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = get.Body.Close() }()
	body, _ := io.ReadAll(get.Body)
	if get.StatusCode != http.StatusOK {
		t.Fatalf("the bundle's GET: %d %s", get.StatusCode, body)
	}
	if sum := sha256.Sum256(body); "sha256:"+hex.EncodeToString(sum[:]) != sk.Digest {
		t.Fatal("the bundle's sha256 is not its digest")
	}
	return body, res
}

// untar reads a bundle's files.
func untar(t *testing.T, bundle []byte) map[string]string {
	t.Helper()
	zr, err := zstd.NewReader(bytes.NewReader(bundle))
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	out := map[string]string{}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			b, _ := io.ReadAll(tr)
			out[strings.TrimPrefix(h.Name, "./")] = string(b)
		}
	}
}

// An admin uploads a skill, reviews and installs it, turns it on for an
// agent within its skill list, and removes it. A conversation keeps the
// skills of its first turn; a member chooses one with /name, and the
// runtime gets its bundle at a presigned URL.
func TestConsoleAgentSkills(t *testing.T) {
	t.Parallel()
	lan := signInMember(t, consoledomain.RoleModerator)
	minh := signInMember(t, consoledomain.RoleAdmin)
	suffix := strings.ToLower(newID()[:8])
	name := "carrier-claim-" + suffix

	some := newID()
	for _, c := range [][2]string{
		{"GET", settings + "/skills"},
		{"DELETE", settings + "/skills/uploads/" + some},
		{"POST", settings + "/skills/uploads/" + some + "/install"},
		{"DELETE", settings + "/skills/" + some},
		{"PUT", settings + "/skills/" + some + "/agents/" + some},
		{"DELETE", settings + "/skills/" + some + "/agents/" + some},
	} {
		check(t, c[0]+" "+c[1]+" signed out", consoleCall(t, consoleSession{}, c[0], c[1], nil), 401, "")
		check(t, c[0]+" "+c[1]+" as a moderator", consoleCall(t, lan, c[0], c[1], nil), 403, "")
	}
	check(t, "an upload signed out", uploadSkill(t, consoleSession{}, "SKILL.md", "x"), 401, "")
	check(t, "an upload by a moderator", uploadSkill(t, lan, "SKILL.md", skillMD(name, "1.0", "Use when a parcel is lost.")), 403, "")
	check(t, "a SKILL.md without frontmatter", uploadSkill(t, minh, "SKILL.md", "# Claim\n"), 422, "ai_skill_invalid")
	check(t, "the docs skill's name", uploadSkill(t, minh, "SKILL.md", skillMD("docs", "1", "Use when asked.")), 422, "ai_skill_built_in")
	check(t, "a zip without SKILL.md", uploadSkill(t, minh, "x.zip", zipOf(t, map[string]string{"a/b.md": "x"})), 422, "ai_skill_invalid")
	check(t, "a path out of the zip", uploadSkill(t, minh, "x.zip", zipOf(t, map[string]string{"../SKILL.md": "x"})), 422, "ai_skill_invalid")
	underFile := uploadSkill(t, minh, "x.zip", zipOfOrdered(t, [][2]string{{"SKILL.md", skillMD(name, "1", "Use when asked.")}, {"ref", "x"}, {"ref/a.md", "x"}}))
	check(t, "a zip entry under a file", underFile, 422, "ai_skill_invalid")
	if !strings.Contains(string(underFile.Body), "a path that is a file") {
		t.Errorf("the reason %s", underFile.Body)
	}
	longDescription := "---\nname: " + name + "\ndescription: " + strings.Repeat("d", 201) + "\n---\n\n# Claim\n"
	long := uploadSkill(t, minh, "SKILL.md", longDescription)
	check(t, "a description over 200 without a when", long, 422, "ai_skill_invalid")
	if !strings.Contains(string(long.Body), "metadata.when") {
		t.Errorf("the reason %s", long.Body)
	}
	check(t, "an upload over 20 MB", uploadSkill(t, minh, "big.zip", strings.Repeat("x", 20<<20+1)), 413, "ai_skill_too_large")

	// A zip of a folder, discarded.
	zipped := expect[aiSkillUpload](t, uploadSkill(t, minh, "claim.zip", zipOf(t, map[string]string{
		name + "/SKILL.md": skillMD(name, "0.9", "Use when a parcel is lost."), name + "/ref/forms.md": "# Forms\n",
	})), 201)
	if len(zipped.Files) != 2 || zipped.Replaces != nil {
		t.Fatalf("the zip's upload %+v", zipped)
	}
	expectStatus(t, consoleCall(t, minh, "DELETE", settings+"/skills/uploads/"+zipped.ID, nil), 204)
	check(t, "a discarded upload", consoleCall(t, minh, "DELETE", settings+"/skills/uploads/"+zipped.ID, nil), 404, "ai_skill_upload_not_found")
	check(t, "a discarded upload's install", consoleCall(t, minh, "POST", settings+"/skills/uploads/"+zipped.ID+"/install", nil), 404, "ai_skill_upload_not_found")

	// One SKILL.md, reviewed and installed.
	up := expect[aiSkillUpload](t, uploadSkill(t, minh, "SKILL.md", skillMD(name, "1.0", "Use when a parcel is lost.")), 201)
	if up.Name != name || up.Version != "1.0" || up.When != "Use when a parcel is lost." || !strings.Contains(up.SkillMD, "# Claim") ||
		len(up.Files) != 1 || up.Files[0].Path != "SKILL.md" {
		t.Fatalf("the upload %+v", up)
	}
	installed := expect[aiSkill](t, consoleCall(t, minh, "POST", settings+"/skills/uploads/"+up.ID+"/install", nil), 200)
	if installed.Source != "upload" || installed.Digest != up.Digest || len(installed.Agents) != 0 || installed.InstalledBy != minh.ID ||
		!slices.Equal(installed.Requires, []string{"jq"}) || installed.Catalog != len("- "+name+": "+installed.When+"\n") {
		t.Fatalf("the installed skill %+v", installed)
	}

	agent := expect[aiAgent](t, consoleCall(t, minh, "POST", settings+"/agents", map[string]any{
		"name": "Claims " + suffix, "slug": "claims-" + suffix, "model": haiku, "instructions": "Claims.",
		"capabilities": []string{"accounts.read"},
	}), 201)
	skillAgent := settings + "/skills/" + installed.ID + "/agents/" + agent.ID
	on := expect[aiSkill](t, consoleCall(t, minh, "PUT", skillAgent, nil), 200)
	if !on.on(agent.ID) {
		t.Fatalf("the skill's agents %+v", on.Agents)
	}
	expectStatus(t, consoleCall(t, minh, "PUT", skillAgent, nil), 200)
	check(t, "a skill on for no such agent", consoleCall(t, minh, "PUT", settings+"/skills/"+installed.ID+"/agents/"+newID(), nil), 404, "ai_agent_not_found")
	check(t, "no such skill on", consoleCall(t, minh, "PUT", settings+"/skills/"+newID()+"/agents/"+agent.ID, nil), 404, "ai_skill_not_found")
	check(t, "no such skill off", consoleCall(t, minh, "DELETE", settings+"/skills/"+newID()+"/agents/"+agent.ID, nil), 404, "ai_skill_not_found")

	// The agent lists it; a member chooses it with /name.
	picks := expect[struct {
		Items []struct {
			ID     string `json:"id"`
			Skills []struct {
				Name string `json:"name"`
			} `json:"skills"`
		} `json:"items"`
		DocsURL string `json:"docs_url"`
	}](t, consoleCall(t, lan, "GET", "/v1/console/agents", nil), 200)
	check(t, "the agents signed out", consoleCall(t, consoleSession{}, "GET", "/v1/console/agents", nil), 401, "")
	if picks.DocsURL != docsPublic {
		t.Errorf("docs_url %q", picks.DocsURL)
	}
	if i := slices.IndexFunc(picks.Items, func(a struct {
		ID     string `json:"id"`
		Skills []struct {
			Name string `json:"name"`
		} `json:"skills"`
	},
	) bool {
		return a.ID == agent.ID
	}); i < 0 || len(picks.Items[i].Skills) != 1 || picks.Items[i].Skills[0].Name != name {
		t.Fatalf("the agents a member picks %+v", picks.Items)
	}
	other := expect[aiAgent](t, consoleCall(t, minh, "POST", settings+"/agents", map[string]any{
		"name": "Returns " + suffix, "slug": "returns-" + suffix, "model": haiku, "instructions": "Returns.",
		"capabilities": []string{"accounts.read"},
	}), 201)
	conversation := newConversation(t, lan)
	// The other agent's first turn fixes its own skills, none.
	first := ask(t, lan, conversation.ID, "Xin chào", other.ID)
	waitTurn(t, lan, first.TurnID)
	if got := agentStub.ran(first.TurnID).Skills; len(got) != 0 {
		t.Fatalf("the other agent's skills %+v", got)
	}
	check(t, "a question of only a skill", consoleCall(t, lan, "POST", agentPath+"/conversations/"+conversation.ID+"/turns",
		map[string]any{"text": "/" + name + "  ", "agent_id": agent.ID}), 422, "agent_input_rejected")
	held := ask(t, lan, conversation.ID, "/"+name+" T-104 thất lạc", agent.ID)
	waitTurn(t, lan, held.TurnID)
	sent := agentStub.ran(held.TurnID)
	if len(sent.Skills) != 1 || sent.Skills[0].Name != name || sent.Skills[0].Digest != installed.Digest {
		t.Fatalf("the turn's skills %+v", sent.Skills)
	}
	if last := sent.History[len(sent.History)-1]; !slices.Equal(last.Skills, []string{name}) || last.Content != "T-104 thất lạc" {
		t.Fatalf("the member's message %+v", last)
	}
	detail := expect[struct {
		Messages []struct {
			Skills []string `json:"skills"`
		} `json:"messages"`
	}](t, consoleCall(t, lan, "GET", agentPath+"/conversations/"+conversation.ID, nil), 200)
	if !slices.ContainsFunc(detail.Messages, func(m struct {
		Skills []string `json:"skills"`
	},
	) bool {
		return slices.Equal(m.Skills, []string{name})
	}) {
		t.Fatalf("the conversation %+v", detail)
	}
	fixed, _ := conversationSkills(t, lan, conversation.ID)
	if !slices.Equal(fixed[agent.ID], []string{name}) || fixed[other.ID] == nil || len(fixed[other.ID]) != 0 {
		t.Fatalf("the conversation's skills %+v", fixed)
	}
	// The other agent keeps its own: none.
	back := ask(t, lan, conversation.ID, "Còn ai?", other.ID)
	waitTurn(t, lan, back.TurnID)
	if got := agentStub.ran(back.TurnID).Skills; len(got) != 0 {
		t.Fatalf("the other agent took the agent's skills %+v", got)
	}
	titled := newConversation(t, lan)
	waitTurn(t, lan, ask(t, lan, titled.ID, "/"+name+" Đơn T-9 thất lạc", agent.ID).TurnID)
	if _, title := conversationSkills(t, lan, titled.ID); title != "Đơn T-9 thất lạc" {
		t.Errorf("the title %q", title)
	}

	// A held turn gets its skill's bundle, and no other.
	held = hold(t, lan, conversation.ID, agent.ID)
	bundle, _ := skillBundle(t, held.TurnID, sent.Skills[0])
	if files := untar(t, bundle); !strings.Contains(files["SKILL.md"], "name: "+name) {
		t.Fatalf("the bundle's files %v", files)
	}
	if _, res := skillBundle(t, held.TurnID, api.Skill{Name: name, Digest: "sha256:" + strings.Repeat("0", 64), When: "x"}); res.Error == "" {
		t.Fatal("a digest the turn lacks got a URL")
	}
	expectStatus(t, control(t, lan, held.TurnID, "stop", nil), http.StatusAccepted)
	waitTurn(t, lan, held.TurnID)

	// A new version keeps the agents; the conversation keeps the first.
	next := expect[aiSkillUpload](t, uploadSkill(t, minh, "SKILL.md", skillMD(name, "1.1", "Use when a parcel is lost or broken.")), 201)
	if next.Replaces == nil || next.Replaces.ID != installed.ID || next.Replaces.Version != "1.0" {
		t.Fatalf("the new version's upload %+v", next)
	}
	v2 := expect[aiSkill](t, consoleCall(t, minh, "POST", settings+"/skills/uploads/"+next.ID+"/install", nil), 200)
	if v2.ID != installed.ID || v2.Version != "1.1" || !v2.on(agent.ID) {
		t.Fatalf("the new version %+v", v2)
	}
	again := ask(t, lan, conversation.ID, "Còn gì nữa?", agent.ID)
	waitTurn(t, lan, again.TurnID)
	if got := agentStub.ran(again.TurnID).Skills; len(got) != 1 || got[0].Digest != installed.Digest {
		t.Fatalf("the conversation's skills changed: %+v", got)
	}
	fresh := ask(t, lan, newConversation(t, lan).ID, "Xin chào", agent.ID)
	waitTurn(t, lan, fresh.TurnID)
	if got := agentStub.ran(fresh.TurnID).Skills; len(got) != 1 || got[0].Digest != v2.Digest {
		t.Fatalf("a new conversation's skills %+v", got)
	}

	// The agent's skill list holds 8 KB.
	ctx := context.Background()
	digest := "sha256:" + strings.Repeat("a", 64)
	if _, err := db.Exec(ctx, `INSERT INTO agent_skill_bundles (digest, size_bytes, created_at) VALUES (@d, 1, now())
ON CONFLICT DO NOTHING`, pgx.StrictNamedArgs{"d": digest}); err != nil {
		t.Fatal(err)
	}
	for i := range 40 {
		id := newID()
		if _, err := db.Exec(ctx, `INSERT INTO agent_skills (id, name, skill_version, description, use_when, requires, digest,
    size_bytes, file_count, skill_source, installed_by, installed_at, updated_at)
VALUES (@id, @name, '', 'Filler.', @when, '{}', @d, 1, 1, 'upload', @by, now(), now());
`, pgx.StrictNamedArgs{"id": id, "name": fmt.Sprintf("filler-%s-%d", suffix, i), "when": strings.Repeat("w", 190), "d": digest, "by": minh.ID}); err != nil {
			t.Fatal(err)
		}
		res := consoleCall(t, minh, "PUT", settings+"/skills/"+id+"/agents/"+agent.ID, nil)
		if res.Status == 422 {
			check(t, "a skill past the list", res, 422, "ai_skill_list_full")
			break
		}
		expectStatus(t, res, 200)
		if i == 39 {
			t.Fatal("40 skills fit an agent's skill list")
		}
	}
	// A new version whose line no longer fits an agent's list is refused.
	used := 0
	for _, x := range listSkills(t, minh) {
		if x.on(agent.ID) {
			used += x.Catalog
		}
	}
	pad := "pad-" + suffix
	if room := 8<<10 - used - len("- "+pad+": \n") - 10; room > 0 {
		id := newID()
		if _, err := db.Exec(ctx, `INSERT INTO agent_skills (id, name, skill_version, description, use_when, requires, digest,
    size_bytes, file_count, skill_source, installed_by, installed_at, updated_at)
VALUES (@id, @name, '', 'Filler.', @when, '{}', @d, 1, 1, 'upload', @by, now(), now())`,
			pgx.StrictNamedArgs{"id": id, "name": pad, "when": strings.Repeat("w", room), "d": digest, "by": minh.ID}); err != nil {
			t.Fatal(err)
		}
		expectStatus(t, consoleCall(t, minh, "PUT", settings+"/skills/"+id+"/agents/"+agent.ID, nil), 200)
	}
	longer := expect[aiSkillUpload](t, uploadSkill(t, minh, "SKILL.md", skillMD(name, "1.2", "Use when a parcel is lost, broken, late or sent to the wrong address.")), 201)
	check(t, "a new version past an agent's list", consoleCall(t, minh, "POST", settings+"/skills/uploads/"+longer.ID+"/install", nil), 422, "ai_skill_list_full")
	if still := expect[aiSkill](t, consoleCall(t, minh, "PUT", skillAgent, nil), 200); still.Version != "1.1" {
		t.Fatalf("a refused version installed: %+v", still)
	}
	expectStatus(t, consoleCall(t, minh, "DELETE", settings+"/skills/uploads/"+longer.ID, nil), 204)
	if _, err := db.Exec(ctx, `DELETE FROM agent_skills WHERE name LIKE @like OR name = @pad`,
		pgx.StrictNamedArgs{"like": "filler-" + suffix + "-%", "pad": pad}); err != nil {
		t.Fatal(err)
	}

	off := expect[aiSkill](t, consoleCall(t, minh, "DELETE", skillAgent, nil), 200)
	if off.on(agent.ID) {
		t.Fatal("the skill is still on")
	}
	expectStatus(t, consoleCall(t, minh, "DELETE", skillAgent, nil), 200)
	// A skill turned off leaves the conversations it was fixed in.
	gone := ask(t, lan, conversation.ID, "Thế còn đơn khác?", agent.ID)
	waitTurn(t, lan, gone.TurnID)
	if got := agentStub.ran(gone.TurnID).Skills; len(got) != 0 {
		t.Fatalf("a skill turned off still went: %+v", got)
	}
	if fixed, _ = conversationSkills(t, lan, conversation.ID); fixed[agent.ID] == nil || len(fixed[agent.ID]) != 0 {
		t.Fatalf("the conversation's skills after off %+v", fixed)
	}
	expectStatus(t, consoleCall(t, minh, "DELETE", settings+"/skills/"+installed.ID, nil), 204)
	check(t, "a removed skill", consoleCall(t, minh, "DELETE", settings+"/skills/"+installed.ID, nil), 404, "ai_skill_not_found")
	var kinds []string
	if err := db.QueryRow(ctx, `SELECT array_agg(action_kind ORDER BY acted_at) FROM console_actions
WHERE target_kind = 'ai_skill' AND details ->> 'name' = @name`, pgx.StrictNamedArgs{"name": name}).Scan(&kinds); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(kinds, []string{"ai.skill_install", "ai.skill_enable", "ai.skill_install", "ai.skill_disable", "ai.skill_remove"}) {
		t.Errorf("the skill's console actions %v", kinds)
	}
}

// runJob runs one of the agent's jobs and waits for it.
func runJob(t *testing.T, job string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	jobs := ingress.Service[string, restate.Void](ingress.NewClient(serverConfig.Restate.IngressURL),
		serverConfig.Restate.ServicePrefix+worker.JobsService, "Run")
	if _, err := jobs.Request(ctx, job, restate.WithIdempotencyKey("e2e-"+job+"-"+newID())); err != nil {
		t.Fatalf("job %s: %v", job, err)
	}
}

// The docs job writes the docs skill from the docs site's English pages,
// linked in Vietnamese where a page has one, on for the Console assistant;
// unchanged docs and a site that is down leave it as it is. It cannot be
// removed.
func TestDocsSkill(t *testing.T) {
	t.Parallel()
	minh := signInMember(t, consoledomain.RoleAdmin)
	lan := signInMember(t, consoledomain.RoleModerator)
	docsStub.set(false, 1)
	runJob(t, worker.JobDocs)
	docs, ok := docsSkill(t, minh)
	if !ok || docs.Source != "docs" || docs.FileCount != 3 || docs.InstalledBy != "" ||
		!strings.Contains(docs.When, "how the system works") || !docs.on("0193e000-0000-7000-8000-00000000a101") {
		t.Fatalf("the docs skill %+v", docs)
	}
	check(t, "removing the docs skill", consoleCall(t, minh, "DELETE", settings+"/skills/"+docs.ID, nil), 409, "ai_skill_built_in")

	runJob(t, worker.JobDocs)
	if same, _ := docsSkill(t, minh); same.Digest != docs.Digest || same.UpdatedAt != docs.UpdatedAt {
		t.Fatalf("unchanged docs wrote the skill again: %+v", same)
	}
	docsStub.set(true, 2)
	runJob(t, worker.JobDocs)
	if kept, _ := docsSkill(t, minh); kept.Digest != docs.Digest {
		t.Fatal("a docs site that is down changed the skill")
	}
	docsStub.set(false, 2)
	runJob(t, worker.JobDocs)
	changed, _ := docsSkill(t, minh)
	if changed.Digest == docs.Digest || changed.ID != docs.ID || !changed.on("0193e000-0000-7000-8000-00000000a101") {
		t.Fatalf("changed docs %+v", changed)
	}

	// A new conversation of the Console assistant has it; its bundle holds
	// the index and the pages.
	held := hold(t, lan, newConversation(t, lan).ID)
	refs := agentStub.ran(held.TurnID).Skills
	i := slices.IndexFunc(refs, func(r api.Skill) bool { return r.Name == "docs" })
	if i < 0 || refs[i].Digest != changed.Digest {
		t.Fatalf("the turn's skills %+v", refs)
	}
	bundle, _ := skillBundle(t, held.TurnID, refs[i])
	files := untar(t, bundle)
	md, cod := files["SKILL.md"], files["pages/marketplace/cod-deal.md"]
	if !strings.Contains(md, "[Giao dịch COD]("+docsPublic+"/vi/marketplace/cod-deal/) `marketplace/cod-deal.md`: From a price to the door.") ||
		!strings.Contains(md, "[Glossary]("+docsPublic+"/en/get-started/glossary/) `get-started/glossary.md`") ||
		!strings.HasPrefix(cod, "Link: "+docsPublic+"/vi/marketplace/cod-deal/\n\n# The COD deal") || !strings.Contains(cod, "Edition 2") {
		t.Fatalf("the docs bundle: SKILL.md %q, cod %q", md, cod)
	}
	expectStatus(t, control(t, lan, held.TurnID, "stop", nil), http.StatusAccepted)
	waitTurn(t, lan, held.TurnID)

	// The sweep keeps a bundle a conversation names, and deletes an old one
	// nothing names.
	old := "sha256:" + fmt.Sprintf("%064x", time.Now().UnixNano())
	if _, err := db.Exec(context.Background(), `INSERT INTO agent_skill_bundles (digest, size_bytes, created_at)
VALUES (@d, 1, now() - interval '2 hours')`, pgx.StrictNamedArgs{"d": old}); err != nil {
		t.Fatal(err)
	}
	runJob(t, worker.JobSkills)
	var left int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM agent_skill_bundles WHERE digest = @d`,
		pgx.StrictNamedArgs{"d": old}).Scan(&left); err != nil || left != 0 {
		t.Fatalf("an old bundle nothing names after the sweep: %d %v", left, err)
	}
	var n int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM agent_skill_bundles WHERE digest = @d`,
		pgx.StrictNamedArgs{"d": changed.Digest}).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the docs bundle after the sweep: %d %v", n, err)
	}
}
