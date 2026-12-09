package domain

import (
	"time"
	"uuid"
)

// The files a member attaches to a message: each at most MaxFileBytes, a
// message's at most MaxMessageFiles and MaxMessageFileBytes in all, as the
// agent runtime takes them (api.MaxAttachments and its
// MAX_CALL_FILE_BYTES). One no message names is deleted after
// UnsentFileKeptFor.
const (
	MaxFileBytes        = 20 << 20
	MaxMessageFiles     = 10
	MaxMessageFileBytes = 64 << 20
	UnsentFileKeptFor   = 24 * time.Hour
)

// MaxSentFileBytes is the most a file the agent sends with files send
// (FilesSource) may be, within the runtime's MAX_CALL_FILE_BYTES.
const MaxSentFileBytes = 50 << 20

// FilesSource is the command a turn sends the member files with, in its
// sandbox: files send file=report.xlsx.
const FilesSource = "files"

// File is the AgentFile schema: a file a member attached, as a message's
// meta names it, or one the agent sent in a turn.
type File struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	ContentType string    `json:"content_type"`
	Size        int64     `json:"size"`
	CreatedAt   time.Time `json:"created_at"`
}

// Meta is the AgentMessageMeta schema: what the server keeps on a
// member's message beside what the model reads, as the agent runtime's
// agent.Message.Meta.
type Meta struct {
	Files []File `json:"files,omitempty"`
}

// Previewed says whether a file of contentType, told from its bytes, is
// an image the console may show inline.
func Previewed(contentType string) bool {
	switch contentType {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return true
	}
	return false
}
