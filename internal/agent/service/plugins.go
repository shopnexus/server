package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"
	"uuid"

	"github.com/den-agent/den/api"
	"github.com/den-agent/den/plugin"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
	"github.com/shopnexus/server/internal/platform/apperr"
	"github.com/shopnexus/server/internal/platform/audit"
	"github.com/shopnexus/server/internal/platform/authn"
)

// PluginChoices is the AIPluginInstall schema: what an admin allows a
// plugin when installing it.
type PluginChoices struct {
	Hosts    []string                  `json:"hosts"`
	Secrets  []SecretChoice            `json:"secrets"`
	Settings []repository.SettingValue `json:"settings"`
	Context  []string                  `json:"context"`
}

// PluginPatch is the AIPluginPatch schema: the choices to replace.
type PluginPatch struct {
	Hosts    *[]string                  `json:"hosts,omitempty"`
	Secrets  *[]SecretChoice            `json:"secrets,omitempty"`
	Settings *[]repository.SettingValue `json:"settings,omitempty"`
	Context  *[]string                  `json:"context,omitempty"`
}

// SecretChoice is the AIPluginSecretValue schema: a secret by name, with
// its value, or none to keep the one it has.
type SecretChoice struct {
	Name  string  `json:"name"`
	Value *string `json:"value,omitempty"`
}

// PluginSecretView is the AIPluginSecret schema: a secret's name and the
// end of its value, never the value.
type PluginSecretView struct {
	Name string `json:"name"`
	Hint string `json:"hint,omitempty"`
}

// PluginView is the AIPlugin schema.
type PluginView struct {
	pluginParts

	ID          uuid.UUID               `json:"id"`
	Name        string                  `json:"name"`
	Version     string                  `json:"version"`
	Description string                  `json:"description"`
	Digest      string                  `json:"digest"`
	SizeBytes   int64                   `json:"size_bytes"`
	FileCount   int                     `json:"file_count"`
	Source      repository.PluginOrigin `json:"source"`
	Hosts       []string                `json:"hosts"`
	Secrets     []PluginSecretView      `json:"secrets"`
	Agents      []repository.SkillAgent `json:"agents"`
	InstalledBy uuid.UUID               `json:"installed_by"`
	InstalledAt time.Time               `json:"installed_at"`
	UpdatedBy   *uuid.UUID              `json:"updated_by,omitempty"`
	UpdatedAt   time.Time               `json:"updated_at"`
}

// PluginList is the AIPluginList schema.
type PluginList struct {
	Items           []PluginView `json:"items"`
	CatalogMaxBytes int          `json:"catalog_max_bytes"`
	ContextMaxBytes int          `json:"context_max_bytes"`
}

func pluginView(p repository.Plugin, connectors []repository.Connector) PluginView {
	parts := partsOf(p.Plugin, p.ContextOn, connectors)
	for i := range parts.Settings {
		if st := &parts.Settings[i]; !st.Sensitive {
			if j := slices.IndexFunc(p.Settings, func(v repository.SettingValue) bool { return v.Key == st.Key }); j >= 0 {
				st.Value = &p.Settings[j].Value
			}
		}
	}
	secrets := make([]PluginSecretView, 0, len(p.Secrets))
	for _, x := range p.Secrets {
		secrets = append(secrets, PluginSecretView{Name: x.Name, Hint: x.Hint})
	}
	return PluginView{
		pluginParts: parts, ID: p.ID, Name: p.Name, Version: p.Version, Description: p.Description, Digest: p.Digest,
		SizeBytes: p.SizeBytes, FileCount: p.FileCount, Source: p.Origin, Hosts: nonNil(p.Hosts), Secrets: secrets,
		Agents: nonNil(p.Agents), InstalledBy: p.InstalledBy, InstalledAt: p.InstalledAt, UpdatedBy: p.UpdatedBy,
		UpdatedAt: p.UpdatedAt,
	}
}

// ownedBy is the connectors of all that plugin owns.
func ownedBy(all []repository.Connector, owner uuid.UUID) []repository.Connector {
	var out []repository.Connector
	for i := range all {
		if all[i].PluginID != nil && *all[i].PluginID == owner {
			out = append(out, all[i])
		}
	}
	return out
}

