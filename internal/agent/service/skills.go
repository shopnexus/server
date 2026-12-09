package service

import (
	"archive/zip"
	"bytes"
	"context"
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
	"unicode/utf8"
	"uuid"

	"github.com/den-agent/den/api"
	"github.com/den-agent/den/client"
	"github.com/den-agent/den/skills"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/authn"
)

// SkillRef is the AgentSkillRef schema: a skill as a member chooses it.
type SkillRef struct {
	Name string `json:"name"`
	When string `json:"when"`
}

// SkillView is the AISkill schema.
type SkillView struct {
	ID           uuid.UUID               `json:"id"`
	Name         string                  `json:"name"`
	Version      string                  `json:"version"`
	Description  string                  `json:"description"`
	When         string                  `json:"when"`
	Requires     []string                `json:"requires"`
	Source       domain.SkillSource      `json:"source"`
	Digest       string                  `json:"digest"`
	SizeBytes    int64                   `json:"size_bytes"`
	FileCount    int                     `json:"file_count"`
	CatalogBytes int                     `json:"catalog_bytes"`
	Agents       []repository.SkillAgent `json:"agents"`
	InstalledBy  *uuid.UUID              `json:"installed_by,omitempty"`
	InstalledAt  time.Time               `json:"installed_at"`
	UpdatedAt    time.Time               `json:"updated_at"`
}

// SkillList is the AISkillList schema.
type SkillList struct {
	Items           []SkillView `json:"items"`
	CatalogMaxBytes int         `json:"catalog_max_bytes"`
}

// SkillUploadView is the AISkillUpload schema.
type SkillUploadView struct {
	ID           uuid.UUID              `json:"id"`
	Name         string                 `json:"name"`
	Version      string                 `json:"version"`
	Description  string                 `json:"description"`
	When         string                 `json:"when"`
	Requires     []string               `json:"requires"`
	SkillMD      string                 `json:"skill_md"`
	Files        []repository.SkillFile `json:"files"`
	SizeBytes    int64                  `json:"size_bytes"`
	Digest       string                 `json:"digest"`
	CatalogBytes int                    `json:"catalog_bytes"`
	Replaces     *SkillReplaced         `json:"replaces,omitempty"`
	UploadedAt   time.Time              `json:"uploaded_at"`
}

// SkillReplaced is the installed skill an upload would replace.
type SkillReplaced struct {
	ID      uuid.UUID `json:"id"`
	Version string    `json:"version"`
}

// skillKey is the object key of a skill's bundle.
func skillKey(digest string) string {
	return "agent/skills/" + strings.TrimPrefix(digest, "sha256:") + ".tar.zst"
}

func catalogBytes(name, when string) int {
	return skills.CatalogBytes(api.Skill{Name: name, When: when})
}

func skillView(x repository.Skill) SkillView {
	return SkillView{
		ID: x.ID, Name: x.Name, Version: x.Version, Description: x.Description, When: x.When, Requires: nonNil(x.Requires),
		Source: x.Source, Digest: x.Digest, SizeBytes: x.SizeBytes, FileCount: x.FileCount,
		CatalogBytes: catalogBytes(x.Name, x.When), Agents: nonNil(x.Agents), InstalledBy: x.InstalledBy,
		InstalledAt: x.InstalledAt, UpdatedAt: x.UpdatedAt,
	}
}

func skillRefs(refs []api.Skill) []SkillRef {
	out := make([]SkillRef, 0, len(refs))
	for _, r := range refs {
		out = append(out, SkillRef{Name: r.Name, When: r.When})
	}
	return out
}

// Skills lists the org's skills by name, each with the agents it is on for.
func (s *Agent) Skills(ctx context.Context) (SkillList, error) {
	rows, err := s.d.Skills.Skills(ctx)
	if err != nil {
		return SkillList{}, fmt.Errorf("list the skills: %w", err)
	}
	out := SkillList{Items: make([]SkillView, 0, len(rows)), CatalogMaxBytes: domain.MaxSkillList}
	for i := range rows {
		out.Items = append(out.Items, skillView(rows[i]))
	}
	return out, nil
}

