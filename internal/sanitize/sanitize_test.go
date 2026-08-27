package sanitize

import (
	"regexp"
	"testing"
)

func TestMaskRestore(t *testing.T) {
	phone := regexp.MustCompile(`1[3-9]\d{9}`)
	rules := []Rule{{Name: "phone", Pattern: phone, PatternStr: phone.String()}}

	m := NewMap()
	in := "我的号码 13800138000 和 13912345678 都要保密"
	masked := m.Mask(rules, in)
	if masked == in {
		t.Fatalf("expected masking to change input, got %q", masked)
	}
	if regexp.MustCompile(`1[3-9]\d{9}`).MatchString(masked) {
		t.Fatalf("masked text still contains a real phone number: %q", masked)
	}

	restored := m.Restore(masked)
	if restored != in {
		t.Fatalf("restore mismatch:\n got %q\nwant %q", restored, in)
	}
}

func TestMaskRestoreUnchangedWhenNoMatch(t *testing.T) {
	rules := []Rule{{Name: "phone", Pattern: regexp.MustCompile(`1[3-9]\d{9}`), PatternStr: "x"}}
	m := NewMap()
	s := "hello world"
	if got := m.Mask(rules, s); got != s {
		t.Fatalf("unexpected mask: %q", got)
	}
	if got := m.Restore(s); got != s {
		t.Fatalf("unexpected restore: %q", got)
	}
}

func TestFixedReplace(t *testing.T) {
	rules := []Rule{{Name: "key", Pattern: regexp.MustCompile(`sk-[A-Za-z0-9]+`), PatternStr: "x", Replace: "{REDACTED}"}}
	m := NewMap()
	in := "token sk-abc123 here"
	masked := m.Mask(rules, in)
	if masked != "token {REDACTED} here" {
		t.Fatalf("fixed replace mismatch: %q", masked)
	}
	if got := m.Restore(masked); got != in {
		t.Fatalf("restore should recover original: got %q", got)
	}
}
