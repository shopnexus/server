package service

import "testing"

// A file's type comes from its bytes; the name names only an office or
// text type within what the bytes show.
func TestTypeOf(t *testing.T) {
	t.Parallel()
	zip := []byte("PK\x03\x04rest")
	for _, c := range []struct {
		name string
		head []byte
		want string
	}{
		{"Report.XLSX", zip, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"},
		{"deck.pptx", zip, "application/vnd.openxmlformats-officedocument.presentationml.presentation"},
		{"bundle.zip", zip, "application/zip"},
		{"orders.csv", []byte("a,b\n1,2\n"), "text/csv"},
		{"page.html", []byte("a,b\n1,2\n"), "text/plain"},
		{"orders.csv", []byte("%PDF-1.7\n"), "application/pdf"},
		{"x.csv", []byte("<html><body>"), "text/html"},
	} {
		if got := typeOf(c.name, c.head); got != c.want {
			t.Errorf("typeOf(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}
