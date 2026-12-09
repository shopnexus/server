package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/den-agent/den/api"
	"github.com/den-agent/den/plugin"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
	"github.com/shopnexus/server/internal/platform/apperr"
	"github.com/shopnexus/server/internal/platform/authn"
	"github.com/shopnexus/server/internal/provider/github"
)

// NewPluginReview is the AIPluginReviewNew schema: a marketplace's plugin
// to review.
type NewPluginReview struct {
	MarketplaceID uuid.UUID `json:"marketplace_id"`
	Plugin        string    `json:"plugin"`
}

// PluginSkillView is the AIPluginSkill schema.
type PluginSkillView struct {
	Name         string   `json:"name"`
	From         string   `json:"from"`
	When         string   `json:"when"`
	Requires     []string `json:"requires"`
	CatalogBytes int      `json:"catalog_bytes"`
}

// PluginContextView is the AIPluginContext schema: a text the plugin puts
// before every turn, sent only once accepted.
type PluginContextView struct {
	From  string `json:"from"`
	Name  string `json:"name"`
	Text  string `json:"text"`
	Bytes int    `json:"bytes"`
	On    bool   `json:"on"`
}

// PluginServerView is the AIPluginServer schema: one of the plugin's MCP
// servers, which runs as a connector or why it does not.
type PluginServerView struct {
	Name        string     `json:"name"`
	Transport   string     `json:"transport"`
	URL         string     `json:"url,omitempty"`
	Command     []string   `json:"command,omitempty"`
	Headers     []string   `json:"headers"`
	Source      string     `json:"source,omitempty"`
	Runs        bool       `json:"runs"`
	Why         string     `json:"why,omitempty"`
	ConnectorID *uuid.UUID `json:"connector_id,omitempty"`
	Status      string     `json:"status,omitempty"`
}

// PluginSettingView is the AIPluginSetting schema: a value the plugin asks
// for. A sensitive one is the secret Secret names.
type PluginSettingView struct {
	Key         string  `json:"key"`
	Title       string  `json:"title,omitempty"`
	Description string  `json:"description,omitempty"`
	Default     string  `json:"default,omitempty"`
	Sensitive   bool    `json:"sensitive"`
	Secret      string  `json:"secret,omitempty"`
	Value       *string `json:"value,omitempty"`
}

// PluginNeed is the AIPluginNeed schema.
type PluginNeed struct {
	Name string `json:"name"`
	From string `json:"from"`
	Why  string `json:"why,omitempty"`
}

// PluginNeeds is the AIPluginNeeds schema.
type PluginNeeds struct {
	Commands []PluginNeed `json:"commands"`
	Hosts    []PluginNeed `json:"hosts"`
	Secrets  []PluginNeed `json:"secrets"`
}

// PluginPart is the AIPluginPart schema: a part that works differently
// than in the plugin's harness, or one left out, and why.
type PluginPart struct {
	Part string `json:"part"`
	Text string `json:"text"`
}

// pluginParts are what a review and a plugin show of the plugin as read.
type pluginParts struct {
	Dialect         string              `json:"dialect"`
	Skills          []PluginSkillView   `json:"skills"`
	CatalogBytes    int                 `json:"catalog_bytes"`
	Context         []PluginContextView `json:"context"`
	Servers         []PluginServerView  `json:"servers"`
	Settings        []PluginSettingView `json:"settings"`
	Bin             []string            `json:"bin"`
	Needs           PluginNeeds         `json:"needs"`
	Notes           []PluginPart        `json:"notes"`
	Unsupported     []PluginPart        `json:"unsupported"`
	CatalogMaxBytes int                 `json:"catalog_max_bytes"`
	ContextMaxBytes int                 `json:"context_max_bytes"`
}

// PluginReviewView is the AIPluginReview schema: a plugin read for an
// admin's review, with what it would install.
type PluginReviewView struct {
	pluginParts

	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	Version     string    `json:"version"`
	Description string    `json:"description"`
	// Secrets are the secrets the plugin names, each a value to give.
	Secrets   []string                `json:"secrets"`
	FileCount int                     `json:"file_count"`
	SizeBytes int64                   `json:"size_bytes"`
	Digest    string                  `json:"digest"`
	Source    repository.PluginOrigin `json:"source"`
	Replaces  *PluginInstalled        `json:"replaces,omitempty"`
	CreatedAt time.Time               `json:"created_at"`
}

