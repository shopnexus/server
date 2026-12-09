package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"path"
	"time"
	"uuid"

	"github.com/den-agent/den/client"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
)

// sendInput is files send's input: a file of the workspace and the name
// the member gets it by.
type sendInput struct {
	File client.File `json:"file"           jsonschema:"the file to send, such as /workspace/report.xlsx"`
	Name string      `json:"name,omitempty" jsonschema:"the name the staff member saves it as, such as Báo cáo tháng 11.xlsx; the file's own name when left out"`
}

// sentFile is what the model reads back of a file it sent.
type sentFile struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	Type string `json:"type"`
}

// filesSource is the files command, whose send runs a call of files
// send. It changes no data of the console, so every console agent has it.
func filesSource(send func(ctx context.Context, in sendInput) (sentFile, error)) *client.Source {
	return client.NewSource(domain.FilesSource, client.NewTool("send",
		"Send the staff member a file from the workspace; the console shows it under your answer, to download.", send,
		client.Description(fmt.Sprintf("The file is at most %d MB; send a directory as one archive.", domain.MaxSentFileBytes>>20))))
}

// sendFile runs a call of files send for a turn: it keeps the file in the
// object store as a file of the turn's conversation and tells the turn's
// stream. A run of a call that already sent its file sends nothing more.
// Its errors are what the model reads.
func (s *Agent) sendFile(ctx context.Context, t repository.Turn, in sendInput) (sentFile, error) {
	switch {
	case in.File.IsDir():
		return sentFile{}, errors.New("this is a directory: send one file, such as an archive of it")
	case in.File.Size > domain.MaxSentFileBytes:
		return sentFile{}, fmt.Errorf("the file is %.1f MB, over the %d MB a file sent may be", float64(in.File.Size)/(1<<20), domain.MaxSentFileBytes>>20)
	case in.File.Size == 0:
		return sentFile{}, errors.New("the file is empty")
	}
	name := fileName(path.Base(in.File.Path))
	if in.Name != "" {
		if name = fileName(in.Name); name != "" && path.Ext(name) == "" {
			name += path.Ext(in.File.Path)
		}
	}
	if name == "" {
		return sentFile{}, errors.New("name has no letter a file can be named by")
	}
	body, err := in.File.Open(ctx)
	if err != nil {
		return sentFile{}, fmt.Errorf("read the file: %w", err)
	}
	defer func() { _ = body.Close() }()
	head := make([]byte, min(in.File.Size, sniffBytes))
	if _, err = io.ReadFull(body, head); err != nil {
		return sentFile{}, fmt.Errorf("read the file: %w", err)
	}
	contentType := typeOf(name, head)
	h := sha256.New()
	id := uuid.NewV7()
	key := "agent-files/" + id.String()
	if err = s.d.Objects.Put(ctx, key, contentType, io.TeeReader(io.MultiReader(bytes.NewReader(head), body), h), in.File.Size); err != nil {
		s.d.Log.ErrorContext(ctx, "agent: store a file the agent sent", "turn_id", t.ID, "err", err)
		return sentFile{}, errors.New("the file was not sent: it could not be stored; try again later")
	}
	conversation := t.ConversationID
	stored, err := s.d.Files.AddSentFile(ctx, repository.File{
		ID: id, MemberID: t.MemberID, ConversationID: &conversation, Name: name, ContentType: contentType, Size: in.File.Size,
		SHA256: h.Sum(nil), ObjectKey: key, CreatedAt: s.d.Now().UTC().Truncate(time.Microsecond), TurnID: &t.ID,
		CallID: client.CallOf(ctx).ID,
	})
	if err != nil || stored.ID != id {
		if delErr := s.d.Objects.Delete(context.WithoutCancel(ctx), key); delErr != nil {
			s.d.Log.WarnContext(ctx, "agent: delete a sent file's bytes the row does not hold", "key", key, "err", delErr)
		}
	}
	if err != nil {
		s.d.Log.ErrorContext(ctx, "agent: record a file the agent sent", "turn_id", t.ID, "err", err)
		return sentFile{}, errors.New("the file was not sent: it could not be stored; try again later")
	}
	if stored.ID == id {
		s.emitEvent(ctx, t.ID, "file.sent", map[string]domain.File{"file": fileView(stored)})
	}
	return sentFile{Name: stored.Name, Size: stored.Size, Type: stored.ContentType}, nil
}
