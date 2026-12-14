package output

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"
	"golang.org/x/text/width"
)

// Document writes a JSON value received from the platform as the command's
// result, without changing its structure or key order.
//
//   - json: one indented document; one line with compact.
//   - jsonl: one line.
func Document(raw []byte, compact bool) error {
	var buf bytes.Buffer
	var err error
	if compact || format == FormatJSONL {
		err = json.Compact(&buf, raw)
	} else {
		err = json.Indent(&buf, raw, "", "  ")
	}
	if err != nil {
		return err
	}
	buf.WriteByte('\n')
	_, err = stdout.Write(escapeControl(buf.Bytes()))
	return err
}

// escapeControl writes terminal control characters that JSON allows unescaped
// (DEL, C1 and bidirectional overrides) as \u escapes. Inside valid JSON they
// can only occur in strings, so the value does not change.
func escapeControl(b []byte) []byte {
	if !bytes.ContainsFunc(b, unsafeRune) {
		return b
	}
	var out bytes.Buffer
	for _, r := range string(b) {
		if unsafeRune(r) && r != '\n' {
			fmt.Fprintf(&out, `\u%04x`, r)
		} else {
			out.WriteRune(r)
		}
	}
	return out.Bytes()
}

// unsafeRune reports characters that can move the cursor, change colors or
// reorder text in a terminal.
func unsafeRune(r rune) bool {
	switch {
	case r == '\n':
		return false
	case r < 0x20, r >= 0x7f && r <= 0x9f:
		return true
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200e, r == 0x200f, r == 0x2028, r == 0x2029:
		return true
	}
	return false
}

// Clean makes text from the platform safe to print: control characters are
// dropped, so a log line or an alert title cannot drive the terminal.
// Newlines are kept.
func Clean(s string) string {
	if !strings.ContainsFunc(s, unsafeRune) && utf8.ValidString(s) {
		return s
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t':
			return ' '
		case unsafeRune(r):
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
}

// Line is Clean for a value that must stay on one line.
func Line(s string) string {
	return strings.Join(strings.Fields(Clean(s)), " ")
}

// Width is the number of terminal cells of s.
func Width(s string) int {
	n := 0
	for _, r := range s {
		n += runeWidth(r)
	}
	return n
}

func runeWidth(r rune) int {
	switch {
	case r >= 0x300 && r <= 0x36f, r == 0x200d, r >= 0xfe00 && r <= 0xfe0f:
		return 0
	case r >= 0x1f300 && r <= 0x1faff:
		return 2
	}
	switch width.LookupRune(r).Kind() {
	case width.EastAsianWide, width.EastAsianFullwidth:
		return 2
	}
	return 1
}

// Truncate shortens s to n cells, marking the cut.
func Truncate(s string, n int) string {
	if n <= 0 || Width(s) <= n {
		return s
	}
	used := 0
	for i, r := range s {
		if used+runeWidth(r) > n-1 {
			return s[:i] + "…"
		}
		used += runeWidth(r)
	}
	return s
}

// terminalWidth is the width of stdout, or 0 when it is not a terminal:
// piped output is never cut.
var terminalWidth = func() int {
	if w, ok := stdout.(redactingWriter); ok {
		if f, ok := w.w.(*os.File); ok {
			if n, _, err := term.GetSize(int(f.Fd())); err == nil {
				return n
			}
		}
	}
	return 0
}

// minFlexible is the narrowest the last column gets before lines wrap.
const minFlexible = 16

// Table prints aligned columns. The last column holds free text and is the
// only one shortened to fit a terminal; identifiers are always whole.
func Table(header []string, rows [][]string) error {
	widths := make([]int, len(header))
	for i, h := range header {
		widths[i] = Width(h)
	}
	for _, row := range rows {
		for i := range row {
			row[i] = Line(row[i])
			if row[i] == "" {
				row[i] = "-"
			}
			widths[i] = max(widths[i], Width(row[i]))
		}
	}
	last := len(header) - 1
	limit := 0
	if total := terminalWidth(); total > 0 && last >= 0 {
		used := 0
		for _, w := range widths[:last] {
			used += w + 2
		}
		limit = max(total-used, minFlexible)
	}
	var b strings.Builder
	line := func(cells []string) {
		for i, c := range cells {
			if i == last {
				b.WriteString(Truncate(c, limit))
				break
			}
			b.WriteString(c)
			b.WriteString(strings.Repeat(" ", widths[i]-Width(c)+2))
		}
		b.WriteByte('\n')
	}
	line(header)
	for _, row := range rows {
		line(row)
	}
	_, err := io.WriteString(stdout, b.String())
	return err
}

// Pair is one "Label: value" line.
type Pair struct{ Label, Value string }

// Pairs prints aligned "Label: value" lines, skipping empty values.
func Pairs(pairs ...Pair) {
	w := 0
	for _, p := range pairs {
		if p.Value != "" {
			w = max(w, Width(p.Label)+1)
		}
	}
	for _, p := range pairs {
		if p.Value == "" {
			continue
		}
		fmt.Fprintf(stdout, "%s:%s%s\n", p.Label, strings.Repeat(" ", w-Width(p.Label)), Line(p.Value))
	}
}
