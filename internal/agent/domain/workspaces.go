package domain

import "time"

// The saved workspaces of the console agent's conversations: the files the
// agent leaves between turns, which the server keeps and the runtime
// fetches and saves through URLs the server signs.
const (
	// WorkspacesKept is how many versions of a conversation's workspace
	// are kept: the newest, and the one before it.
	WorkspacesKept = 2
	// WorkspaceKeptFor is how long a conversation's workspace outlives its
	// last saved turn.
	WorkspaceKeptFor = 30 * 24 * time.Hour
	// WorkspaceURLFor is how long a turn's GET of its workspace is valid:
	// the runtime fetches it as the turn starts.
	WorkspaceURLFor = 15 * time.Minute
	// WorkspaceSaveGrace is how long past a turn's deadline its PUT is
	// valid: the runtime saves the workspace once the turn ends.
	WorkspaceSaveGrace = 15 * time.Minute
)
