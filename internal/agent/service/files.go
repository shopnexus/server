package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode"
	"uuid"

	"github.com/den-agent/den/api"

	"github.com/shopnexus/server/internal/agent/domain"
	"github.com/shopnexus/server/internal/agent/repository"
	"github.com/shopnexus/server/internal/platform/apperr"
	"github.com/shopnexus/server/internal/platform/authn"
)

const (
	// fileURLFor is how long the runtime may fetch a message's files: a
	// steer's wait for the step that runs to end.
	fileURLFor = 15 * time.Minute
	// fileBatch is how many loose files a sweep deletes at a time.
	fileBatch = 100
	// sniffBytes is how much of a file its type is told from.
	sniffBytes = 512
)

// UploadFile stores the file under a key of its own, private, and its
// row once the bytes are in. Its type is told from its first bytes, the
// name only naming an office or text type within what the bytes show.
func (s *Agent) UploadFile(ctx context.Context, caller authn.ConsoleMember, name string, body io.Reader, size int64) (domain.File, error) {
	switch {
	case size > domain.MaxFileBytes:
		return domain.File{}, domain.ErrFileTooLarge
	case size == 0:
		return domain.File{}, domain.ErrFileEmpty
	case size < 0:
		return domain.File{}, domain.ErrRequestInvalid.WithField("Content-Length", apperr.Required, "required")
	}
	name = fileName(name)
	if name == "" {
		return domain.File{}, domain.ErrRequestInvalid.WithField("name", apperr.Invalid, "has no letter a file can be named by")
	}
	head := make([]byte, min(size, sniffBytes))
	if _, err := io.ReadFull(body, head); err != nil {
		return domain.File{}, domain.ErrRequestInvalid.WithField("body", apperr.Invalid, "shorter than Content-Length").WithCause(err)
	}
	contentType := typeOf(name, head)
	h := sha256.New()
	id := uuid.NewV7()
	key := "agent-files/" + id.String()
	in := io.TeeReader(io.MultiReader(bytes.NewReader(head), body), h)
	if err := s.d.Objects.Put(ctx, key, contentType, in, size); err != nil {
		return domain.File{}, fmt.Errorf("store the file: %w", err)
	}
	row := repository.File{
		ID: id, MemberID: caller.MemberID, Name: name, ContentType: contentType, Size: size, SHA256: h.Sum(nil),
		ObjectKey: key, CreatedAt: s.d.Now().UTC().Truncate(time.Microsecond),
	}
	if err := s.d.Files.AddFile(ctx, row); err != nil {
		if delErr := s.d.Objects.Delete(context.WithoutCancel(ctx), key); delErr != nil {
			s.d.Log.WarnContext(ctx, "agent: delete a file whose row was not stored", "key", key, "err", delErr)
		}
		return domain.File{}, fmt.Errorf("record the file: %w", err)
	}
	return fileView(row), nil
}

