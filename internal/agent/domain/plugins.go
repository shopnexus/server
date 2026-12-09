package domain

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/shopnexus/server/internal/platform/apperr"
)

const (
	// MaxPluginUploadBytes is the largest zip an admin uploads as a plugin.
	MaxPluginUploadBytes = 20 << 20
	// MaxPluginBytes and MaxPluginFiles cap a plugin's files, unpacked.
	MaxPluginBytes = 50 << 20
	MaxPluginFiles = 5000
	// MaxRepoDownload caps a repo's tarball, of which a plugin is a part.
	MaxRepoDownload = 200 << 20
	// MaxMarketplaceBytes caps a marketplace.json, and MaxMarketplaceEntries
	// the plugins it lists.
	MaxMarketplaceBytes   = 5 << 20
	MaxMarketplaceEntries = 2000
	// MaxPluginHosts is how many hosts a plugin's turns reach without asking.
	MaxPluginHosts = MaxEgressHosts
	// MaxSettingValue is the longest value of a plugin's setting.
	MaxSettingValue = 1000
	// PluginReviewKeptFor is how long a review waits to be installed.
	PluginReviewKeptFor = 24 * time.Hour
	// GitHubReadFor bounds a read of a repo's commit or one of its files;
	// GitHubFetchFor the download of its files.
	GitHubReadFor  = 20 * time.Second
	GitHubFetchFor = 2 * time.Minute
)

// MarketplaceFile is where a marketplace repo lists its plugins.
const MarketplaceFile = ".claude-plugin/marketplace.json"

// OptionPrefix starts the variable a sensitive setting's secret is, as
// Claude Code names a plugin's options to its programs.
const OptionPrefix = "CLAUDE_PLUGIN_OPTION_"

var (
	repoPattern   = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	shaPattern    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	pluginPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
)

// PluginSource is where a plugin's files are: a directory of a GitHub repo
// at a commit, "" for its root.
type PluginSource struct {
	Repo string `json:"repo"`
	Path string `json:"path"`
	SHA  string `json:"sha"`
}

// PluginEntry is one plugin a marketplace lists. Source is nil when it
// cannot be installed, and Why says why. Manifest is the plugin's
// manifest as the entry gives it, for an entry that is the whole of it
// (strict false).
type PluginEntry struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Version     string          `json:"version"`
	Author      string          `json:"author"`
	Category    string          `json:"category"`
	Homepage    string          `json:"homepage"`
	Source      *PluginSource   `json:"source"`
	Why         string          `json:"why"`
	Manifest    json.RawMessage `json:"manifest,omitempty"`
}

// Marketplace is a marketplace.json as read.
type Marketplace struct {
	Name        string
	Description string
	Entries     []PluginEntry
}

// RepoName is a GitHub repo's owner/name in lowercase, from owner/name,
// github.com/owner/name or its https:// URL; "" when it is none of those.
func RepoName(s string) string {
	s = strings.TrimSpace(s)
	if rest, ok := strings.CutPrefix(strings.ToLower(s), "github.com/"); ok {
		s = rest
	}
	if u, err := url.Parse(s); err == nil && u.Scheme != "" {
		if u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") || u.User != nil {
			return ""
		}
		s = strings.Trim(u.Path, "/")
	}
	s = strings.TrimSuffix(s, ".git")
	if !repoPattern.MatchString(s) || strings.HasPrefix(s, ".") || strings.Contains(s, "/.") {
		return ""
	}
	return strings.ToLower(s)
}

// ValidPluginName says whether name may be a plugin's, its skills' group.
func ValidPluginName(name string) bool { return pluginPattern.MatchString(name) && len(name) <= 64 }

// rawMarketplace is marketplace.json, as Claude Code reads it.
type rawMarketplace struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Metadata    struct {
		Description string `json:"description"`
		PluginRoot  string `json:"pluginRoot"` //nolint:tagliatelle // Claude Code's name
	} `json:"metadata"`
	Plugins []json.RawMessage `json:"plugins"`
}

type rawEntry struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Version     string          `json:"version"`
	Author      json.RawMessage `json:"author"`
	Category    string          `json:"category"`
	Homepage    string          `json:"homepage"`
	Source      json.RawMessage `json:"source"`
	Strict      *bool           `json:"strict"`
}

// manifestKeys are the fields of an entry that make a plugin's manifest
// when the entry is the whole of it.
var manifestKeys = []string{
	"name", "version", "description", "skills", "commands", "agents", "hooks", "mcpServers", "lspServers",
	"outputStyles", "userConfig",
}