// Plugins lists the org's plugins by name.
//
// UC-MOD-12.
func (s *Agent) Plugins(ctx context.Context) (PluginList, error) {
	rows, err := s.d.Plugins.Plugins(ctx)
	if err != nil {
		return PluginList{}, fmt.Errorf("list the plugins: %w", err)
	}
	connectors, err := s.d.Connectors.Connectors(ctx)
	if err != nil {
		return PluginList{}, fmt.Errorf("list the connectors: %w", err)
	}
	out := PluginList{Items: make([]PluginView, 0, len(rows)), CatalogMaxBytes: domain.MaxSkillList, ContextMaxBytes: api.MaxPluginContext}
	for i := range rows {
		out.Items = append(out.Items, pluginView(rows[i], ownedBy(connectors, rows[i].ID)))
	}
	return out, nil
}

// Plugin reads one plugin.
//
// UC-MOD-12.
func (s *Agent) Plugin(ctx context.Context, id uuid.UUID) (PluginView, error) {
	p, err := s.pluginOf(ctx, id)
	if err != nil {
		return PluginView{}, err
	}
	connectors, err := s.d.Connectors.Connectors(ctx)
	if err != nil {
		return PluginView{}, fmt.Errorf("list the connectors: %w", err)
	}
	return pluginView(p, ownedBy(connectors, p.ID)), nil
}

func (s *Agent) pluginOf(ctx context.Context, id uuid.UUID) (repository.Plugin, error) {
	p, err := s.d.Plugins.Plugin(ctx, id)
	if errors.Is(err, repository.ErrNotFound) {
		return repository.Plugin{}, domain.ErrPluginNotFound
	}
	if err != nil {
		return repository.Plugin{}, fmt.Errorf("read the plugin: %w", err)
	}
	return p, nil
}

// chosen is an admin's choices for a plugin, checked: its secrets sealed,
// and the values they and its settings give its servers.
type chosen struct {
	hosts     []string
	settings  []repository.SettingValue
	contextOn []string
	// contextBytes is the accepted context's size.
	contextBytes int
	secrets      []repository.PluginSecret
	vars         map[string]string
}

