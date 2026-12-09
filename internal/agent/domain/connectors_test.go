package domain_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/shopnexus/server/internal/agent/domain"
)

func TestSourceName(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"CRM": "crm", "Hỗ trợ khách hàng": "ho-tro-khach-hang", "Đơn  hàng (v2)": "don-hang-v2", "Linear.app": "linear-app",
		"2fa": "", "!!!": "", "": "", strings.Repeat("a", 70): strings.Repeat("a", 64),
		strings.Repeat("a", 63) + " b": strings.Repeat("a", 63),
	} {
		if got := domain.SourceName(name); got != want {
			t.Errorf("SourceName(%q) = %q, want %q", name, got, want)
		}
	}
	for _, src := range []string{"", "files", domain.ToolSource, "memory", "skills", "web"} {
		if err := domain.CheckSource(src); !errors.Is(err, domain.ErrConnectorInvalid) {
			t.Errorf("CheckSource(%q) = %v", src, err)
		}
	}
	if err := domain.CheckSource("crm"); err != nil {
		t.Errorf("CheckSource(crm) = %v", err)
	}
	for token, want := range map[string]string{"ab": "", "12345678901": "", "123456789012": "9012", "ááááááááđđđđ": "đđđđ"} {
		if got := domain.TokenHint(token); got != want {
			t.Errorf("TokenHint(%q) = %q, want %q", token, got, want)
		}
	}
	if err := domain.CheckURL("https://x.test/${HOME}"); !errors.Is(err, domain.ErrConnectorInvalid) {
		t.Errorf("CheckURL with ${ = %v", err)
	}
	if err := domain.CheckURL("https://x.test/$a{b}"); err != nil {
		t.Errorf("CheckURL = %v", err)
	}
}
