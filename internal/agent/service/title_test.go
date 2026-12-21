package service

import "testing"

// A conversation opened from a record is titled with the record's name,
// not its link. UC-MOD-08.
func TestTitleOfRecordLink(t *testing.T) {
	t.Parallel()
	got := titleOf("[Phan Đức Thịnh](report:01a298f3-4e02-7944-a066-5a5c7630cb86) Vụ này có phải lừa đảo không?\nThêm")
	if got != "Phan Đức Thịnh Vụ này có phải lừa đảo không?" {
		t.Errorf("title %q", got)
	}
	if got := titleOf("Xem [tài liệu](https://example.com)"); got != "Xem [tài liệu](https://example.com)" {
		t.Errorf("web link title %q", got)
	}
}