// choose checks in for p, installed or to be as id, whose secrets kept
// are the values a secret with no value keeps. Every refused field is in
// the one error.
func (s *Agent) choose(p plugin.Plugin, id uuid.UUID, kept []repository.PluginSecret, in PluginChoices) (chosen, error) {
	bad := domain.ErrPluginChoices
	refused := false
	refuse := func(field string, code apperr.FieldCode, why string) {
		bad, refused = bad.WithField(field, code, why), true
	}
	out := chosen{vars: map[string]string{}}
	hosts, ok := domain.CleanHosts(in.Hosts)
	if !ok {
		refuse("hosts", apperr.Invalid, fmt.Sprintf("at most %d hosts, each a name such as api.example.com, *. and one, with :port",
			domain.MaxPluginHosts))
	}
	out.hosts = hosts
	if len(in.Secrets) > domain.MaxSecrets {
		refuse("secrets", apperr.TooMany, fmt.Sprintf("at most %d secrets", domain.MaxSecrets))
	}
	plain := map[string]string{}
	for i, x := range in.Secrets {
		field := "secrets[" + strconv.Itoa(i) + "]"
		switch {
		case !domain.PluginSecretName(x.Name):
			refuse(field+".name", apperr.Invalid, "a name is capitals, digits and _, starting with a capital, not one the sandbox sets")
			continue
		case slices.ContainsFunc(out.secrets, func(y repository.PluginSecret) bool { return y.Name == x.Name }):
			refuse(field+".name", apperr.Duplicate, "named twice")
			continue
		default:
		}
		if x.Value == nil {
			j := slices.IndexFunc(kept, func(y repository.PluginSecret) bool { return y.Name == x.Name })
			if j < 0 {
				refuse(field+".value", apperr.Required, "the plugin has no value of it to keep")
				continue
			}
			open, err := s.d.Box.Open(kept[j].Sealed, pluginSecretAAD(id, x.Name))
			if err != nil {
				refuse(field+".value", apperr.Required, "its value no longer opens: give it again")
				continue
			}
			plain[x.Name] = string(open)
			out.secrets = append(out.secrets, kept[j])
			continue
		}
		if err := domain.CheckSecret(x.Name, *x.Value); err != nil {
			refuse(field+".value", apperr.Invalid, "a value is 8 B to 4 KB")
			continue
		}
		plain[x.Name] = *x.Value
		out.secrets = append(out.secrets, repository.PluginSecret{
			Name: x.Name, Sealed: s.d.Box.Seal([]byte(*x.Value), pluginSecretAAD(id, x.Name)), Hint: domain.TokenHint(*x.Value),
		})
	}
	out.settings = []repository.SettingValue{}
	for i, v := range in.Settings {
		field := "settings[" + strconv.Itoa(i) + "]"
		j := slices.IndexFunc(p.Settings, func(st plugin.Setting) bool { return st.Key == v.Key })
		switch {
		case j < 0:
			refuse(field+".key", apperr.Unknown, "the plugin has no such setting")
		case p.Settings[j].Sensitive:
			refuse(field+".key", apperr.NotAllowed, "a sensitive setting is the secret "+domain.OptionSecret(v.Key))
		case slices.ContainsFunc(out.settings, func(w repository.SettingValue) bool { return w.Key == v.Key }):
			refuse(field+".key", apperr.Duplicate, "set twice")
		case len([]rune(v.Value)) > domain.MaxSettingValue:
			refuse(field+".value", apperr.TooLong, fmt.Sprintf("at most %d characters", domain.MaxSettingValue))
		default:
			out.settings = append(out.settings, v)
		}
	}
	out.contextOn = []string{}
	size := 0
	for i, from := range in.Context {
		field := "context[" + strconv.Itoa(i) + "]"
		j := slices.IndexFunc(p.Context, func(c plugin.Context) bool { return c.From == from })
		switch {
		case j < 0:
			refuse(field, apperr.Unknown, "the plugin has no such context")
		case !domain.ContextName(p.Context[j].Name) || p.Context[j].Text == "":
			refuse(field, apperr.NotAllowed, "a context needs a name of one line, at most 64 bytes without \" < >, and a text")
		case slices.Contains(out.contextOn, from):
			refuse(field, apperr.Duplicate, "accepted twice")
		default:
			size += len(p.Context[j].Text)
			out.contextOn = append(out.contextOn, from)
		}
	}
	if size > api.MaxPluginContext {
		refuse("context", apperr.TooLong, fmt.Sprintf("the accepted context is %d bytes, over a turn's %d", size, api.MaxPluginContext))
	}
	if refused {
		return chosen{}, bad
	}
	out.vars, out.contextBytes = varsOf(p, out.settings, plain), size
	return out, nil
}

// varsOf is what a plugin's servers' ${VAR}s take: its secrets by name,
// and its settings as user_config.<key>, a sensitive one from its secret
// and one not set from its default.
func varsOf(p plugin.Plugin, settings []repository.SettingValue, secrets map[string]string) map[string]string {
	out := maps.Clone(secrets)
	for _, st := range p.Settings {
		key := "user_config." + st.Key
		switch i := slices.IndexFunc(settings, func(v repository.SettingValue) bool { return v.Key == st.Key }); {
		case st.Sensitive:
			if v, ok := secrets[domain.OptionSecret(st.Key)]; ok {
				out[key] = v
			}
		case i >= 0:
			out[key] = settings[i].Value
		case st.Default != nil:
			out[key] = settingDefault(st)
		default:
		}
	}
	return out
}

// pluginBudget is what an agent's skills and plugins may take together.
var pluginBudget = repository.Budget{List: domain.MaxSkillList, Context: api.MaxPluginContext}

// pluginSecretAAD binds a plugin's sealed secret to it and its name.
func pluginSecretAAD(id uuid.UUID, name string) []byte {
	return []byte(id.String() + "/plugin/" + name)
}

// openSecrets is p's secrets opened, by name; one that does not open is
// left out and logged.
func (s *Agent) openSecrets(ctx context.Context, p repository.Plugin) map[string]string {
	out := map[string]string{}
	for _, x := range p.Secrets {
		open, err := s.d.Box.Open(x.Sealed, pluginSecretAAD(p.ID, x.Name))
		if err != nil {
			s.d.Log.WarnContext(ctx, "agent: open a plugin's secret", "plugin_id", p.ID, "name", x.Name, "err", err)
			continue
		}
		out[x.Name] = string(open)
	}
	return out
}

