package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"
	"uuid"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
	"github.com/shopnexus/server/internal/platform/apperr"
	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/authn"
	"github.com/shopnexus/server/internal/provider/github"
)

// GitHub reads public repos at a commit (github.Client), through the
// client that reaches only public addresses.
type GitHub interface {
	// Head is the commit of a repo's default branch.
	Head(ctx context.Context, repo string) (string, error)
	// File reads one file of a repo at a commit, at most limit bytes.
	File(ctx context.Context, repo, sha, path string, limit int64) ([]byte, error)
	// Tarball opens a repo's files at a commit as a gzipped tar.
	Tarball(ctx context.Context, repo, sha string) (io.ReadCloser, error)
}

// NewMarketplace is the AIPluginMarketplaceNew schema.
type NewMarketplace struct {
	Repo string `json:"repo"`
}

// MarketplaceView is the AIPluginMarketplace schema.
type MarketplaceView struct {
	ID          uuid.UUID  `json:"id"`
	Repo        string     `json:"repo"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Commit      string     `json:"commit"`
	Plugins     int        `json:"plugins"`
	AddedBy     uuid.UUID  `json:"added_by"`
	AddedAt     time.Time  `json:"added_at"`
	RefreshedBy *uuid.UUID `json:"refreshed_by,omitempty"`
	RefreshedAt time.Time  `json:"refreshed_at"`
}

// MarketplaceList is the AIPluginMarketplaceList schema.
type MarketplaceList struct {
	Items []MarketplaceView `json:"items"`
}

// PluginEntryView is the AIPluginEntry schema: a plugin a marketplace
// lists, and the one of its name installed.
type PluginEntryView struct {
	Name        string               `json:"name"`
	Description string               `json:"description"`
	Version     string               `json:"version,omitempty"`
	Author      string               `json:"author,omitempty"`
	Category    string               `json:"category,omitempty"`
	Homepage    string               `json:"homepage,omitempty"`
	Source      *domain.PluginSource `json:"source,omitempty"`
	Installable bool                 `json:"installable"`
	Why         string               `json:"why,omitempty"`
	Installed   *PluginInstalled     `json:"installed,omitempty"`
}

// PluginInstalled is the plugin of an entry's or a review's name, installed.
type PluginInstalled struct {
	ID      uuid.UUID `json:"id"`
	Version string    `json:"version"`
}

// PluginEntryList is the AIPluginEntryList schema.
type PluginEntryList struct {
	Items []PluginEntryView `json:"items"`
}

func marketplaceView(m repository.Marketplace) MarketplaceView {
	return MarketplaceView{
		ID: m.ID, Repo: m.Repo, Name: m.Name, Description: m.Description, Commit: m.SHA, Plugins: len(m.Entries),
		AddedBy: m.AddedBy, AddedAt: m.AddedAt, RefreshedBy: m.RefreshedBy, RefreshedAt: m.RefreshedAt,
	}
}

// Marketplaces lists the plugin marketplaces by repo.
//
// UC-MOD-12.
func (s *Agent) Marketplaces(ctx context.Context) (MarketplaceList, error) {
	rows, err := s.d.Plugins.Marketplaces(ctx)
	if err != nil {
		return MarketplaceList{}, fmt.Errorf("list the marketplaces: %w", err)
	}
	out := MarketplaceList{Items: make([]MarketplaceView, 0, len(rows))}
	for i := range rows {
		out.Items = append(out.Items, marketplaceView(rows[i]))
	}
	return out, nil
}

func (s *Agent) marketplaceOf(ctx context.Context, id uuid.UUID) (repository.Marketplace, error) {
	m, err := s.d.Plugins.Marketplace(ctx, id)
	if errors.Is(err, repository.ErrNotFound) {
		return repository.Marketplace{}, domain.ErrMarketplaceNotFound
	}
	if err != nil {
		return repository.Marketplace{}, fmt.Errorf("read the marketplace: %w", err)
	}
	return m, nil
}

// AddMarketplace adds a GitHub repo's marketplace, read at its default
// branch's commit now.
//
// UC-MOD-12.
func (s *Agent) AddMarketplace(ctx context.Context, caller authn.ConsoleMember, in NewMarketplace) (MarketplaceView, error) {
	repo := domain.RepoName(in.Repo)
	if repo == "" {
		return MarketplaceView{}, domain.ErrMarketplaceInvalid.WithField("repo", apperr.Invalid,
			"want a GitHub repo as owner/name or its https://github.com/ address")
	}
	sha, read, err := s.readMarketplace(ctx, repo)
	if err != nil {
		return MarketplaceView{}, err
	}
	now := s.d.Now().UTC().Truncate(time.Microsecond)
	m := repository.Marketplace{
		ID: uuid.NewV7(), Repo: repo, Name: read.Name, Description: read.Description, SHA: sha, Entries: read.Entries,
		AddedBy: caller.MemberID, AddedAt: now, RefreshedAt: now, WriteID: uuid.NewV7(),
	}
	err = s.d.Plugins.AddMarketplace(ctx, m, audit.Entry{
		Actor: audit.ByMember(caller), Action: audit.AIMarketplaceAdd, Target: audit.AIMarketplace(m.ID),
		Details: map[string]any{"repo": repo, "commit": sha, "plugins": len(m.Entries)}, At: now,
	})
	if errors.Is(err, repository.ErrTaken) {
		return MarketplaceView{}, domain.ErrMarketplaceTaken
	}
	if err != nil {
		return MarketplaceView{}, fmt.Errorf("add the marketplace: %w", err)
	}
	return marketplaceView(m), nil
}

// RefreshMarketplace reads a marketplace again at its default branch's
// commit now.
//
// UC-MOD-12.
func (s *Agent) RefreshMarketplace(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) (MarketplaceView, error) {
	m, err := s.marketplaceOf(ctx, id)
	if err != nil {
		return MarketplaceView{}, err
	}
	sha, read, err := s.readMarketplace(ctx, m.Repo)
	if err != nil {
		return MarketplaceView{}, err
	}
	now, prev, by := s.d.Now().UTC().Truncate(time.Microsecond), m.WriteID, caller.MemberID
	m.Name, m.Description, m.SHA, m.Entries = read.Name, read.Description, sha, read.Entries
	m.RefreshedBy, m.RefreshedAt, m.WriteID = &by, now, uuid.NewV7()
	err = s.d.Plugins.SaveMarketplace(ctx, m, prev, audit.Entry{
		Actor: audit.ByMember(caller), Action: audit.AIMarketplaceRefresh, Target: audit.AIMarketplace(m.ID),
		Details: map[string]any{"repo": m.Repo, "commit": sha, "plugins": len(m.Entries)}, At: now,
	})
	if errors.Is(err, repository.ErrConflict) {
		return MarketplaceView{}, apperr.ErrTryAgain
	}
	if err != nil {
		return MarketplaceView{}, fmt.Errorf("save the marketplace: %w", err)
	}
	return marketplaceView(m), nil
}

// RemoveMarketplace removes a marketplace; the plugins installed from it
// stay.
//
// UC-MOD-12.
func (s *Agent) RemoveMarketplace(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) error {
	now := s.d.Now().UTC()
	err := s.d.Plugins.RemoveMarketplace(ctx, id, func(m repository.Marketplace) audit.Entry {
		return audit.Entry{
			Actor: audit.ByMember(caller), Action: audit.AIMarketplaceRemove, Target: audit.AIMarketplace(m.ID),
			Details: map[string]any{"repo": m.Repo}, At: now,
		}
	})
	if errors.Is(err, repository.ErrNotFound) {
		return domain.ErrMarketplaceNotFound
	}
	if err != nil {
		return fmt.Errorf("remove the marketplace: %w", err)
	}
	return nil
}

// MarketplacePlugins lists the plugins a marketplace lists, in its order,
// each with the one of its name installed.
//
// UC-MOD-12.
func (s *Agent) MarketplacePlugins(ctx context.Context, id uuid.UUID) (PluginEntryList, error) {
	m, err := s.marketplaceOf(ctx, id)
	if err != nil {
		return PluginEntryList{}, err
	}
	installed, err := s.d.Plugins.Plugins(ctx)
	if err != nil {
		return PluginEntryList{}, fmt.Errorf("list the plugins: %w", err)
	}
	out := PluginEntryList{Items: make([]PluginEntryView, 0, len(m.Entries))}
	for i := range m.Entries {
		e := &m.Entries[i]
		out.Items = append(out.Items, PluginEntryView{
			Name: e.Name, Description: e.Description, Version: e.Version, Author: e.Author, Category: e.Category,
			Homepage: e.Homepage, Source: e.Source, Installable: e.Source != nil, Why: e.Why,
			Installed: installedAs(installed, e.Name),
		})
	}
	return out, nil
}

// installedAs is the plugin named name in rows, or nil.
func installedAs(rows []repository.Plugin, name string) *PluginInstalled {
	for i := range rows {
		if rows[i].Name == name {
			return &PluginInstalled{ID: rows[i].ID, Version: rows[i].Version}
		}
	}
	return nil
}

var commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// readMarketplace reads repo's marketplace at its default branch's
// commit, within domain.GitHubReadFor.
func (s *Agent) readMarketplace(ctx context.Context, repo string) (string, domain.Marketplace, error) {
	ctx, cancel := context.WithTimeout(ctx, domain.GitHubReadFor)
	defer cancel()
	sha, err := s.d.GitHub.Head(ctx, repo)
	if err != nil {
		return "", domain.Marketplace{}, githubErr(err, "GitHub has no public repo "+repo)
	}
	if !commitPattern.MatchString(sha) {
		return "", domain.Marketplace{}, domain.ErrGitHubUnavailable.WithCause(fmt.Errorf("github: commit %q of %s", sha, repo))
	}
	data, err := s.d.GitHub.File(ctx, repo, sha, domain.MarketplaceFile, domain.MaxMarketplaceBytes)
	if err != nil {
		return "", domain.Marketplace{}, githubErr(err, "the repo has no "+domain.MarketplaceFile)
	}
	m, err := domain.ParseMarketplace(data, repo, sha)
	if err != nil {
		return "", domain.Marketplace{}, err
	}
	return sha, m, nil
}

// githubErr is a GitHub read's error as the client is told it: missing
// says what a not found means.
func githubErr(err error, missing string) error {
	switch {
	case errors.Is(err, github.ErrNotFound):
		return domain.ErrMarketplaceInvalid.WithReason(missing)
	case errors.Is(err, github.ErrTooLarge):
		return domain.ErrMarketplaceInvalid.WithReason(fmt.Sprintf("%s is over %d MB", domain.MarketplaceFile,
			domain.MaxMarketplaceBytes>>20))
	default:
		return domain.ErrGitHubUnavailable.WithCause(err)
	}
}
