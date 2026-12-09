package domain

import (
	"time"

	"github.com/shopnexus/server/internal/platform/apperr"
)

// SkillSource says where a skill came from: an admin's upload, or the
// system's docs, which the docs job writes.
type SkillSource string

const (
	SkillUpload SkillSource = "upload"
	SkillDocs   SkillSource = "docs"
)

// DocsSkill is the name of the built-in skill of the system's docs.
const DocsSkill = "docs"

const (
	// MaxSkillUploadBytes is the largest file an admin uploads as a skill.
	MaxSkillUploadBytes = 20 << 20
	// MaxSkillBytes and MaxSkillFiles cap a skill's files, unpacked.
	MaxSkillBytes = 64 << 20
	MaxSkillFiles = 1000
	// MaxSkillList is the most an agent's skills' lines may take of its
	// skill list: the runtime's SKILLS_MAX_CATALOG_BYTES, left at its default.
	MaxSkillList = 8 << 10
	// SkillURLFor is how long a URL the runtime fetches a bundle at holds.
	SkillURLFor = 15 * time.Minute
	// SkillUploadKeptFor is how long an upload waits for its review.
	SkillUploadKeptFor = 24 * time.Hour
)

var (
	ErrSkillNotFound       = apperr.New(apperr.KindNotFound, "ai_skill_not_found", "no such skill")
	ErrSkillUploadNotFound = apperr.New(apperr.KindNotFound, "ai_skill_upload_not_found",
		"no such upload: it was installed, discarded or is over 24 hours old")
	ErrSkillInvalid  = apperr.New(apperr.KindInvalid, "ai_skill_invalid", "the file is no skill")
	ErrSkillTooLarge = apperr.New(apperr.KindTooLarge, "ai_skill_too_large",
		"a skill is at most 20 MB, and 64 MB or 1000 files unpacked")
	// ErrSkillBuiltIn refuses the removal of the docs skill, and
	// ErrSkillNameBuiltIn an upload that takes its name.
	ErrSkillBuiltIn     = apperr.New(apperr.KindConflict, "ai_skill_built_in", "the skill is built in")
	ErrSkillNameBuiltIn = apperr.New(apperr.KindInvalid, "ai_skill_built_in", "the name is a built-in skill's")
	ErrSkillListFull    = apperr.New(apperr.KindInvalid, "ai_skill_list_full",
		"the agent's skills would go past its skill list's 8 KB")
	// ErrSkillsOnly refuses a question that only chooses skills.
	ErrSkillsOnly = apperr.New(apperr.KindInvalid, "agent_input_rejected",
		"write a question after the skill you chose")
)
