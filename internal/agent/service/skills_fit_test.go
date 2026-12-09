package service

import (
	"slices"
	"strings"
	"testing"
	"uuid"

	"github.com/den-agent/den/api"

	"github.com/shopnexus/server/internal/agent/repository"
)

// A skill past the skill list is left out and the later ones still go;
// a fixed skill no longer on leaves the turn.
func TestFitSkills(t *testing.T) {
	t.Parallel()
	agent := uuid.NewV7()
	rows := []repository.Skill{
		{Name: "a", When: strings.Repeat("w", 4000), Agents: []repository.SkillAgent{{ID: agent}}},
		{Name: "b", When: strings.Repeat("w", 5000), Agents: []repository.SkillAgent{{ID: agent}}},
		{Name: "c", When: "short", Agents: []repository.SkillAgent{{ID: agent}}},
		{Name: "d", When: "other agent's"},
	}
	refs, left := fitSkills(onFor(rows, agent))
	if !slices.Equal(skillNames(refs), []string{"a", "c"}) || !slices.Equal(left, []string{"b"}) {
		t.Fatalf("fit %v, left out %v", skillNames(refs), left)
	}
	fixed := []api.Skill{{Name: "c"}, {Name: "a"}, {Name: "gone"}}
	if got := skillNames(stillOn(fixed, rows[:1])); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("still on %v", got)
	}
}