// ParseMarketplace reads the marketplace.json of repo at sha: each entry
// with its source as a directory of a GitHub repo at a pinned commit, or
// why it has none.
func ParseMarketplace(data []byte, repo, sha string) (Marketplace, error) {
	var raw rawMarketplace
	if err := json.Unmarshal(data, &raw); err != nil {
		return Marketplace{}, ErrMarketplaceInvalid.WithReason(MarketplaceFile + " is not JSON: " + err.Error())
	}
	if len(raw.Plugins) > MaxMarketplaceEntries {
		return Marketplace{}, ErrMarketplaceInvalid.WithReason(fmt.Sprintf("it lists over %d plugins", MaxMarketplaceEntries))
	}
	out := Marketplace{Name: raw.Name, Description: raw.Description, Entries: make([]PluginEntry, 0, len(raw.Plugins))}
	if out.Description == "" {
		out.Description = raw.Metadata.Description
	}
	for i, p := range raw.Plugins {
		var e rawEntry
		if err := json.Unmarshal(p, &e); err != nil {
			return Marketplace{}, ErrMarketplaceInvalid.WithReason(fmt.Sprintf("plugin %d: %v", i, err))
		}
		entry := PluginEntry{
			Name: e.Name, Description: e.Description, Version: e.Version, Author: authorName(e.Author), Category: e.Category,
			Homepage: e.Homepage,
		}
		src, why := NormalizeSource(e.Source, repo, sha, raw.Metadata.PluginRoot)
		if why == "" && !ValidPluginName(e.Name) {
			why = fmt.Sprintf("its name %q is not lowercase letters, digits and single hyphens", e.Name)
		}
		if why == "" {
			entry.Source = &src
		}
		entry.Why = why
		if e.Strict != nil && !*e.Strict {
			entry.Manifest = manifestOf(p)
		}
		out.Entries = append(out.Entries, entry)
	}
	return out, nil
}

// authorName is an entry's author: a name, or an object with one.
func authorName(raw json.RawMessage) string {
	var name string
	if json.Unmarshal(raw, &name) == nil {
		return name
	}
	var v struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(raw, &v)
	return v.Name
}

// manifestOf is the fields of an entry that a manifest has.
func manifestOf(entry json.RawMessage) json.RawMessage {
	var all map[string]json.RawMessage
	if json.Unmarshal(entry, &all) != nil {
		return nil
	}
	kept := map[string]json.RawMessage{}
	for _, k := range manifestKeys {
		if v, ok := all[k]; ok {
			kept[k] = v
		}
	}
	b, _ := json.Marshal(kept)
	return b
}