// pluginKey is the object key of a plugin's bundle.
func pluginKey(digest string) string {
	return "agent/plugins/" + strings.TrimPrefix(digest, "sha256:") + ".tar.zst"
}

// partsOf is what the views show of p: contexts in on are on, and
// connectors give each server that runs its connector.
func partsOf(p plugin.Plugin, on []string, connectors []repository.Connector) pluginParts {
	out := pluginParts{
		Dialect: p.Dialect, Skills: []PluginSkillView{}, Context: []PluginContextView{}, Servers: []PluginServerView{},
		Settings: []PluginSettingView{}, Bin: nonNil(p.Bin), Notes: []PluginPart{}, Unsupported: []PluginPart{},
		Needs:           PluginNeeds{Commands: needs(p.Needs.Commands), Hosts: needs(p.Needs.Hosts), Secrets: needs(p.Needs.Secrets)},
		CatalogBytes:    p.CatalogBytes(p.Name),
		CatalogMaxBytes: domain.MaxSkillList, ContextMaxBytes: api.MaxPluginContext,
	}
	for _, sk := range p.Skills {
		out.Skills = append(out.Skills, PluginSkillView{
			Name: sk.Name, From: sk.From, When: sk.When, Requires: nonNil(sk.Requires), CatalogBytes: sk.CatalogBytes(p.Name),
		})
	}
	for _, c := range p.Context {
		out.Context = append(out.Context, PluginContextView{
			From: c.From, Name: c.Name, Text: c.Text, Bytes: len(c.Text), On: slices.Contains(on, c.From),
		})
	}
	for _, t := range p.Tools {
		v := PluginServerView{Name: t.Name, Transport: t.Transport, URL: t.URL, Command: t.Command, Headers: headerNames(t)}
		v.Source, v.Why = serverSource(p.Name, t)
		v.Runs = v.Why == ""
		if i := slices.IndexFunc(connectors, func(c repository.Connector) bool { return c.Source == v.Source }); v.Runs && i >= 0 {
			v.ConnectorID, v.Status = &connectors[i].ID, connectors[i].Status
		}
		out.Servers = append(out.Servers, v)
	}
	for _, st := range p.Settings {
		v := PluginSettingView{Key: st.Key, Title: st.Title, Description: st.Description, Default: settingDefault(st), Sensitive: st.Sensitive}
		if st.Sensitive {
			v.Secret = domain.OptionSecret(st.Key)
		}
		out.Settings = append(out.Settings, v)
	}
	for _, n := range p.Notes {
		out.Notes = append(out.Notes, PluginPart{Part: n.Part, Text: n.Text})
	}
	for _, u := range p.Unsupported {
		out.Unsupported = append(out.Unsupported, PluginPart{Part: u.Part, Text: u.Why})
	}
	return out
}

func needs(list []plugin.Need) []PluginNeed {
	out := make([]PluginNeed, 0, len(list))
	for _, n := range list {
		out = append(out, PluginNeed{Name: n.Name, From: n.From, Why: n.Why})
	}
	return out
}

