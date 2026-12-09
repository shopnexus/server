package e2e

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	consoledomain "github.com/shopnexus/server/internal/console/domain"
)

// sendCall makes a call of files send in turn's held run, of a file at
// path with body as its bytes.
func sendCall(t *testing.T, turn, path string, body []byte, size int64, name string) stubResult {
	t.Helper()
	return sendAs(t, turn, "", stubFile{path: path, body: body, size: size}, name)
}

// sendAs is sendCall of f as call callID, "" for a new call.
func sendAs(t *testing.T, turn, callID string, f stubFile, name string) stubResult {
	t.Helper()
	extra := map[string]any{}
	if name != "" {
		extra["name"] = name
	}
	res, ok := agentStub.callWithFile(turn, callID, "files", "send", "file", f, extra)
	if !ok {
		t.Fatalf("turn %s took no files call", turn)
	}
	return res
}

// xlsxBytes is a zip, as an office file is, of one part.
func xlsxBytes(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, err := z.Create("[Content_Types].xml")
	if err == nil {
		_, err = w.Write([]byte(`<?xml version="1.0"?><Types/>`))
	}
	if err != nil || z.Close() != nil {
		t.Fatalf("make a zip: %v", err)
	}
	return b.Bytes()
}

// The agent sends the member files it made: each becomes a file of the
// conversation, named and typed as the member gets it, on the turn's
// stream and in the conversation's view, downloaded as an attachment is.
// A call run again sends its file once; bytes that miss their digest are
// not kept.
// What the agent sent stays the conversation's. UC-MOD-08.
func TestConsoleAgentSendsFiles(t *testing.T) {
	t.Parallel()
	lan := signInMember(t, consoledomain.RoleModerator)
	other := signInMember(t, consoledomain.RoleModerator)
	conv := newConversation(t, lan)

	held := hold(t, lan, conv.ID)
	if !agentStub.ran(held.TurnID).Sources["files"] {
		t.Fatalf("the turn's sources %v", agentStub.ran(held.TurnID).Sources)
	}
	csv := []byte("tháng,đơn\n11,1234\n")
	var got struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
		Type string `json:"type"`
	}
	res := sendCall(t, held.TurnID, "/workspace/out/orders.csv", csv, int64(len(csv)), "")
	if err := json.Unmarshal(res.Output, &got); err != nil || got.Name != "orders.csv" || got.Size != int64(len(csv)) || got.Type != "text/csv" {
		t.Fatalf("the csv sent: %+v %v", res, err)
	}
	// The call run again answers with its file, downloads nothing and
	// tells the stream again.
	again := sendAs(t, held.TurnID, res.CallID, stubFile{path: "/workspace/out/orders.csv", body: []byte("đổi"), size: 6}, "")
	if !bytes.Equal(again.Output, res.Output) || agentStub.downloads(conv.ID, res.CallID) != 1 {
		t.Fatalf("the csv's call run again: %+v, %d downloads", again, agentStub.downloads(conv.ID, res.CallID))
	}
	if res = sendAs(t, held.TurnID, "", stubFile{path: "/workspace/torn.csv", body: []byte("1,2\n"), size: 4, digest: digestOf([]byte("1,2,3\n"))},
		""); !strings.Contains(res.Error, "changed or broke") {
		t.Fatalf("a file whose bytes miss its digest: %+v", res)
	}
	xlsx := xlsxBytes(t)
	res = sendCall(t, held.TurnID, "/workspace/report.xlsx", xlsx, int64(len(xlsx)), "Báo cáo tháng 11")
	if err := json.Unmarshal(res.Output, &got); err != nil || got.Name != "Báo cáo tháng 11.xlsx" ||
		got.Type != "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet" {
		t.Fatalf("the workbook sent: %+v %v", res, err)
	}
	sendCall(t, held.TurnID, "/workspace/chart.png", pngBytes, int64(len(pngBytes)), "")
	if res = sendCall(t, held.TurnID, "/workspace/out", nil, 4096, ""); !strings.Contains(res.Error, "directory") {
		t.Fatalf("a directory sent: %+v", res)
	}
	if res = sendCall(t, held.TurnID, "/workspace/big.bin", []byte("x"), 50<<20+1, ""); !strings.Contains(res.Error, "50 MB") {
		t.Fatalf("a file over 50 MB sent: %+v", res)
	}
	if res = sendCall(t, held.TurnID, "/workspace/empty.txt", []byte{}, 0, ""); !strings.Contains(res.Error, "empty") {
		t.Fatalf("an empty file sent: %+v", res)
	}
	expectStatus(t, control(t, lan, held.TurnID, "stop", nil), http.StatusAccepted)
	turn := waitTurn(t, lan, held.TurnID)
	if events := string(consoleCall(t, lan, "GET", agentPath+"/turns/"+held.TurnID+"/events", nil).Body); strings.Count(events,
		`"type":"file.sent"`) != 4 {
		t.Errorf("the file events in %s", events)
	}
	if len(turn.Files) != 3 || turn.Files[0].Name != "orders.csv" || turn.Files[1].Name != "Báo cáo tháng 11.xlsx" ||
		turn.Files[2].ContentType != "image/png" {
		t.Fatalf("the turn's files %+v", turn.Files)
	}

	// A reload lists each turn's files; a turn that sent none has none.
	waitTurn(t, lan, ask(t, lan, conv.ID, "Cảm ơn").TurnID)
	detail := expect[struct {
		Turns []agentTurn `json:"turns"`
	}](t, consoleCall(t, lan, "GET", agentPath+"/conversations/"+conv.ID, nil), http.StatusOK)
	if len(detail.Turns) != 2 || len(detail.Turns[0].Files) != 3 || detail.Turns[0].Files[0].ID != turn.Files[0].ID ||
		len(detail.Turns[1].Files) != 0 {
		t.Fatalf("the conversation's turns %+v", detail.Turns)
	}

	// The member downloads them as attachments; an image comes inline.
	sheet := consoleCall(t, lan, "GET", agentPath+"/files/"+turn.Files[1].ID, nil)
	expectStatus(t, sheet, http.StatusOK)
	if !bytes.Equal(sheet.Body, xlsx) || sheet.Header.Get("Content-Type") != "application/octet-stream" ||
		!strings.Contains(sheet.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("the workbook downloaded: %v", sheet.Header)
	}
	if chart := consoleCall(t, lan, "GET", agentPath+"/files/"+turn.Files[2].ID, nil); chart.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("the chart downloaded: %v", chart.Header)
	}
	check(t, "a file of another member's conversation", consoleCall(t, other, "GET", agentPath+"/files/"+turn.Files[0].ID, nil),
		http.StatusNotFound, "agent_file_not_found")
	check(t, "delete a file the agent sent", consoleCall(t, lan, "DELETE", agentPath+"/files/"+turn.Files[0].ID, nil),
		http.StatusConflict, "agent_file_sent")
	check(t, "attach a file the agent sent", consoleCall(t, lan, "POST", agentPath+"/conversations/"+conv.ID+"/turns",
		map[string]any{"text": "?", "files": []string{turn.Files[0].ID}}), http.StatusUnprocessableEntity, "agent_files_invalid")

	// A conversation deleted takes them with it.
	expectStatus(t, consoleCall(t, lan, "DELETE", agentPath+"/conversations/"+conv.ID, nil), http.StatusNoContent)
	check(t, "a file of a deleted conversation", consoleCall(t, lan, "GET", agentPath+"/files/"+turn.Files[0].ID, nil),
		http.StatusNotFound, "agent_file_not_found")
}
