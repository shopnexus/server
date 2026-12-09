package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"uuid"

	"github.com/den-agent/den/api"
	"github.com/den-agent/den/client"
	"github.com/den-agent/den/skills"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
)

// turnKit is what a turn has of skills and plugins: those its
// conversation was fixed with that its agent still has on, and the
// plugins' rows as installed, for their hosts and secrets.
type turnKit struct {
	skills  []api.Skill
	plugins []api.Plugin
	rows    []repository.Plugin
}

// names are the names a member chooses the kit's skills by: a plugin's
// as plugin:skill.
func (k turnKit) names() []string {
	out := skillNames(k.skills)
	for _, p := range k.plugins {
		for _, sk := range p.Skills {
			out = append(out, p.Name+":"+sk.Name)
		}
	}
	return out
}

// fitKit is the refs of skill rows and the plugins of plugin rows that fit
// the runtime's skill list, skills first, and the plugins' accepted
// context that fits api.MaxPluginContext; left names what does not fit,
// and a plugin whose name a skill has, which are left out while later
// ones go on.
func fitKit(skillRows []repository.Skill, pluginRows []repository.Plugin) (refs []api.Skill, plugins []repository.FixedPlugin,
	left []string,
) {
	refs, left = fitSkills(skillRows)
	used, extra := 0, 0
	for i := range refs {
		used += skills.CatalogBytes(refs[i])
	}
	plugins = []repository.FixedPlugin{}
	for i := range pluginRows {
		row := &pluginRows[i]
		if slices.ContainsFunc(refs, func(r api.Skill) bool { return r.Name == row.Name }) {
			left = append(left, row.Name)
			continue
		}
		p := repository.FixedPlugin{ID: row.ID, Name: row.Name, Digest: row.Digest}
		for _, sk := range row.Plugin.Skills {
			if n := sk.CatalogBytes(row.Name); used+n <= domain.MaxSkillList {
				p.Skills, used = append(p.Skills, api.PluginSkill{Name: sk.Name, When: sk.When, Requires: sk.Requires}), used+n
				continue
			}
			left = append(left, row.Name+":"+sk.Name)
		}
		for _, c := range row.Plugin.Context {
			if !slices.Contains(row.ContextOn, c.From) {
				continue
			}
			if extra+len(c.Text) <= api.MaxPluginContext {
				p.Context, extra = append(p.Context, api.PluginContext{Name: c.Name, Text: c.Text}), extra+len(c.Text)
				continue
			}
			left = append(left, row.Name+" "+c.From)
		}
		plugins = append(plugins, p)
	}
	return refs, plugins, left
}

// pluginsStillOn is the fixed plugins whose install the agent still has
// on, by id, with their rows: one removed, even if installed again under
// its name, or turned off leaves the conversation. A new version of the
// same install keeps the bundle fixed, as a skill's does.
func pluginsStillOn(fixed []repository.FixedPlugin, on []repository.Plugin) (plugins []api.Plugin, rows []repository.Plugin) {
	plugins, rows = []api.Plugin{}, []repository.Plugin{}
	for i := range fixed {
		if j := slices.IndexFunc(on, func(x repository.Plugin) bool { return x.ID == fixed[i].ID }); j >= 0 {
			plugins, rows = append(plugins, fixed[i].Plugin), append(rows, on[j])
		}
	}
	return plugins, rows
}

// turnKitOf is what a's turn in a conversation has: the skills and plugins
// the conversation was fixed with for a, at a's first turn in it, which a
// still has on. One turned on later waits for a new conversation.
func (s *Agent) turnKitOf(ctx context.Context, conversation uuid.UUID, a repository.Agent) (turnKit, error) {
	on, err := s.d.Skills.AgentSkills(ctx, a.ID)
	if err != nil {
		return turnKit{}, fmt.Errorf("read the agent's skills: %w", err)
	}
	plugins, err := s.d.Plugins.AgentPlugins(ctx, a.ID)
	if err != nil {
		return turnKit{}, fmt.Errorf("read the agent's plugins: %w", err)
	}
	refs, fit, left := fitKit(on, plugins)
	for _, name := range left {
		s.d.Log.WarnContext(ctx, "agent: left out of the agent's turns, past the skill list or the context", "agent_id", a.ID,
			"part", name)
	}
	fixed, err := s.d.Skills.FixSkills(ctx, conversation, a.ID, refs, fit)
	if err != nil {
		return turnKit{}, fmt.Errorf("fix the conversation's skills: %w", err)
	}
	k := turnKit{skills: stillOn(fixed.Skills, on)}
	k.plugins, k.rows = pluginsStillOn(fixed.Plugins, plugins)
	return k, nil
}

