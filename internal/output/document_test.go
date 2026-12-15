package output

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func captureAll(t *testing.T) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	SetWriters(&b, &b)
	t.Cleanup(func() { SetWriters(os.Stdout, os.Stderr); SetJSON(false); terminalWidth = func() int { return 0 } })
	return &b
}

func TestDocumentEscapesTerminalControls(t *testing.T) {
	b := captureAll(t)
	SetJSON(true)
	in := "{\"b\":\"x\u009b31m‮text\u007f\",\"a\":1.50}"
	if err := Document([]byte(in), true); err != nil {
		t.Fatal(err)
	}
	if strings.ContainsFunc(b.String(), unsafeRune) {
		t.Errorf("control characters in %q", b)
	}
	var got, want map[string]any
	_ = json.Unmarshal(b.Bytes(), &got)
	_ = json.Unmarshal([]byte(in), &want)
	if got["b"] != want["b"] || !strings.HasPrefix(b.String(), `{"b":`) || !strings.Contains(b.String(), "1.50") {
		t.Errorf("value, order or number changed: %s", b)
	}
}

func TestCleanDropsEscapes(t *testing.T) {
	if got := Line("a\x1b[2J\tb\r\nc\xff"); got != "a[2J b c�" {
		t.Errorf("%q", got)
	}
}

func TestProject(t *testing.T) {
	got, err := Project([]byte(`{"z":1,"n":{"b":2,"a":3},"l":[{"x":1,"y":2},{"y":3}],"big":12345678901234567890}`),
		[]string{"big", "n.a", "l.x", "missing"})
	if err != nil || string(got) != `{"big":12345678901234567890,"n":{"a":3},"l":[{"x":1},{"x":null}],"missing":null}` {
		t.Errorf("%s %v", got, err)
	}
}

func TestTableFitsTheTerminalAndKeepsIDs(t *testing.T) {
	b := captureAll(t)
	terminalWidth = func() int { return 60 }
	id := "0198c0de-0000-7000-8000-000000000001"
	_ = Table([]string{"ID", "TITLE"}, [][]string{{id, strings.Repeat("ошибка 漢字 ", 20)}})
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if !strings.Contains(lines[1], id) || Width(lines[1]) > 60 || !strings.HasSuffix(lines[1], "…") {
		t.Errorf("%d cells: %q", Width(lines[1]), lines[1])
	}
	b.Reset()
	terminalWidth = func() int { return 0 }
	_ = Table([]string{"TITLE"}, [][]string{{strings.Repeat("x", 500)}})
	if !strings.Contains(b.String(), strings.Repeat("x", 500)) {
		t.Error("piped output must not be cut")
	}
}
