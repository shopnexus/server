package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	consoledomain "github.com/shopnexus/server/internal/console/domain"
)

type agentFile struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

// pngBytes is a 1x1 PNG.
var pngBytes = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89" +
	"\x00\x00\x00\rIDATx\x9cc\xf8\x0f\x00\x00\x01\x01\x00\x05\x18\xd8N\x00\x00\x00\x00IEND\xaeB`\x82")

// uploadAgentFile sends a file's bytes as s.
func uploadAgentFile(t *testing.T, s consoleSession, name string, body []byte) Response {
	t.Helper()
	return consoleCall(t, s, "POST", agentPath+"/files?name="+url.QueryEscape(name), raw{"application/octet-stream", string(body)})
}

// fetched reads what an attachment's URL serves, as the runtime would.
func fetched(t *testing.T, raw string) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, raw, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("fetch an attachment: %d %v %s", resp.StatusCode, err, b)
	}
	return b
}

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// A member attaches files to a question and to a steer; the runtime
// fetches each from the object store, and anyone who may open the
// conversation downloads them. An unsent file is its uploader's alone.
// UC-MOD-08 A7, E10.
func TestConsoleAgentFiles(t *testing.T) {
	t.Parallel()
	lan := signInMember(t, consoledomain.RoleModerator)
	minh := signInMember(t, consoledomain.RoleAdmin)
	other := signInMember(t, consoledomain.RoleModerator)

	photo := expect[agentFile](t, uploadAgentFile(t, lan, `C:\Users\lan\receipt.png`, pngBytes), 201)
	if photo.Name != "receipt.png" || photo.ContentType != "image/png" || photo.Size != int64(len(pngBytes)) {
		t.Fatalf("uploaded %+v", photo)
	}
	notes := []byte("Đơn SN-4821: khách báo thiếu hàng.\n")
	text := expect[agentFile](t, uploadAgentFile(t, lan, "notes.txt", notes), 201)
	check(t, "a file without a name", consoleCall(t, lan, "POST", agentPath+"/files", raw{"application/octet-stream", "x"}), 400, "")
	check(t, "an empty file", uploadAgentFile(t, lan, "empty.txt", nil), 422, "agent_file_empty")
	check(t, "a file over 20 MB", uploadAgentFile(t, lan, "big.bin", make([]byte, 20<<20+1)), 413, "agent_file_too_large")
	expectStatus(t, uploadAgentFile(t, consoleSession{}, "a.txt", []byte("a")), 401)

	// An unsent file is its uploader's: another member finds nothing.
	got := consoleCall(t, lan, "GET", agentPath+"/files/"+photo.ID, nil)
	expectStatus(t, got, 200)
	if !bytes.Equal(got.Body, pngBytes) || got.Header.Get("Content-Type") != "image/png" ||
		!strings.HasPrefix(got.Header.Get("Content-Disposition"), "inline") || got.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("the photo: %v", got.Header)
	}
	check(t, "another member's unsent file", consoleCall(t, other, "GET", agentPath+"/files/"+photo.ID, nil), 404, "agent_file_not_found")
	expectStatus(t, consoleCall(t, consoleSession{}, "GET", agentPath+"/files/"+photo.ID, nil), 401)

	// A question takes the files; the runtime gets each at a URL it can
	// fetch, with its digest, and the message keeps them in its meta.
	conversation := newConversation(t, lan)
	turns := agentPath + "/conversations/" + conversation.ID + "/turns"
	check(t, "another member's file", consoleCall(t, other, "POST", agentPath+"/conversations/"+newConversation(t, other).ID+"/turns",
		map[string]any{"text": "?", "files": []string{photo.ID}}), 422, "agent_files_invalid")
	started := expect[agentTurnStarted](t, consoleCall(t, lan, "POST", turns,
		map[string]any{"text": "Xem giúp hoá đơn này.", "files": []string{photo.ID, text.ID}}), 202)
	waitTurn(t, lan, started.TurnID)
	sent := agentStub.ran(started.TurnID)
	if len(sent.Attachments) != 2 || sent.Attachments[0].Name != "receipt.png" || sent.Attachments[1].Name != "notes.txt" ||
		sent.Attachments[0].Digest != digestOf(pngBytes) || sent.Attachments[1].Digest != digestOf(notes) {
		t.Fatalf("the runtime got %+v", sent.Attachments)
	}
	if b := fetched(t, sent.Attachments[1].URL); !bytes.Equal(b, notes) {
		t.Fatalf("the runtime fetched %q", b)
	}
	if !sent.Vision {
		t.Error("the Console assistant's model sees images, but the turn says it does not")
	}
	check(t, "a file sent before", consoleCall(t, lan, "POST", turns, map[string]any{"text": "?", "files": []string{photo.ID}}), 422,
		"agent_files_invalid")
	check(t, "delete a file sent", consoleCall(t, lan, "DELETE", agentPath+"/files/"+photo.ID, nil), 409, "agent_file_sent")

	// Anyone who may open the conversation may download its files; a
	// file that is not an image comes as an attachment.
	account, _ := newAccount(t)
	shared := newConversation(t, lan, "account", account.Account.ID)
	held := hold(t, lan, shared.ID)
	steered := expect[agentFile](t, uploadAgentFile(t, lan, "list.csv", []byte("sku,qty\nTS-07,3\n")), 201)
	check(t, "a steer with a file of another's", control(t, lan, held.TurnID, "steer",
		map[string]any{"text": "?", "files": []string{expect[agentFile](t, uploadAgentFile(t, other, "x.txt", []byte("x")), 201).ID}}), 422,
		"agent_files_invalid")
	expect[agentTurnState](t, control(t, lan, held.TurnID, "steer", map[string]any{"text": "Dùng danh sách này.", "files": []string{steered.ID}}), 202)
	expect[agentTurnState](t, control(t, lan, held.TurnID, "stop", nil), 202)
	waitTurn(t, lan, held.TurnID)
	steers := agentStub.ran(held.TurnID).Steers
	if len(steers) != 1 || len(steers[0].Attachments) != 1 || steers[0].Attachments[0].Name != "list.csv" ||
		!strings.Contains(string(steers[0].Meta), steered.ID) {
		t.Fatalf("the steers %+v", steers)
	}
	detail := expect[struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
			Notice  bool   `json:"notice"`
			Meta    struct {
				Files []agentFile `json:"files"`
			} `json:"meta"`
		} `json:"messages"`
	}](t, consoleCall(t, minh, "GET", agentPath+"/conversations/"+shared.ID, nil), 200)
	var withFile, notices int
	for _, m := range detail.Messages {
		if len(m.Meta.Files) == 1 && m.Meta.Files[0].ID == steered.ID && m.Content == "Dùng danh sách này." {
			withFile++
		}
		if m.Notice {
			notices++
		}
	}
	if withFile != 1 || notices != 1 {
		t.Fatalf("the shared conversation's messages: %+v", detail.Messages)
	}
	csv := consoleCall(t, minh, "GET", agentPath+"/files/"+steered.ID, nil)
	expectStatus(t, csv, 200)
	if csv.Header.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(csv.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("a file not an image: %v", csv.Header)
	}
	check(t, "a file of a member's own conversation", consoleCall(t, minh, "GET", agentPath+"/files/"+photo.ID, nil), 404,
		"agent_file_not_found")

	// The uploader deletes a file not sent; one deleted is gone.
	loose := expect[agentFile](t, uploadAgentFile(t, lan, "draft.txt", []byte("draft")), 201)
	check(t, "delete another's file", consoleCall(t, other, "DELETE", agentPath+"/files/"+loose.ID, nil), 404, "agent_file_not_found")
	expectStatus(t, consoleCall(t, consoleSession{}, "DELETE", agentPath+"/files/"+loose.ID, nil), 401)
	expectStatus(t, consoleCall(t, lan, "DELETE", agentPath+"/files/"+loose.ID, nil), 204)
	check(t, "a deleted file", consoleCall(t, lan, "GET", agentPath+"/files/"+loose.ID, nil), 404, "agent_file_not_found")

	// A conversation deleted takes its files with it.
	expectStatus(t, consoleCall(t, lan, "DELETE", agentPath+"/conversations/"+conversation.ID, nil), 204)
	check(t, "a file of a deleted conversation", consoleCall(t, lan, "GET", agentPath+"/files/"+text.ID, nil), 404,
		"agent_file_not_found")
}