// headerNames is the names of a server's headers, in order.
func headerNames(t plugin.MCPServer) []string {
	out := make([]string, 0, len(t.Headers))
	for k := range t.Headers {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// settingDefault is a setting's default as text.
func settingDefault(st plugin.Setting) string {
	switch v := st.Default.(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

// pluginSecretNames are the secrets p names: those it needs, and the one of each
// sensitive setting.
func pluginSecretNames(p plugin.Plugin) []string {
	var out []string
	for _, n := range p.Needs.Secrets {
		if !slices.Contains(out, n.Name) {
			out = append(out, n.Name)
		}
	}
	for _, st := range p.Settings {
		if name := domain.OptionSecret(st.Key); st.Sensitive && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return nonNil(out)
}

// serverSource is the command a plugin's server runs as, a connector's
// source, or why it does not run.
func serverSource(pluginName string, t plugin.MCPServer) (source, why string) {
	switch {
	case t.Transport == "stdio":
		return "", "a local server: the server runs none for the agent"
	case t.Transport != domain.TransportHTTP && t.Transport != domain.TransportSSE:
		return "", "its transport " + t.Transport + " is not run"
	case !strings.HasPrefix(t.URL, "https://"):
		return "", "its address is not https://, which a connector needs"
	}
	name := t.Name
	if name != pluginName {
		name = pluginName + "-" + t.Name
	}
	src := domain.SourceName(name)
	if err := domain.CheckSource(src); err != nil {
		return "", "its name makes no command the agent may have"
	}
	return src, ""
}

// GetPluginReview reads a review.
//
// UC-MOD-12.
func (s *Agent) GetPluginReview(ctx context.Context, id uuid.UUID) (PluginReviewView, error) {
	r, err := s.d.Plugins.Review(ctx, id)
	if errors.Is(err, repository.ErrNotFound) {
		return PluginReviewView{}, domain.ErrPluginReviewNotFound
	}
	if err != nil {
		return PluginReviewView{}, fmt.Errorf("read the review: %w", err)
	}
	return s.reviewView(ctx, r)
}

func (s *Agent) reviewView(ctx context.Context, r repository.PluginReview) (PluginReviewView, error) {
	out := PluginReviewView{
		pluginParts: partsOf(r.Plugin, nil, nil), ID: r.ID, Name: r.Name, Version: r.Version, Description: r.Description,
		Secrets: pluginSecretNames(r.Plugin), FileCount: r.FileCount, SizeBytes: r.SizeBytes, Digest: r.Digest, Source: r.Origin,
		CreatedAt: r.CreatedAt,
	}
	installed, err := s.d.Plugins.PluginNamed(ctx, r.Name)
	switch {
	case err == nil:
		out.Replaces = &PluginInstalled{ID: installed.ID, Version: installed.Version}
	case errors.Is(err, repository.ErrNotFound):
	default:
		return PluginReviewView{}, fmt.Errorf("read the plugin of the name: %w", err)
	}
	return out, nil
}

// DiscardPluginReview deletes a review not installed.
//
// UC-MOD-12.
func (s *Agent) DiscardPluginReview(ctx context.Context, _ authn.ConsoleMember, id uuid.UUID) error {
	if err := s.d.Plugins.DeleteReview(ctx, id); errors.Is(err, repository.ErrNotFound) {
		return domain.ErrPluginReviewNotFound
	} else if err != nil {
		return fmt.Errorf("discard the review: %w", err)
	}
	return nil
}

// ReviewPlugin reads a marketplace's plugin at its pinned commit, packs it
// and keeps it for review. Nothing is on until an admin installs it.
//
// UC-MOD-12.
func (s *Agent) ReviewPlugin(ctx context.Context, caller authn.ConsoleMember, in NewPluginReview) (PluginReviewView, error) {
	m, err := s.marketplaceOf(ctx, in.MarketplaceID)
	if err != nil {
		return PluginReviewView{}, err
	}
	i := slices.IndexFunc(m.Entries, func(e domain.PluginEntry) bool { return e.Name == in.Plugin })
	if i < 0 {
		return PluginReviewView{}, domain.ErrPluginEntryNotFound
	}
	e := m.Entries[i]
	if e.Source == nil {
		return PluginReviewView{}, domain.ErrPluginNotInstallable.WithReason(e.Why)
	}
	dir, err := os.MkdirTemp("", "plugin-review-*")
	if err != nil {
		return PluginReviewView{}, fmt.Errorf("make the review's directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	root := filepath.Join(dir, "plugin")
	files, size, links, err := s.fetchPlugin(ctx, *e.Source, root)
	if err != nil {
		return PluginReviewView{}, err
	}
	if len(e.Manifest) > 0 {
		// The entry is the whole manifest (strict false), as Claude Code reads it.
		if err = os.MkdirAll(filepath.Join(root, ".claude-plugin"), 0o700); err == nil {
			err = os.WriteFile(filepath.Join(root, ".claude-plugin", "plugin.json"), e.Manifest, 0o600)
		}
		if err != nil {
			return PluginReviewView{}, fmt.Errorf("write the entry's manifest: %w", err)
		}
	}
	marketplace := m.ID
	origin := repository.PluginOrigin{
		Kind: repository.OriginMarketplace, MarketplaceID: &marketplace, Marketplace: m.Repo, Repo: e.Source.Repo,
		Path: e.Source.Path, SHA: e.Source.SHA,
	}
	return s.keepReview(ctx, caller, root, filepath.Join(dir, "work"), origin, files, size, links)
}

// pluginLimits are what an uploaded plugin may unpack to.
var pluginLimits = unpackLimits{
	files: domain.MaxPluginFiles, bytes: domain.MaxPluginBytes, invalid: domain.ErrPluginInvalid, tooLarge: domain.ErrPluginTooLarge,
}

// UploadPlugin reads a plugin from a zip of its folder, packs it and keeps
// it for review, as ReviewPlugin does.
//
// UC-MOD-12.
func (s *Agent) UploadPlugin(ctx context.Context, caller authn.ConsoleMember, file string, body io.Reader) (PluginReviewView, error) {
	if !strings.EqualFold(path.Ext(file), ".zip") {
		return PluginReviewView{}, domain.ErrPluginInvalid.WithReason("upload the plugin's folder as a zip")
	}
	data, err := io.ReadAll(io.LimitReader(body, domain.MaxPluginUploadBytes+1))
	if err != nil {
		return PluginReviewView{}, fmt.Errorf("read the upload: %w", err)
	}
	if len(data) > domain.MaxPluginUploadBytes {
		return PluginReviewView{}, domain.ErrPluginTooLarge
	}
	dir, err := os.MkdirTemp("", "plugin-upload-*")
	if err != nil {
		return PluginReviewView{}, fmt.Errorf("make the upload's directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	root := filepath.Join(dir, "plugin")
	files, size, err := unzip(data, root, pluginLimits)
	if err != nil {
		return PluginReviewView{}, err
	}
	if top, ok := oneFolder(root); ok && !(plugin.Claude{}).Detect(root) {
		root = top
	}
	origin := repository.PluginOrigin{Kind: repository.OriginUpload, File: file}
	return s.keepReview(ctx, caller, root, filepath.Join(dir, "work"), origin, files, size, nil)
}

// keepReview reads the plugin in root, packs it, keeps the bundle in the
// object store and the plugin for review. links are the links left out of
// its files, which the review lists as left out.
func (s *Agent) keepReview(ctx context.Context, caller authn.ConsoleMember, root, work string, origin repository.PluginOrigin,
	files int, size int64, links []string,
) (PluginReviewView, error) {
	p, err := plugin.Read(ctx, root, work)
	if err != nil {
		return PluginReviewView{}, domain.ErrPluginInvalid.WithReason(strings.ReplaceAll(err.Error(), root, "."))
	}
	if !domain.ValidPluginName(p.Name) {
		return PluginReviewView{}, domain.ErrPluginInvalid.WithReason(fmt.Sprintf(
			"the plugin's name %q is not at most 64 lowercase letters, digits and single hyphens", p.Name))
	}
	for _, l := range links {
		p.Unsupported = append(p.Unsupported, plugin.Unsupported{Part: l, Why: "a link: the server leaves links out"})
	}
	p.Settings = slices.DeleteFunc(p.Settings, func(st plugin.Setting) bool {
		if !st.Sensitive || domain.PluginSecretName(domain.OptionSecret(st.Key)) {
			return false
		}
		p.Unsupported = append(p.Unsupported, plugin.Unsupported{Part: "setting " + st.Key, Why: fmt.Sprintf(
			"a sensitive setting is the secret %s, which is no secret name a turn takes (at most %d capitals, digits and _)",
			domain.OptionSecret(st.Key), domain.MaxSecretName)})
		return true
	})
	var bundle bytes.Buffer
	digest, err := plugin.Pack(ctx, p, &bundle)
	if err != nil {
		return PluginReviewView{}, domain.ErrPluginInvalid.WithReason(strings.ReplaceAll(err.Error(), root, "."))
	}
	now := s.d.Now().UTC().Truncate(time.Microsecond)
	n := int64(bundle.Len())
	// The row first, so a sweep spares the object while the review is kept.
	if err = s.d.Plugins.KeepBundle(ctx, repository.SkillBundle{Digest: digest, SizeBytes: n, At: now}); err != nil {
		return PluginReviewView{}, fmt.Errorf("keep the plugin's bundle: %w", err)
	}
	if err = s.d.Objects.Put(ctx, pluginKey(digest), "application/zstd", &bundle, n); err != nil {
		return PluginReviewView{}, domain.ErrUnavailable.WithCause(fmt.Errorf("store the plugin's bundle: %w", err))
	}
	r := repository.PluginReview{
		ID: uuid.NewV7(), Name: p.Name, Version: p.Version, Description: p.Description, Digest: digest, SizeBytes: size,
		FileCount: files, Plugin: p, Origin: origin, CreatedBy: caller.MemberID, CreatedAt: now,
	}
	if err = s.d.Plugins.KeepReview(ctx, r); err != nil {
		return PluginReviewView{}, fmt.Errorf("keep the review: %w", err)
	}
	return s.reviewView(ctx, r)
}

// errRepoTooLarge is a repo's tarball past domain.MaxRepoDownload.
var errRepoTooLarge = errors.New("the repo's download is too large")

// capped reads r and fails past left bytes.
type capped struct {
	r    io.Reader
	left int64
}

func (c *capped) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, errRepoTooLarge
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	return n, err //nolint:wrapcheck // a reader's io.EOF goes as it is
}

// fetchPlugin downloads src's repo at its commit within
// domain.GitHubFetchFor and writes src's directory of it to dir. Links
// are left out and returned by path.
func (s *Agent) fetchPlugin(ctx context.Context, src domain.PluginSource, dir string) (files int, size int64, links []string, err error) {
	ctx, cancel := context.WithTimeout(ctx, domain.GitHubFetchFor)
	defer cancel()
	body, err := s.d.GitHub.Tarball(ctx, src.Repo, src.SHA)
	if errors.Is(err, github.ErrNotFound) {
		return 0, 0, nil, domain.ErrPluginNotInstallable.WithReason(fmt.Sprintf("GitHub has no public repo %s at %s", src.Repo, src.SHA))
	}
	if err != nil {
		return 0, 0, nil, domain.ErrGitHubUnavailable.WithCause(err)
	}
	defer func() { _ = body.Close() }()
	return extractRepo(&capped{r: body, left: domain.MaxRepoDownload}, dir, src.Path)
}

// extractRepo writes the files under sub ("" for all) of a repo's gzipped
// tarball, whose entries are under one top folder, to dir, within
// pluginLimits. Links are left out and returned by path.
func extractRepo(r io.Reader, dir, sub string) (files int, size int64, links []string, err error) {
	broken := func(err error) error {
		var known *apperr.Error
		switch {
		case errors.Is(err, errRepoTooLarge):
			return domain.ErrPluginTooLarge
		case errors.As(err, &known):
			return err
		}
		return domain.ErrGitHubUnavailable.WithCause(fmt.Errorf("read the repo's download: %w", err))
	}
	zr, err := gzip.NewReader(r)
	if err != nil {
		return 0, 0, nil, broken(err)
	}
	tr := tar.NewReader(zr)
	// A file that stops reading is the download breaking, as a header is.
	lim := pluginLimits
	lim.broken = broken
	files, total, links := 0, int64(0), []string(nil)
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return 0, 0, nil, fmt.Errorf("make the plugin's directory: %w", err)
	}
	for {
		h, nextErr := tr.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return 0, 0, nil, broken(nextErr)
		}
		_, rel, ok := strings.Cut(strings.TrimSuffix(h.Name, "/"), "/")
		if !ok || h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if sub != "" {
			if rel, ok = strings.CutPrefix(rel, sub+"/"); !ok {
				continue
			}
		}
		if !fs.ValidPath(rel) {
			return 0, 0, nil, domain.ErrPluginInvalid.WithReason(fmt.Sprintf("the repo holds a path outside its folder: %q", h.Name))
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err = os.MkdirAll(filepath.Join(dir, filepath.FromSlash(rel)), 0o700); err != nil {
				return 0, 0, nil, domain.ErrPluginInvalid.WithReason(fmt.Sprintf("%q is a folder inside a file", rel))
			}
		case tar.TypeReg:
			files++
			if files > domain.MaxPluginFiles {
				return 0, 0, nil, domain.ErrPluginTooLarge
			}
			n, writeErr := writeFile(tr, filepath.Join(dir, filepath.FromSlash(rel)), h.FileInfo().Mode(), rel,
				domain.MaxPluginBytes-total, lim)
			if writeErr != nil {
				return 0, 0, nil, writeErr
			}
			total += n
		case tar.TypeSymlink, tar.TypeLink:
			links = append(links, rel)
		default:
			// Devices, pipes and the like: a plugin has none.
		}
	}
	if files == 0 {
		where := "the repo"
		if sub != "" {
			where = sub
		}
		return 0, 0, nil, domain.ErrPluginInvalid.WithReason(where + " has no files")
	}
	return files, total, links, nil
}
