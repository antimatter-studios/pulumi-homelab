package systemd

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// EquivalentUnitFiles reports whether two systemd unit files differ only in formatting or
// comments. It preserves sections, directive order, duplicate assignments, and value text.
// A comment that carries a SHA-256 digest is not cosmetic: programs write one so that the service
// restarts when a file it reads (firewall rules, a script, a config) changes.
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

// digestComment matches "sha256 <digest>" and "SHA-256: <digest>".
var digestComment = regexp.MustCompile(`(?i)\bsha-?256:?\s+[0-9a-f]{64}\b`)

func unitLines(text string) ([]string, bool) {
	// Unusual encodings and line delimiters can affect how systemd reads the file.
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if !utf8.ValidString(text) || strings.ContainsAny(text, "\x00\r\ufeff") {
		return nil, false
	}
	// The systemd config parser limits both physical and continued lines to LONG_LINE_MAX.
	const maxLine = 1 << 20
	var lines, digests []string
	var pending strings.Builder
	for line := range strings.SplitSeq(strings.TrimSuffix(text, "\n"), "\n") {
		if len(line) >= maxLine {
			return nil, false
		}
		trimmed := strings.TrimLeft(line, " \t")
		if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			if digest := digestComment.FindString(trimmed); digest != "" {
				digests = append(digests, digest)
			}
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
	return append(lines, digests...), pending.Len() == 0
}
