package service

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/den-agent/den/api"
	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
)

// workspaceBatch is how many versions the workspace sweep deletes at once.
const workspaceBatch = 100

// workspaceKey is the object a version of a conversation's workspace is.
func workspaceKey(conversation, version uuid.UUID) string {
	return "agent/workspaces/" + conversation.String() + "/" + version.String() + ".tar.zst"
}

// workspaceOf is the workspace a turn of conversation starts from and
// saves as, with URLs signed for the runtime: the newest saved version, if
// any, and a new version saved until deadline passes, with some grace.
func (s *Agent) workspaceOf(ctx context.Context, conversation uuid.UUID, deadline time.Time) (*api.Workspace, error) {
	ws := &api.Workspace{}
	latest, err := s.d.Workspaces.LatestWorkspace(ctx, conversation)
	switch {
	case errors.Is(err, repository.ErrNotFound):
	case err != nil:
		return nil, fmt.Errorf("read the conversation's workspace: %w", err)
	default:
		u, signErr := s.d.Objects.PresignInternalGet(ctx, latest.ObjectKey, domain.WorkspaceURLFor)
		if signErr != nil {
			return nil, fmt.Errorf("presign the workspace's get: %w", signErr)
		}
		ws.From = &api.WorkspaceVersion{Version: latest.Version.String(), URL: u}
	}
	next := uuid.NewV7()
	ttl := time.Until(deadline) + domain.WorkspaceSaveGrace
	u, err := s.d.Objects.PresignInternalPut(ctx, workspaceKey(conversation, next), ttl)
	if err != nil {
		return nil, fmt.Errorf("presign the workspace's put: %w", err)
	}
	ws.To = &api.WorkspaceVersion{Version: next.String(), URL: u}
	return ws, nil
}

// savedWorkspace stores the version a turn's run saved, and deletes the
// conversation's versions past WorkspacesKept. A run that saved none, or
// another than it was given, stores nothing.
func (s *Agent) savedWorkspace(ctx context.Context, conversation uuid.UUID, given *api.Workspace, res api.TurnResult) {
	if given == nil || given.To == nil || res.Workspace == nil || res.WorkspaceError != "" || res.Workspace.Version != given.To.Version {
		return
	}
	version, err := uuid.Parse(res.Workspace.Version)
	if err != nil {
		return
	}
	keys, err := s.d.Workspaces.AddWorkspace(ctx, repository.Workspace{
		Version: version, ConversationID: &conversation, ObjectKey: workspaceKey(conversation, version),
		Bytes: res.Workspace.Bytes, SavedAt: s.d.Now().UTC().Truncate(time.Microsecond),
	}, domain.WorkspacesKept)
	if err != nil {
		s.d.Log.WarnContext(ctx, "agent: store a saved workspace", "conversation_id", conversation, "err", err)
		return
	}
	s.deleteObjects(ctx, keys, "an old workspace")
}

// SweepWorkspaces deletes the versions no conversation holds, and those of
// conversations idle for WorkspaceKeptFor, with their objects.
func (s *Agent) SweepWorkspaces(ctx context.Context) error {
	before := s.d.Now().Add(-domain.WorkspaceKeptFor)
	for {
		keys, err := s.d.Workspaces.DeleteLooseWorkspaces(ctx, before, workspaceBatch)
		if err != nil {
			return fmt.Errorf("sweep the agent's workspaces: %w", err)
		}
		s.deleteObjects(ctx, keys, "a loose workspace")
		if len(keys) < workspaceBatch {
			return nil
		}
	}
}

// deleteObjects deletes objects whose rows are gone; one that fails stays
// in the store and is logged.
func (s *Agent) deleteObjects(ctx context.Context, keys []string, what string) {
	for _, key := range keys {
		if err := s.d.Objects.Delete(ctx, key); err != nil {
			s.d.Log.WarnContext(ctx, "agent: delete "+what, "key", key, "err", err)
		}
	}
}