// fileName is the last part of the name a device gave, with no control
// characters; "" if nothing is left.
func fileName(name string) string {
	name = path.Base(strings.ReplaceAll(name, `\`, "/"))
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == unicode.ReplacementChar {
			return '_'
		}
		return r
	}, name)
	if name = strings.TrimSpace(name); name == "." || name == "/" {
		return ""
	}
	return name
}

// typeOf is a file's type told from its first bytes. A zip or plain text
// takes the office or text type its name's extension says, which the
// bytes cannot show; nothing else trusts the name.
func typeOf(name string, head []byte) string {
	sniffed, _, _ := strings.Cut(http.DetectContentType(head), ";")
	byName, ok := namedTypes[sniffed][strings.ToLower(path.Ext(name))]
	if ok {
		return byName
	}
	return sniffed
}

// namedTypes are the types a name may give a zip or plain text.
var namedTypes = map[string]map[string]string{
	"application/zip": {
		".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
		".odt":  "application/vnd.oasis.opendocument.text",
		".ods":  "application/vnd.oasis.opendocument.spreadsheet",
		".odp":  "application/vnd.oasis.opendocument.presentation",
	},
	"text/plain": {
		".csv":  "text/csv",
		".tsv":  "text/tab-separated-values",
		".md":   "text/markdown",
		".json": "application/json",
	},
}

func fileView(f repository.File) domain.File {
	return domain.File{ID: f.ID, Name: f.Name, ContentType: f.ContentType, Size: f.Size, CreatedAt: f.CreatedAt}
}

// OpenFile is a file of a conversation caller may open, or caller's own
// one no message named.
func (s *Agent) OpenFile(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) (domain.File, io.ReadCloser, error) {
	f, err := s.d.Files.File(ctx, id)
	if errors.Is(err, repository.ErrNotFound) {
		return domain.File{}, nil, domain.ErrFileNotFound
	}
	if err != nil {
		return domain.File{}, nil, fmt.Errorf("read the file: %w", err)
	}
	switch {
	case f.SentAt == nil && f.MemberID == caller.MemberID:
	case f.ConversationID != nil:
		if _, err = s.visibleConversation(ctx, caller, *f.ConversationID); errors.Is(err, domain.ErrConversationNotFound) {
			return domain.File{}, nil, domain.ErrFileNotFound
		} else if err != nil {
			return domain.File{}, nil, err
		}
	default: // another member's unsent file, or one whose conversation is gone
		return domain.File{}, nil, domain.ErrFileNotFound
	}
	body, err := s.d.Objects.Get(ctx, f.ObjectKey)
	if err != nil {
		return domain.File{}, nil, fmt.Errorf("read the file's bytes: %w", err)
	}
	return fileView(f), body, nil
}

// DeleteFile deletes caller's file no message named, row first, so the
// file is gone even if its bytes stay behind.
func (s *Agent) DeleteFile(ctx context.Context, caller authn.ConsoleMember, id uuid.UUID) error {
	f, err := s.d.Files.DeleteUnsentFile(ctx, caller.MemberID, id)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return domain.ErrFileNotFound
	case errors.Is(err, repository.ErrSent):
		return domain.ErrFileSent
	case err != nil:
		return fmt.Errorf("delete the file: %w", err)
	}
	if err = s.d.Objects.Delete(ctx, f.ObjectKey); err != nil {
		s.d.Log.WarnContext(ctx, "agent: delete a file's bytes", "key", f.ObjectKey, "err", err)
	}
	return nil
}

// SweepFiles deletes loose files in batches, their rows first; bytes
// that fail to delete are logged and stay behind.
func (s *Agent) SweepFiles(ctx context.Context) error {
	before := s.d.Now().Add(-domain.UnsentFileKeptFor)
	for {
		keys, err := s.d.Files.DeleteLooseFiles(ctx, before, fileBatch)
		if err != nil {
			return fmt.Errorf("sweep the agent's files: %w", err)
		}
		for _, key := range keys {
			if err = s.d.Objects.Delete(ctx, key); err != nil {
				s.d.Log.WarnContext(ctx, "agent: delete a loose file's bytes", "key", key, "err", err)
			}
		}
		if len(keys) < fileBatch {
			return nil
		}
	}
}

// attached is what a message's files give its turn or steer: the
// runtime's attachments and the meta the message keeps.
type attached struct {
	ids         []uuid.UUID
	attachments []api.Attachment
	meta        *domain.Meta
}

// attach claims caller's files ids for conversation, as a message's, and
// presigns each for the runtime. The ids are caller's unsent files, at
// most domain.MaxMessageFileBytes in all, or nothing is claimed. A message
// with no files gets the zero attached.
func (s *Agent) attach(ctx context.Context, caller authn.ConsoleMember, conversation uuid.UUID, ids []uuid.UUID, at time.Time) (attached, error) {
	if len(ids) == 0 {
		return attached{}, nil
	}
	if len(ids) > domain.MaxMessageFiles {
		return attached{}, domain.ErrFilesInvalid
	}
	files, err := s.d.Files.ClaimFiles(ctx, caller.MemberID, conversation, ids, at)
	if errors.Is(err, repository.ErrNotFound) {
		return attached{}, domain.ErrFilesInvalid
	}
	if err != nil {
		return attached{}, fmt.Errorf("claim the message's files: %w", err)
	}
	out := attached{ids: ids, meta: &domain.Meta{}}
	var total int64
	for i := range files {
		f := &files[i]
		total += f.Size
		url, presignErr := s.d.Objects.PresignInternalGet(ctx, f.ObjectKey, fileURLFor)
		if presignErr != nil {
			err = fmt.Errorf("presign a message's file: %w", presignErr)
			break
		}
		out.attachments = append(out.attachments, api.Attachment{
			Name: f.Name, URL: url, Digest: "sha256:" + hex.EncodeToString(f.SHA256),
		})
		out.meta.Files = append(out.meta.Files, fileView(*f))
	}
	if err == nil && total > domain.MaxMessageFileBytes {
		err = domain.ErrFilesInvalid
	}
	if err != nil {
		s.release(ctx, out)
		return attached{}, err
	}
	return out, nil
}

// release gives back the files of a message that was not sent.
func (s *Agent) release(ctx context.Context, a attached) {
	if len(a.ids) == 0 {
		return
	}
	if err := s.d.Files.ReleaseFiles(context.WithoutCancel(ctx), a.ids); err != nil {
		s.d.Log.WarnContext(ctx, "agent: give back the files of a message not sent", "err", err)
	}
}
