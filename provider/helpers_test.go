package homelab

import (
	"testing"
)

// The write reads its bytes from stdin; the chained commands follow it, and no content is in the
// command at all.
func TestWriteFromStdin(t *testing.T) {
	if got := writeFromStdin("'/a b'", "chmod 0644 '/a b'"); got != "cat > '/a b' && chmod 0644 '/a b'" {
		t.Errorf("%q", got)
	}
	if got := writeFromStdin(`"$staging"`); got != `cat > "$staging"` {
		t.Errorf("%q", got)
	}
}

// JSON.stringify, checked against what node prints for the same strings; a literal backslash-u in
// an anchor stays escaped (review of #98).
func TestJSONString(t *testing.T) {
	cases := [][2]string{
		{"case $- in", "\"case $- in\""},
		{"a\\u2028b", "\"a\\\\u2028b\""},
		{"a\u2028b", "\"a\u2028b\""},
		{"q\"\\\n\t\x01<>&", "\"q\\\"\\\\\\n\\t\\u0001<>&\""},
	}
	for _, c := range cases {
		if got := jsonString(c[0]); got != c[1] {
			t.Errorf("jsonString(%q) = %s, want %s", c[0], got, c[1])
		}
	}
}