// pluginVarsOf is what the servers of the plugin id take, as installed.
func (s *Agent) pluginVarsOf(ctx context.Context, id uuid.UUID) (map[string]string, error) {
	p, err := s.d.Plugins.Plugin(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("read the connector's plugin: %w", err)
	}
	return varsOf(p.Plugin, p.Settings, s.openSecrets(ctx, p)), nil
}

// pluginConnectors are the connectors p's servers that run make, owned by
// id, each connected and listed with vars at now: the one of a source the
// plugin had keeps its id and the tools turned off or to the background.
func (s *Agent) pluginConnectors(ctx context.Context, caller authn.ConsoleMember, p plugin.Plugin, id uuid.UUID,
	had []repository.Connector, vars map[string]string, now time.Time,
) []repository.Connector {
	var out []repository.Connector
	for _, t := range p.Tools {
		src, why := serverSource(p.Name, t)
		if why != "" {
			continue
		}
		name := p.Name
		if t.Name != p.Name {
			name = p.Name + " " + t.Name
		}
		c := repository.Connector{
			ID: uuid.NewV7(), Name: clip(name, 80), Source: src, URL: t.URL, Transport: t.Transport, ToolsOff: []string{},
			ToolsBackground: []string{}, CreatedBy: caller.MemberID, CreatedAt: now, UpdatedAt: now, WriteID: uuid.NewV7(),
			PluginID: &id, Headers: []repository.ConnectorHeader{},
		}
		for _, k := range headerNames(t) {
			c.Headers = append(c.Headers, repository.ConnectorHeader{Name: k, Value: t.Headers[k]})
		}
		if i := slices.IndexFunc(had, func(x repository.Connector) bool { return x.Source == src }); i >= 0 {
			c.ID, c.ToolsOff, c.ToolsBackground = had[i].ID, had[i].ToolsOff, had[i].ToolsBackground
			c.CreatedBy, c.CreatedAt = had[i].CreatedBy, had[i].CreatedAt
		}
		by := caller.MemberID
		c.UpdatedBy = &by
		out = append(out, c)
	}
	var wg sync.WaitGroup
	for i := range out {
		wg.Go(func() { s.probe(ctx, &out[i], now, vars) })
	}
	wg.Wait()
	return out
}

// InstallPlugin installs a review for the org with an admin's choices: a
// new plugin, on for no agent, or the next version of the one of its
// name, on for its agents, whose secrets with no value given keep theirs.
// Its servers that run become its connectors, connected at once.
//
// UC-MOD-12.
func (s *Agent) InstallPlugin(ctx context.Context, caller authn.ConsoleMember, review uuid.UUID, in PluginChoices) (PluginView, error) {
	r, err := s.d.Plugins.Review(ctx, review)
	if errors.Is(err, repository.ErrNotFound) {
		return PluginView{}, domain.ErrPluginReviewNotFound
	}
	if err != nil {
		return PluginView{}, fmt.Errorf("read the review: %w", err)
	}
	id, read, kept := uuid.NewV7(), (*uuid.UUID)(nil), []repository.PluginSecret(nil)
	var had []repository.Connector
	old, err := s.d.Plugins.PluginNamed(ctx, r.Name)
	switch {
	case err == nil:
		id, read, kept = old.ID, &old.WriteID, old.Secrets
		all, listErr := s.d.Connectors.Connectors(ctx)
		if listErr != nil {
			return PluginView{}, fmt.Errorf("list the connectors: %w", listErr)
		}
		had = ownedBy(all, id)
	case errors.Is(err, repository.ErrNotFound):
	default:
		return PluginView{}, fmt.Errorf("read the plugin of the name: %w", err)
	}
	c, err := s.choose(r.Plugin, id, kept, in)
	if err != nil {
		return PluginView{}, err
	}
	now := s.d.Now().UTC().Truncate(time.Microsecond)
	p := repository.Plugin{
		ID: id, Name: r.Name, Version: r.Version, Description: r.Description, Digest: r.Digest, SizeBytes: r.SizeBytes,
		FileCount: r.FileCount, Plugin: r.Plugin, Origin: r.Origin, Hosts: c.hosts, Settings: c.settings,
		ContextOn: c.contextOn, CatalogBytes: r.Plugin.CatalogBytes(r.Name), ContextBytes: c.contextBytes, Secrets: c.secrets,
		InstalledBy: caller.MemberID, InstalledAt: now, UpdatedAt: now,
		WriteID: uuid.NewV7(),
	}
	connectors := s.pluginConnectors(ctx, caller, r.Plugin, id, had, c.vars, now)
	err = s.d.Plugins.Install(ctx, review, p, read, connectors, pluginBudget, audit.Entry{
		Actor: audit.ByMember(caller), Action: audit.AIPluginInstall, Target: audit.AIPlugin(p.Name),
		Details: map[string]any{
			"name": p.Name, "version": p.Version, "digest": p.Digest, "source": p.Origin, "hosts": p.Hosts,
			"secrets": secretNamesOf(p.Secrets), "context": p.ContextOn,
		},
		At: now,
	})
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return PluginView{}, domain.ErrPluginReviewNotFound
	case errors.Is(err, repository.ErrNameTaken):
		return PluginView{}, domain.ErrPluginNameTaken
	case errors.Is(err, repository.ErrTaken):
		return PluginView{}, domain.ErrPluginConnectorTaken
	case errors.Is(err, repository.ErrConflict):
		return PluginView{}, apperr.ErrTryAgain
	case errors.Is(err, repository.ErrFull):
		return PluginView{}, domain.ErrSkillListFull
	case errors.Is(err, repository.ErrContextFull):
		return PluginView{}, domain.ErrPluginContextFull
	case err != nil:
		return PluginView{}, fmt.Errorf("install the plugin: %w", err)
	}
	for i := range had {
		s.pool.drop(had[i].ID)
	}
	return s.Plugin(ctx, id)
}

