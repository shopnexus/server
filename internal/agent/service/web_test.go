package service

import (
	"strings"
	"testing"
)

// A result's host is reached on its own port, or on 443 and 80 when the
// URL names none; a URL that is no web page adds nothing.
func TestWebHosts(t *testing.T) {
	t.Parallel()
	h := newWebHosts()
	for _, u := range []string{"https://GHTK.vn/tet", "http://files.example.net:8443/a", "ftp://ftp.example.org/x", "https://user@evil.example/", "/relative"} {
		h.add(u)
	}
	for _, c := range []struct {
		host string
		port int
		want bool
	}{
		{"ghtk.vn", 443, true},
		{"ghtk.vn", 80, true},
		{"ghtk.vn", 8443, false},
		{"files.example.net", 8443, true},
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

func TestClip(t *testing.T) {
	t.Parallel()
	if got := clip("  Lịch nghỉ Tết  ", 20); got != "Lịch nghỉ Tết" {
		t.Errorf("short: %q", got)
	}
	if got := clip(strings.Repeat("ạ", 10), 5); got != "ạạạạ…" {
		t.Errorf("cut: %q", got)
	}
}
