package service

import (
	"strings"
	"testing"
)

// A result's host is reached on 443 and 80, or on the one of them its URL
// names; another port, or a URL that is no web page, adds nothing.
func TestWebHosts(t *testing.T) {
	t.Parallel()
	h := newWebHosts()
	for _, raw := range []string{"https://GHTK.vn/tet", "http://files.example.net:8443/a", "https://ghn.vn:443/x", "ftp://ftp.example.org/x", "https://user@evil.example/", "/relative"} {
		if u, ok := webURL(raw); ok {
			h.add(u)
		}
	}
	for _, c := range []struct {
		host string
		port int
		want bool
	}{
		{"ghtk.vn", 443, true},
		{"ghtk.vn", 80, true},
		{"ghtk.vn", 8443, false},
		{"ghn.vn", 443, true},
		{"ghn.vn", 80, false},
		{"files.example.net", 8443, false},
		{"files.example.net", 443, false},
		{"ftp.example.org", 443, false},
		{"evil.example", 443, false},
		{"www.ghtk.vn", 443, false},
	} {
		if got := h.has(c.host, c.port); got != c.want {
			t.Errorf("%s:%d: got %v", c.host, c.port, got)
		}
	}
	var none *webHosts
	if none.has("ghtk.vn", 443) {
		t.Error("a run without web search holds a host")
	}
}

// A personal value in public text becomes a mark of its kind, with no
// name; a text with none stays as it is.
func TestMaskPersonal(t *testing.T) {
	t.Parallel()
	in := `{"results":[{"title":"Liên hệ","snippet":"Gửi về cskh@ghtk.vn hoặc gọi 0912345678"}]}`
	got := string(maskPersonal([]byte(in)))
	if strings.Contains(got, "cskh@ghtk.vn") || strings.Contains(got, "0912345678") ||
		!strings.Contains(got, "[hidden: EMAIL]") || !strings.Contains(got, "[hidden: PHONE]") {
		t.Errorf("masked %s", got)
	}
	if plain := `{"results":[]}`; string(maskPersonal([]byte(plain))) != plain {
		t.Error("a text without personal data changed")
	}
}

func TestClip(t *testing.T) {
	t.Parallel()
	if got := clip("  Lịch nghỉ Tết  ", 20); got != "Lịch nghỉ Tết" {
		t.Errorf("short: %q", got)
	}
	if got := clip(strings.Repeat("ạ", 10), 5); got != "ạạạạ…" {
		t.Errorf("cut: %q", got)
	}
}