func secretNamesOf(list []repository.PluginSecret) []string {
	out := make([]string, 0, len(list))
	for _, x := range list {
		out = append(out, x.Name)
	}
	return out
}

// UpdatePlugin replaces an installed plugin's choices; new secrets or
// settings connect its servers again.
//
// UC-MOD-12.
func (s *Agent) UpdatePlugin(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID, in PluginPatch) (PluginView, error) {
	p, err := s.pluginOf(ctx, id)
	if err != nil {
		return PluginView{}, err
	}
	all, err := s.d.Connectors.Connectors(ctx)
	if err != nil {
		return PluginView{}, fmt.Errorf("list the connectors: %w", err)
	}
	had := ownedBy(all, id)
	// What the patch leaves out stays as it is.
	choices := PluginChoices{Hosts: p.Hosts, Settings: p.Settings, Context: p.ContextOn}
	for _, x := range p.Secrets {
		choices.Secrets = append(choices.Secrets, SecretChoice{Name: x.Name})
	}
	details := map[string]any{"name": p.Name}
	if in.Hosts != nil {
		choices.Hosts, details["hosts"] = *in.Hosts, *in.Hosts
	}
	if in.Secrets != nil {
		choices.Secrets = *in.Secrets
		names := make([]string, 0, len(*in.Secrets))
		for _, x := range *in.Secrets {
			names = append(names, x.Name)
		}
		details["secrets"] = names
	}
	if in.Settings != nil {
		choices.Settings, details["settings"] = *in.Settings, *in.Settings
	}
	if in.Context != nil {
		choices.Context, details["context"] = *in.Context, *in.Context
	}
	c, err := s.choose(p.Plugin, id, p.Secrets, choices)
	if err != nil {
		return PluginView{}, err
	}
	now, prev, by := s.d.Now().UTC().Truncate(time.Microsecond), p.WriteID, caller.MemberID
	p.Hosts, p.Settings, p.ContextOn, p.ContextBytes, p.Secrets = c.hosts, c.settings, c.contextOn, c.contextBytes, c.secrets
	p.UpdatedBy, p.UpdatedAt, p.WriteID = &by, now, uuid.NewV7()
	connectors := had
	if in.Secrets != nil || in.Settings != nil {
		connectors = s.pluginConnectors(ctx, caller, p.Plugin, id, had, c.vars, now)
	}
	err = s.d.Plugins.SavePlugin(ctx, p, prev, connectors, pluginBudget, audit.Entry{
		Actor: audit.ByMember(caller), Action: audit.AIPluginUpdate, Target: audit.AIPlugin(p.Name), Details: details, At: now,
	})
	switch {
	case errors.Is(err, repository.ErrConflict):
		return PluginView{}, apperr.ErrTryAgain
	case errors.Is(err, repository.ErrTaken):
		return PluginView{}, domain.ErrPluginConnectorTaken
	case errors.Is(err, repository.ErrContextFull):
		return PluginView{}, domain.ErrPluginContextFull
	case err != nil:
		return PluginView{}, fmt.Errorf("save the plugin: %w", err)
	}
	for i := range had {
		s.pool.drop(had[i].ID)
	}
	return s.Plugin(ctx, id)
}

