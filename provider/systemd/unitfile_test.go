package systemd

import (
	"strings"
	"testing"
)

func TestEquivalentUnitFiles(t *testing.T) {
	const base = "[Service]\nExecStart=/bin/echo hello\n"
	const continued = "[Service]\nExecStart=/bin/echo\\\nhello\n"
	const escaped = "[Service]\nExecStart=/bin/echo \\\\\n[Install]\nWantedBy=default.target\n"
	for _, tc := range []struct {
		name, before, after string
		equivalent          bool
	}{
		{"line endings", base, strings.ReplaceAll(base, "\n", "\r\n"), true},
		{"missing final newline", base, strings.TrimSuffix(base, "\n"), true},
		{"backslash becomes one space", base, continued, true},
		{"comment does not continue", base, "; ignored \\\n" + base, true},
		{"escaped backslash ends the directive", escaped, strings.Replace(escaped, "[Install]", "\n[Install]", 1), true},
		{"spaces within joined value", continued, strings.Replace(continued, "hello", "  hello", 1), false},
		{"space inside quotes", base + "Environment=\"A=one \"\n", base + "Environment=\"A=one\"\n", false},
		{"repeated assignment", base + "Environment=A=one\nEnvironment=A=two\n", base + "Environment=A=two\n", false},
		{"unsupported delimiters", base, "# comment\x00" + base, false},
		{"invalid UTF-8", base, "# \xff\n" + base, false},
		{"byte order mark", base, "\ufeff" + base, false},
		{"unfinished continuation", continued + "Foo=bar\\\n", continued + "Foo=bar\\\n# comment\n", false},
		{"overlong comment", base, "#" + strings.Repeat("a", 1<<20) + "\n" + base, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := EquivalentUnitFiles(tc.before, tc.after); got != tc.equivalent {
				t.Errorf("EquivalentUnitFiles = %t, want %t", got, tc.equivalent)
			}
		})
	}
}