// NormalizeSource is where an entry's source puts the plugin: a "./path"
// in the marketplace's repo at its commit (under root, the marketplace's
// pluginRoot), or a GitHub repo pinned to a commit, with a directory for
// git-subdir. It says why when it is none of those.
func NormalizeSource(raw json.RawMessage, repo, sha, root string) (src PluginSource, why string) {
	var rel string
	if json.Unmarshal(raw, &rel) == nil {
		p, ok := cleanPath(path.Join(strings.TrimPrefix(root, "./"), rel))
		if !ok {
			return PluginSource{}, fmt.Sprintf("its path %q leaves the marketplace's repo", rel)
		}
		return PluginSource{Repo: repo, Path: p, SHA: sha}, ""
	}
	var s struct {
		Source string `json:"source"`
		URL    string `json:"url"`
		Repo   string `json:"repo"`
		Path   string `json:"path"`
		SHA    string `json:"sha"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return PluginSource{}, "its source is neither a path nor an object"
	}
	var at, dir string
	switch s.Source {
	case "url":
		at = s.URL
	case "git-subdir":
		at, dir = s.URL, s.Path
	case "github":
		at = s.Repo
	default:
		return PluginSource{}, fmt.Sprintf("its source %q is not a GitHub repo", s.Source)
	}
	name := RepoName(at)
	switch {
	case name == "":
		return PluginSource{}, fmt.Sprintf("%q is not a repo on github.com", at)
	case s.SHA == "":
		return PluginSource{}, "it pins no commit (sha)"
	case !shaPattern.MatchString(s.SHA):
		return PluginSource{}, fmt.Sprintf("its sha %q is not a full commit", s.SHA)
	}
	p, ok := cleanPath(dir)
	if !ok {
		return PluginSource{}, fmt.Sprintf("its path %q leaves the repo", dir)
	}
	return PluginSource{Repo: name, Path: p, SHA: s.SHA}, ""
}

// cleanPath is p in a repo, "" for its root; false when it leaves it.
func cleanPath(p string) (string, bool) {
	p = path.Clean(strings.TrimPrefix(strings.TrimSpace(p), "./"))
	if p == "." || p == "" {
		return "", true
	}
	return p, fs.ValidPath(p)
}

// PluginSecretName says whether name may be a plugin's secret: one a turn
// takes (CheckSecret), starting with a letter.
func PluginSecretName(name string) bool {
	return name != "" && name[0] >= 'A' && name[0] <= 'Z' && CheckSecret(name, "12345678") == nil
}

// OptionSecret is the secret a sensitive setting's value is: the key in
// capitals, others as _, after OptionPrefix.
func OptionSecret(key string) string {
	var b strings.Builder
	b.WriteString(OptionPrefix)
	for _, r := range strings.ToUpper(key) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// CleanHosts is hosts in lowercase without repeats, each a host the
// runtime takes, at most MaxPluginHosts; ok false when one is not.
func CleanHosts(hosts []string) ([]string, bool) {
	out := []string{}
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if !egressHostPattern.MatchString(h) {
			return nil, false
		}
		if !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out, len(out) <= MaxPluginHosts
}

// ContextName says whether name may be a context's in a turn: one line of
// at most 64 bytes, without " < >.
func ContextName(name string) bool {
	return name != "" && len(name) <= 64 && !strings.ContainsAny(name, "\"\n<>")
}

var (
	ErrMarketplaceNotFound = apperr.New(apperr.KindNotFound, "ai_marketplace_not_found", "no such marketplace")
	ErrMarketplaceTaken    = apperr.New(apperr.KindConflict, "ai_marketplace_taken", "the repo is a marketplace already")
	ErrMarketplaceInvalid  = apperr.New(apperr.KindInvalid, "ai_marketplace_invalid",
		"the repo has no marketplace that can be read")
	ErrPluginEntryNotFound = apperr.New(apperr.KindNotFound, "ai_plugin_entry_not_found",
		"the marketplace lists no plugin of that name")
	// ErrPluginNotInstallable is an entry with no source the server reads.
	ErrPluginNotInstallable = apperr.New(apperr.KindInvalid, "ai_plugin_not_installable", "the plugin cannot be installed")
	ErrPluginReviewNotFound = apperr.New(apperr.KindNotFound, "ai_plugin_review_not_found",
		"no such review: it was installed, discarded or is over 24 hours old")
	ErrPluginNotFound = apperr.New(apperr.KindNotFound, "ai_plugin_not_found", "no such plugin")
	ErrPluginInvalid  = apperr.New(apperr.KindInvalid, "ai_plugin_invalid", "the files are no plugin")
	ErrPluginTooLarge = apperr.New(apperr.KindTooLarge, "ai_plugin_too_large",
		"a plugin upload is at most 20 MB, a repo 200 MB, and a plugin 50 MB or 5000 files unpacked")
	// ErrPluginNameTaken is a plugin whose name a skill has: a turn holds
	// both in one place.
	ErrPluginNameTaken = apperr.New(apperr.KindConflict, "ai_plugin_name_taken",
		"a skill has the plugin's name; remove it first")
	// ErrSkillNamePlugin refuses a skill whose name a plugin has.
	ErrSkillNamePlugin = apperr.New(apperr.KindConflict, "ai_plugin_name_taken",
		"a plugin has the skill's name; remove it first")
	ErrPluginConnectorTaken = apperr.New(apperr.KindConflict, "ai_plugin_connector_taken",
		"another connector has the command one of the plugin's servers makes")
	// ErrPluginContextFull is an agent whose plugins' accepted context
	// would pass a turn's.
	ErrPluginContextFull = apperr.New(apperr.KindInvalid, "ai_plugin_context_full",
		"the agent's plugins' accepted context would pass a turn's; accept less or turn a plugin off")
	ErrGitHubUnavailable = apperr.New(apperr.KindUnavailable, "ai_github_unavailable",
		"GitHub could not be reached or did not answer in time; try again later")
	ErrPluginChoices = apperr.New(apperr.KindInvalid, "ai_plugin_install_invalid", "the plugin's settings are refused")
	// ErrConnectorPluginOwned refuses a change of a plugin's connector
	// beyond its tools: the plugin's settings own it.
	ErrConnectorPluginOwned = apperr.New(apperr.KindConflict, "ai_connector_plugin_owned",
		"a plugin owns the connector: change the plugin, or turn its tools on or off")
)