// pluginURLs gives the runtime a URL of the bundle of one of plugins, the
// turn's, valid for domain.SkillURLFor.
func (s *Agent) pluginURLs(plugins []api.Plugin) *client.Source {
	return client.PluginURLs(func(ctx context.Context, p api.Plugin) (string, error) {
		if !slices.ContainsFunc(plugins, func(x api.Plugin) bool { return x.Name == p.Name && x.Digest == p.Digest }) {
			return "", fmt.Errorf("the turn has no plugin %s of that digest", p.Name)
		}
		u, err := s.d.Objects.PresignInternalGet(ctx, pluginKey(p.Digest), domain.SkillURLFor)
		if err != nil {
			s.d.Log.WarnContext(ctx, "agent: sign a plugin's URL", "plugin", p.Name, "err", err)
			return "", errors.New("the plugin's bundle cannot be reached now; try again later")
		}
		return u, nil
	})
}

// pluginHosts are the hosts rows' plugins reach without asking.
func pluginHosts(rows []repository.Plugin) []string {
	var out []string
	for i := range rows {
		for _, h := range rows[i].Hosts {
			if !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
	}
	return out
}

// pluginSecrets are rows' plugins' secrets as a turn sends them, after
// have, within room: a name have holds, or an earlier plugin's, keeps its
// first value, and the clash is logged.
func (s *Agent) pluginSecrets(ctx context.Context, rows []repository.Plugin, have []api.Secret, room int) []api.Secret {
	var out []api.Secret
	taken := func(name string) bool {
		return slices.ContainsFunc(have, func(x api.Secret) bool { return x.Name == name }) ||
			slices.ContainsFunc(out, func(x api.Secret) bool { return x.Name == name })
	}
	for i := range rows {
		open := s.openSecrets(ctx, rows[i])
		for _, x := range rows[i].Secrets {
			v, ok := open[x.Name]
			switch {
			case !ok:
			case taken(x.Name):
				s.d.Log.WarnContext(ctx, "agent: a plugin's secret has the name of the turn's", "plugin", rows[i].Name, "name", x.Name)
			case len(out) >= room:
				s.d.Log.WarnContext(ctx, "agent: a plugin's secret is past the turn's secrets", "plugin", rows[i].Name, "name", x.Name)
			default:
				out = append(out, api.Secret{Name: x.Name, Value: v})
			}
		}
	}
	return out
}

// pluginsOnFor is the plugins of all that agent has on, in all's order.
func pluginsOnFor(all []repository.Plugin, agent uuid.UUID) []repository.Plugin {
	var out []repository.Plugin
	for i := range all {
		if slices.ContainsFunc(all[i].Agents, func(a repository.SkillAgent) bool { return a.ID == agent }) {
			out = append(out, all[i])
		}
	}
	return out
}

// pluginSkillRefs is plugins' skills as a member chooses them.
func pluginSkillRefs(plugins []api.Plugin) []SkillRef {
	out := []SkillRef{}
	for _, p := range plugins {
		for _, sk := range p.Skills {
			out = append(out, SkillRef{Name: p.Name + ":" + sk.Name, When: sk.When})
		}
	}
	return out
}

// namedPlugins is fixed as its turns name them.
func namedPlugins(fixed []repository.FixedPlugin) []api.Plugin {
	out := make([]api.Plugin, 0, len(fixed))
	for i := range fixed {
		out = append(out, fixed[i].Plugin)
	}
	return out
}
