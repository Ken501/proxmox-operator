package controller

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestList(t *testing.T) {
	var items []string
	for i := range 12 {
		items = append(items, fmt.Sprint(i))
	}
	for n, want := range map[int]string{0: "", 1: "0", 10: "0, 1, 2, 3, 4, 5, 6, 7, 8, 9", 12: "0, 1, 2, 3, 4, 5, 6, 7, 8, 9, and 2 more"} {
		if got := list(items[:n], ", "); got != want {
			t.Errorf("list of %d = %q, want %q", n, got, want)
		}
	}
}

func TestShorten(t *testing.T) {
	if got := shorten("short", 5); got != "short" {
		t.Errorf("shorten = %q, want it unchanged", got)
	}
	long := strings.Repeat("aé日", 100)
	for n := 10; n < 20; n++ {
		if got := shorten(long, n); len(got) > n || len(got) < n-3 || !utf8.ValidString(got) || !strings.HasSuffix(got, "…") {
			t.Errorf("shorten to %d = %q (%d bytes)", n, got, len(got))
		}
	}
}
