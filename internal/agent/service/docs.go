package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"uuid"

	"github.com/den-agent/den/skills"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
	"github.com/shopnexus/server/internal/provider/docsite"
)

// DocsSite reads the docs site's plain copy (docsite.Client).
type DocsSite interface {
	Index(ctx context.Context) (docsite.Index, error)
	Page(ctx context.Context, path string) ([]byte, error)
}

// docsWhen is the docs skill's line in the skill list.
const docsWhen = "Use when a staff member asks how the system works: deals, COD, shipping and carriers, reports, " +
	"sanctions, boosts, the console, the agent."

// docsDescription is the docs skill's description.
const docsDescription = "The system's docs as Markdown pages, how it works flow by flow, with an index of every page and its link."

// The language segments of a page's path on the docs site.
const (
	docsEnglish    = "/en/"
	docsVietnamese = "/vi/"
)

// SyncDocs writes the docs skill from the docs site's English pages, with
// an index that links each page, the Vietnamese one when there is one. A bundle of
// the same digest as the skill's changes nothing; a site that does not
// answer, or lists no page, leaves the skill as it was. The first one stays
// off when the Console assistant's list is full, and a version past the
// list of an agent with it on leaves the old one.
func (s *Agent) SyncDocs(ctx context.Context) error {
	index, err := s.d.Docs.Index(ctx)
	if err != nil {
		return fmt.Errorf("read the docs' index: %w", err)
	}
	dir, err := os.MkdirTemp("", "skill-docs-*")
	if err != nil {
		return fmt.Errorf("make the docs skill's directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	pages, err := s.writeDocs(ctx, index, dir)
	if err != nil {
		return err
	}
	if pages == 0 {
		return errors.New("the docs' index lists no English page")
	}
	var bundle bytes.Buffer
	digest, err := skills.Bundle(dir, &bundle)
	if err != nil {
		return fmt.Errorf("pack the docs skill: %w", err)
	}
	current, err := s.d.Skills.DocsDigest(ctx)
	if err != nil || current == digest {
		return err //nolint:wrapcheck // DocsDigest wraps its own; nil when the docs did not change
	}
	now := s.d.Now().UTC()
	size := int64(bundle.Len())
	// The row first, so a sweep spares the object until the skill names it.
	if err = s.d.Skills.KeepBundle(ctx, repository.SkillBundle{Digest: digest, SizeBytes: size, At: now}); err != nil {
		return fmt.Errorf("keep the docs skill's bundle: %w", err)
	}
	if err = s.d.Objects.Put(ctx, skillKey(digest), "application/zstd", &bundle, size); err != nil {
		return fmt.Errorf("store the docs skill's bundle: %w", err)
	}
	off, err := s.d.Skills.PutDocs(ctx, repository.Skill{
		ID: uuid.NewV7(), Name: domain.DocsSkill, Version: strings.TrimPrefix(digest, "sha256:")[:12],
		Description: docsDescription, When: docsWhen, Requires: []string{}, Digest: digest, SizeBytes: size,
		FileCount: pages + 1, Source: domain.SkillDocs, InstalledAt: now, UpdatedAt: now,
	}, current, domain.ConsoleAssistant, domain.MaxSkillList)
	switch {
	case errors.Is(err, repository.ErrStale):
		// Another run wrote the skill since it was read; the next run reads it.
		s.d.Log.InfoContext(ctx, "agent: the docs skill changed while it was written")
		return nil
	case errors.Is(err, repository.ErrFull):
		// The old version stays on; the next run tries again.
		s.d.Log.WarnContext(ctx, "agent: the docs skill's new version is past an agent's skill list; the old one stays",
			"digest", digest)
		return nil
	case err != nil:
		return fmt.Errorf("write the docs skill: %w", err)
	case off:
		s.d.Log.WarnContext(ctx, "agent: the docs skill is past the Console assistant's skill list, so it is off",
			"agent_id", domain.ConsoleAssistant)
		return nil
	default:
		return nil
	}
}

// writeDocs writes the docs skill into dir: its SKILL.md and each English
// page under pages/, and returns how many pages it wrote.
func (s *Agent) writeDocs(ctx context.Context, index docsite.Index, dir string) (int, error) {
	vietnamese := map[string]string{} // title by path
	for _, sec := range index.Sections {
		for _, p := range sec.Pages {
			if strings.Contains(p.Path, docsVietnamese) {
				vietnamese[p.Path] = p.Title
			}
		}
	}
	public := strings.TrimSuffix(s.d.DocsPublicURL, "/")
	var list strings.Builder
	pages, total := 0, 0
	for _, sec := range index.Sections {
		head := false
		for _, p := range sec.Pages {
			if !strings.Contains(p.Path, docsEnglish) {
				continue
			}
			file := docsFile(p.Path)
			if file == "" {
				continue
			}
			title, link := p.Title, public+p.Path
			if vi := strings.Replace(p.Path, docsEnglish, docsVietnamese, 1); vietnamese[vi] != "" {
				title, link = vietnamese[vi], public+vi
			}
			body, err := s.d.Docs.Page(ctx, p.Path)
			if err != nil {
				return 0, fmt.Errorf("read the docs' page %s: %w", p.Path, err)
			}
			if total += len(body); total > domain.MaxSkillBytes || pages >= domain.MaxSkillFiles-1 {
				return 0, errors.New("the docs are past a skill's size")
			}
			to := filepath.Join(dir, "pages", filepath.FromSlash(file))
			if err = os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
				return 0, fmt.Errorf("make a docs folder: %w", err)
			}
			if err = os.WriteFile(to, append([]byte("Link: "+link+"\n\n"), body...), 0o600); err != nil {
				return 0, fmt.Errorf("write a docs page: %w", err)
			}
			if !head {
				fmt.Fprintf(&list, "\n### %s\n\n", sec.Name)
				head = true
			}
			fmt.Fprintf(&list, "- [%s](%s) `%s`", title, link, file)
			if p.Description != "" {
				list.WriteString(": " + p.Description)
			}
			list.WriteString("\n")
			pages++
		}
	}
	md := docsSkillMD(index, list.String())
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(md), 0o600); err != nil {
		return 0, fmt.Errorf("write the docs SKILL.md: %w", err)
	}
	return pages, nil
}

// docsFile is the file of an English page's path: /en/agent/setup/ is
// agent/setup.md, and the language's home page index.md.
func docsFile(path string) string {
	_, rest, _ := strings.Cut(path, docsEnglish)
	rest = strings.Trim(rest, "/")
	if strings.Contains(rest, "..") {
		return ""
	}
	if rest == "" {
		rest = "index"
	}
	return rest + ".md"
}

// docsSkillMD is the docs skill's SKILL.md around the list of its pages.
func docsSkillMD(index docsite.Index, list string) string {
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	title := index.Title
	if title == "" {
		title = "The system's docs"
	}
	return `---
name: ` + domain.DocsSkill + `
description: ` + q(docsDescription) + `
metadata:
  when: ` + q(docsWhen) + `
---

# ` + title + `

` + index.Summary + `

Each page of the docs is a Markdown file under /skills/docs/pages, in English. Answer from them, not from memory:

1. Find the pages: ` + "`rg -il '<words>' /skills/docs/pages`" + `, in English words whatever the question's language, or pick them from the list below.
2. Read each page you need with ` + "`cat`" + `. Its first line is its link.
3. Answer in the staff member's language, and link every page you used with its title, as [Title](link), using the links given here and no other address.

If no page answers the question, say so.

## Pages
` + list
}
