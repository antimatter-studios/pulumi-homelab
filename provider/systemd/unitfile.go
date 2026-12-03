package systemd

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// EquivalentUnitFiles reports whether two systemd unit files differ only in formatting or
// comments. It preserves sections, directive order, duplicate assignments, and value text.
func EquivalentUnitFiles(a, b string) bool {
	if a == b {
		return true
	}
	left, ok := unitLines(a)
	if !ok {
		return false
	}
	right, ok := unitLines(b)
	return ok && slices.Equal(left, right)
}

func unitLines(text string) ([]string, bool) {
	// Unusual encodings and line delimiters can affect how systemd reads the file.
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if !utf8.ValidString(text) || strings.ContainsAny(text, "\x00\r\ufeff") {
		return nil, false
	}
	// The systemd config parser limits both physical and continued lines to LONG_LINE_MAX.
	const maxLine = 1 << 20
	var lines []string
	var pending strings.Builder
	for line := range strings.SplitSeq(strings.TrimSuffix(text, "\n"), "\n") {
		if len(line) >= maxLine {
			return nil, false
		}
		trimmed := strings.TrimLeft(line, " \t")
		if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if pending.Len()+len(line) >= maxLine {
			return nil, false
		}

		// Check for an unescaped final backslash before trimming any whitespace.
		// Comments are skipped during a continuation, while a blank line ends it.
		backslashes := len(line) - len(strings.TrimRight(line, `\`))
		if backslashes%2 != 0 {
			pending.WriteString(line[:len(line)-1])
			pending.WriteByte(' ')
			continue
		}
		if pending.Len() != 0 {
			pending.WriteString(line)
			line = pending.String()
			pending.Reset()
		}
		if line = strings.TrimRight(line, " \t"); line != "" {
			lines = append(lines, line)
		}
	}
	return lines, pending.Len() == 0
}