// UploadSkill reads a skill from file, a zip of its folder or one
// SKILL.md, packs it as den does, keeps the bundle in the object store and
// the skill for review. Nothing is on until an admin installs it.
func (s *Agent) UploadSkill(ctx context.Context, caller authn.ConsoleMember, file string, body io.Reader) (SkillUploadView, error) {
	data, err := io.ReadAll(io.LimitReader(body, domain.MaxSkillUploadBytes+1))
	if err != nil {
		return SkillUploadView{}, fmt.Errorf("read the upload: %w", err)
	}
	if len(data) > domain.MaxSkillUploadBytes {
		return SkillUploadView{}, domain.ErrSkillTooLarge
	}
	dir, err := os.MkdirTemp("", "skill-upload-*")
	if err != nil {
		return SkillUploadView{}, fmt.Errorf("make the upload's directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	root, err := unpackSkill(file, data, dir)
	if err != nil {
		return SkillUploadView{}, err
	}
	sk, err := skills.Read(root)
	if err != nil {
		return SkillUploadView{}, domain.ErrSkillInvalid.WithReason(err.Error())
	}
	if sk.Name == domain.DocsSkill {
		return SkillUploadView{}, domain.ErrSkillNameBuiltIn
	}
	// den checks metadata.when only; without it, the description is the when.
	if utf8.RuneCountInString(sk.When()) > skills.MaxWhen {
		return SkillUploadView{}, domain.ErrSkillInvalid.WithReason(fmt.Sprintf(
			"the description is over %d characters: add a metadata.when of at most %d that says when to use the skill",
			skills.MaxWhen, skills.MaxWhen))
	}
	var bundle bytes.Buffer
	digest, err := skills.Bundle(root, &bundle)
	if err != nil {
		return SkillUploadView{}, domain.ErrSkillInvalid.WithReason(err.Error())
	}
	md, err := os.ReadFile(filepath.Join(root, "SKILL.md"))
	if err != nil {
		return SkillUploadView{}, fmt.Errorf("read the SKILL.md: %w", err)
	}
	files, err := skillFiles(root)
	if err != nil {
		return SkillUploadView{}, err
	}
	now := s.d.Now().UTC()
	size := int64(bundle.Len())
	// The row first, so a sweep spares the object while the upload is kept.
	if err = s.d.Skills.KeepBundle(ctx, repository.SkillBundle{Digest: digest, SizeBytes: size, At: now}); err != nil {
		return SkillUploadView{}, fmt.Errorf("keep the skill's bundle: %w", err)
	}
	if err = s.d.Objects.Put(ctx, skillKey(digest), "application/zstd", &bundle, size); err != nil {
		return SkillUploadView{}, domain.ErrUnavailable.WithCause(fmt.Errorf("store the skill's bundle: %w", err))
	}
	u := repository.SkillUpload{
		ID: uuid.NewV7(), Name: sk.Name, Version: sk.Metadata["version"], Description: sk.Description, When: sk.When(),
		Requires: nonNil(sk.Requires()), Digest: digest, SizeBytes: size, SkillMD: string(md), Files: files,
		UploadedBy: caller.MemberID, UploadedAt: now,
	}
	if err = s.d.Skills.KeepUpload(ctx, u); err != nil {
		return SkillUploadView{}, fmt.Errorf("keep the upload: %w", err)
	}
	return s.uploadView(ctx, u)
}

func (s *Agent) uploadView(ctx context.Context, u repository.SkillUpload) (SkillUploadView, error) {
	out := SkillUploadView{
		ID: u.ID, Name: u.Name, Version: u.Version, Description: u.Description, When: u.When, Requires: nonNil(u.Requires),
		SkillMD: u.SkillMD, Files: nonNil(u.Files), SizeBytes: u.SizeBytes, Digest: u.Digest,
		CatalogBytes: catalogBytes(u.Name, u.When), UploadedAt: u.UploadedAt,
	}
	rows, err := s.d.Skills.Skills(ctx)
	if err != nil {
		return SkillUploadView{}, fmt.Errorf("list the skills: %w", err)
	}
	if i := slices.IndexFunc(rows, func(x repository.Skill) bool { return x.Name == u.Name }); i >= 0 {
		out.Replaces = &SkillReplaced{ID: rows[i].ID, Version: rows[i].Version}
	}
	return out, nil
}

// unpackSkill writes an upload into dir, a zip unpacked or the one file as
// SKILL.md, and returns the directory that holds the SKILL.md: dir, or a
// zip's one top folder.
func unpackSkill(file string, data []byte, dir string) (string, error) {
	if !strings.EqualFold(path.Ext(file), ".zip") {
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), data, 0o600); err != nil {
			return "", fmt.Errorf("write the SKILL.md: %w", err)
		}
		return dir, nil
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", domain.ErrSkillInvalid.WithReason("the file is no zip: " + err.Error())
	}
	var total int64
	count := 0
	for _, f := range zr.File {
		name := path.Clean(strings.ReplaceAll(f.Name, `\`, "/"))
		if f.FileInfo().IsDir() || strings.HasPrefix(name, "__MACOSX/") || path.Base(name) == ".DS_Store" {
			continue
		}
		if !fs.ValidPath(name) {
			return "", domain.ErrSkillInvalid.WithReason(fmt.Sprintf("the zip holds a path outside its folder: %q", f.Name))
		}
		if !f.Mode().IsRegular() {
			return "", domain.ErrSkillInvalid.WithReason(fmt.Sprintf("the zip holds a link or a special file: %q", f.Name))
		}
		count++
		if count > domain.MaxSkillFiles {
			return "", domain.ErrSkillTooLarge
		}
		n, unzipErr := unzipFile(f, filepath.Join(dir, filepath.FromSlash(name)), domain.MaxSkillBytes-total)
		if unzipErr != nil {
			return "", unzipErr
		}
		total += n
	}
	if _, err = os.Stat(filepath.Join(dir, "SKILL.md")); err == nil {
		return dir, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("read the unpacked zip: %w", err)
	}
	if len(entries) == 1 && entries[0].IsDir() {
		return filepath.Join(dir, entries[0].Name()), nil
	}
	return "", domain.ErrSkillInvalid.WithReason("the zip has no SKILL.md at its top or in its one folder")
}

// unzipFile writes one zip entry to to, refusing it past room bytes.
func unzipFile(f *zip.File, to string, room int64) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return 0, domain.ErrSkillInvalid.WithReason(fmt.Sprintf("the zip holds %q inside a path that is a file", f.Name))
	}
	r, err := f.Open()
	if err != nil {
		return 0, domain.ErrSkillInvalid.WithReason(fmt.Sprintf("the zip's %q does not read: %v", f.Name, err))
	}
	defer func() { _ = r.Close() }()
	w, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, domain.ErrSkillInvalid.WithReason(fmt.Sprintf("the zip holds %q twice, or as a file and a folder", f.Name))
	}
	n, err := io.Copy(w, io.LimitReader(r, room+1))
	if closeErr := w.Close(); err == nil {
		err = closeErr
	}
	switch {
	case n > room:
		return 0, domain.ErrSkillTooLarge
	case err != nil:
		return 0, domain.ErrSkillInvalid.WithReason(fmt.Sprintf("the zip's %q does not read: %v", f.Name, err))
	}
	return n, nil
}

// skillFiles lists a skill's files by path.
func skillFiles(root string) ([]repository.SkillFile, error) {
	var out []repository.SkillFile
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return fmt.Errorf("stat %s: %w", p, err)
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return fmt.Errorf("the path of %s: %w", p, err)
		}
		out = append(out, repository.SkillFile{Path: filepath.ToSlash(rel), SizeBytes: info.Size()})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list the skill's files: %w", err)
	}
	return out, nil
}

// DiscardSkillUpload deletes an upload not installed.
func (s *Agent) DiscardSkillUpload(ctx context.Context, _ authn.ConsoleMember, id uuid.UUID) error {
	if err := s.d.Skills.DeleteUpload(ctx, id); errors.Is(err, repository.ErrNotFound) {
		return domain.ErrSkillUploadNotFound
	} else if err != nil {
		return fmt.Errorf("discard the upload: %w", err)
	}
	return nil
}

// InstallSkill installs an upload for the org: a new skill, on for no
// agent, or the next version of the one of its name, on for its agents
// while each agent's skill list still fits.
func (s *Agent) InstallSkill(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) (SkillView, error) {
	u, err := s.d.Skills.Upload(ctx, id)
	if errors.Is(err, repository.ErrNotFound) {
		return SkillView{}, domain.ErrSkillUploadNotFound
	}
	if err != nil {
		return SkillView{}, fmt.Errorf("read the upload: %w", err)
	}
	now := s.d.Now().UTC()
	skill, err := s.d.Skills.Install(ctx, id, uuid.NewV7(), caller.MemberID, now, domain.MaxSkillList, audit.Entry{
		Actor: audit.ByMember(caller), Action: audit.AISkillInstall, Target: audit.AISkill(u.Name),
		Details: map[string]any{"name": u.Name, "version": u.Version, "digest": u.Digest}, At: now,
	})
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return SkillView{}, domain.ErrSkillUploadNotFound
	case errors.Is(err, repository.ErrBuiltIn):
		return SkillView{}, domain.ErrSkillNameBuiltIn
	case errors.Is(err, repository.ErrFull):
		return SkillView{}, domain.ErrSkillListFull
	case err != nil:
		return SkillView{}, fmt.Errorf("install the skill: %w", err)
	}
	return s.skillOf(ctx, skill)
}

func (s *Agent) skillOf(ctx context.Context, id uuid.UUID) (SkillView, error) {
	x, err := s.d.Skills.Skill(ctx, id)
	if errors.Is(err, repository.ErrNotFound) {
		return SkillView{}, domain.ErrSkillNotFound
	}
	if err != nil {
		return SkillView{}, fmt.Errorf("read the skill: %w", err)
	}
	return skillView(x), nil
}

// RemoveSkill removes an uploaded skill from the org and its agents; its
// conversations lose it from their next turn.
func (s *Agent) RemoveSkill(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) error {
	now := s.d.Now().UTC()
	err := s.d.Skills.RemoveSkill(ctx, id, func(x repository.Skill) audit.Entry {
		return audit.Entry{
			Actor: audit.ByMember(caller), Action: audit.AISkillRemove, Target: audit.AISkill(x.Name),
			Details: map[string]any{"name": x.Name, "version": x.Version}, At: now,
		}
	})
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return domain.ErrSkillNotFound
	case errors.Is(err, repository.ErrBuiltIn):
		return domain.ErrSkillBuiltIn
	case err != nil:
		return fmt.Errorf("remove the skill: %w", err)
	}
	return nil
}

// SetAgentSkill turns a skill on or off for a console agent: on from the
// agent's first turn in a conversation, off from its next turn anywhere.
func (s *Agent) SetAgentSkill(ctx context.Context, caller authn.ConsoleMember, skill, agent uuid.UUID, on bool) (SkillView, error) {
	x, err := s.d.Skills.Skill(ctx, skill)
	if errors.Is(err, repository.ErrNotFound) {
		return SkillView{}, domain.ErrSkillNotFound
	}
	if err != nil {
		return SkillView{}, fmt.Errorf("read the skill: %w", err)
	}
	a, err := s.d.Settings.Agent(ctx, agent)
	if errors.Is(err, repository.ErrNotFound) || (err == nil && a.Kind != domain.AgentConsole) {
		return SkillView{}, domain.ErrAgentNotFound
	}
	if err != nil {
		return SkillView{}, fmt.Errorf("read the agent: %w", err)
	}
	now := s.d.Now().UTC()
	action := audit.AISkillDisable
	if on {
		action = audit.AISkillEnable
	}
	_, err = s.d.Skills.SetAgentSkill(ctx, agent, skill, on, domain.MaxSkillList, audit.Entry{
		Actor: audit.ByMember(caller), Action: action, Target: audit.AISkill(x.Name),
		Details: map[string]any{"name": x.Name, "agent_id": agent, "agent_name": a.Name}, At: now,
	})
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return SkillView{}, domain.ErrSkillNotFound
	case errors.Is(err, repository.ErrNoAgent):
		return SkillView{}, domain.ErrAgentNotFound
	case errors.Is(err, repository.ErrFull):
		return SkillView{}, domain.ErrSkillListFull
	case err != nil:
		return SkillView{}, fmt.Errorf("set the agent's skill: %w", err)
	}
	return s.skillOf(ctx, skill)
}

// onFor is the skills of all that agent has on, in all's order.
func onFor(all []repository.Skill, agent uuid.UUID) []repository.Skill {
	var out []repository.Skill
	for i := range all {
		if slices.ContainsFunc(all[i].Agents, func(a repository.SkillAgent) bool { return a.ID == agent }) {
			out = append(out, all[i])
		}
	}
	return out
}

// fitSkills is the refs of rows that fit the runtime's skill list, and the
// names of those that do not, which are left out while later ones go on.
func fitSkills(rows []repository.Skill) (refs []api.Skill, left []string) {
	refs, used := []api.Skill{}, 0
	for i := range rows {
		ref := rows[i].Ref()
		if n := skills.CatalogBytes(ref); used+n <= domain.MaxSkillList {
			refs, used = append(refs, ref), used+n
			continue
		}
		left = append(left, ref.Name)
	}
	return refs, left
}

// stillOn is the fixed refs whose skill the agent still has on, as on
// lists them: a skill removed or turned off leaves the conversation.
func stillOn(fixed []api.Skill, on []repository.Skill) []api.Skill {
	out := []api.Skill{}
	for _, r := range fixed {
		if slices.ContainsFunc(on, func(x repository.Skill) bool { return x.Name == r.Name }) {
			out = append(out, r)
		}
	}
	return out
}

// turnSkills is the skills a's turn in a conversation sends: those the
// conversation was fixed with for a, at a's first turn in it, which a
// still has on. A skill turned on later waits for a new conversation.
func (s *Agent) turnSkills(ctx context.Context, conversation uuid.UUID, a repository.Agent) ([]api.Skill, error) {
	on, err := s.d.Skills.AgentSkills(ctx, a.ID)
	if err != nil {
		return nil, fmt.Errorf("read the agent's skills: %w", err)
	}
	refs, left := fitSkills(on)
	for _, name := range left {
		s.d.Log.WarnContext(ctx, "agent: a skill is past the agent's skill list", "agent_id", a.ID, "skill", name)
	}
	fixed, err := s.d.Skills.FixSkills(ctx, conversation, a.ID, refs)
	if err != nil {
		return nil, fmt.Errorf("fix the conversation's skills: %w", err)
	}
	return stillOn(fixed, on), nil
}

// skillNames is the names of refs.
func skillNames(refs []api.Skill) []string {
	out := make([]string, 0, len(refs))
	for i := range refs {
		out = append(out, refs[i].Name)
	}
	return out
}

// skillURLs gives the runtime a URL of the bundle of one of refs, the
// turn's skills, valid for domain.SkillURLFor.
func (s *Agent) skillURLs(refs []api.Skill) *client.Source {
	return client.SkillURLs(func(ctx context.Context, sk api.Skill) (string, error) {
		if !slices.ContainsFunc(refs, func(r api.Skill) bool { return r.Name == sk.Name && r.Digest == sk.Digest }) {
			return "", fmt.Errorf("the turn has no skill %s of that digest", sk.Name)
		}
		u, err := s.d.Objects.PresignInternalGet(ctx, skillKey(sk.Digest), domain.SkillURLFor)
		if err != nil {
			s.d.Log.WarnContext(ctx, "agent: sign a skill's URL", "skill", sk.Name, "err", err)
			return "", errors.New("the skill's bundle cannot be reached now; try again later")
		}
		return u, nil
	})
}

// skillBundlesKeptFor is how long a bundle no row names is kept, so a
// sweep spares one an upload just stored.
const skillBundlesKeptFor = time.Hour

// SweepSkills deletes the uploads past domain.SkillUploadKeptFor and the
// bundles no skill, upload or conversation names, each object while its
// row is locked, so a new upload of the same bundle waits for the sweep.
func (s *Agent) SweepSkills(ctx context.Context) error {
	now := s.d.Now().UTC()
	_, err := s.d.Skills.Sweep(ctx, now.Add(-domain.SkillUploadKeptFor), now.Add(-skillBundlesKeptFor),
		func(ctx context.Context, digest string) error { return s.d.Objects.Delete(ctx, skillKey(digest)) })
	if err != nil {
		return fmt.Errorf("sweep the skills: %w", err)
	}
	return nil
}