// RemovePlugin removes a plugin, its connectors and secrets, from the org
// and its agents; its conversations lose it from their next turn.
//
// UC-MOD-12.
func (s *Agent) RemovePlugin(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) error {
	all, err := s.d.Connectors.Connectors(ctx)
	if err != nil {
		return fmt.Errorf("list the connectors: %w", err)
	}
	now := s.d.Now().UTC()
	err = s.d.Plugins.RemovePlugin(ctx, id, func(p repository.Plugin) audit.Entry {
		return audit.Entry{
			Actor: audit.ByMember(caller), Action: audit.AIPluginRemove, Target: audit.AIPlugin(p.Name),
			Details: map[string]any{"name": p.Name, "version": p.Version}, At: now,
		}
	})
	if errors.Is(err, repository.ErrNotFound) {
		return domain.ErrPluginNotFound
	}
	if err != nil {
		return fmt.Errorf("remove the plugin: %w", err)
	}
	owned := ownedBy(all, id)
	for i := range owned {
		s.pool.drop(owned[i].ID)
	}
	return nil
}

// SetAgentPlugin turns a plugin on or off for a console agent: its
// connectors from the agent's next turn, its skills and context from its
// first turn in a conversation; off, from its next turn anywhere.
//
// UC-MOD-12.
func (s *Agent) SetAgentPlugin(ctx context.Context, caller authn.ConsoleMember, id, agent uuid.UUID, on bool) (PluginView, error) {
	p, err := s.pluginOf(ctx, id)
	if err != nil {
		return PluginView{}, err
	}
	a, err := s.d.Settings.Agent(ctx, agent)
	if errors.Is(err, repository.ErrNotFound) || (err == nil && a.Kind != domain.AgentConsole) {
		return PluginView{}, domain.ErrAgentNotFound
	}
	if err != nil {
		return PluginView{}, fmt.Errorf("read the agent: %w", err)
	}
	action := audit.AIPluginDisable
	if on {
		action = audit.AIPluginEnable
	}
	_, err = s.d.Plugins.SetAgentPlugin(ctx, agent, id, on, pluginBudget, audit.Entry{
		Actor: audit.ByMember(caller), Action: action, Target: audit.AIPlugin(p.Name),
		Details: map[string]any{"name": p.Name, "agent_id": agent, "agent_name": a.Name}, At: s.d.Now().UTC(),
	})
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return PluginView{}, domain.ErrPluginNotFound
	case errors.Is(err, repository.ErrNoAgent):
		return PluginView{}, domain.ErrAgentNotFound
	case errors.Is(err, repository.ErrFull):
		return PluginView{}, domain.ErrSkillListFull
	case errors.Is(err, repository.ErrContextFull):
		return PluginView{}, domain.ErrPluginContextFull
	case err != nil:
		return PluginView{}, fmt.Errorf("set the agent's plugin: %w", err)
	}
	return s.Plugin(ctx, id)
}

// SweepPlugins deletes the reviews past domain.PluginReviewKeptFor and the
// bundles no plugin, review or conversation names.
func (s *Agent) SweepPlugins(ctx context.Context) error {
	now := s.d.Now().UTC()
	_, err := s.d.Plugins.Sweep(ctx, now.Add(-domain.PluginReviewKeptFor), now.Add(-skillBundlesKeptFor),
		func(ctx context.Context, digest string) error { return s.d.Objects.Delete(ctx, pluginKey(digest)) })
	if err != nil {
		return fmt.Errorf("sweep the plugins: %w", err)
	}
	return nil
}
