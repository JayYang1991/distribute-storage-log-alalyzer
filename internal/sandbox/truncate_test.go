package sandbox

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateStringUTF8Safe(t *testing.T) {
	if got := truncateString("abcdef", 0); got != "" {
		t.Fatalf("max=0: got %q, want empty string", got)
	}
	if got := truncateString("abcdef", -5); got != "" {
		t.Fatalf("max<0: got %q, want empty string", got)
	}
	if got := truncateString("hello", 10); got != "hello" {
		t.Fatalf("short string changed: got %q", got)
	}
	// Each Chinese rune is 3 bytes; cutting at byte 4 or 5 must back up to byte 3.
	in := "存储节点异常日志"
	for _, limit := range []int{4, 5, 7, 8} {
		got := truncateString(in, limit)
		if !utf8.ValidString(got) {
			t.Fatalf("truncateString(%q, %d) produced invalid UTF-8: %q", in, limit, got)
		}
		if !strings.HasSuffix(got, "...") {
			t.Fatalf("truncateString(%q, %d) missing ellipsis: %q", in, limit, got)
		}
	}
	if got := truncateString(in, 4); got != "存..." {
		t.Fatalf("expected %q, got %q", "存...", got)
	}
}
