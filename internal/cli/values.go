package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/incidentflow/incidentflow-cli/internal/output"
)

// object is a decoded API value used only to print text. Machine formats
// print the server's bytes.
type object map[string]any

func parseObject(raw []byte) (object, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var o object
	if err := dec.Decode(&o); err != nil {
		return nil, fmt.Errorf("unexpected response: %w", err)
	}
	return o, nil
}

func (o object) at(path ...string) any {
	var cur any = map[string]any(o)
	for _, name := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[name]
	}
	return cur
}

// str renders a value on one line; null and missing are empty.
func (o object) str(path ...string) string { return text(o.at(path...)) }

func (o object) obj(path ...string) object {
	m, _ := o.at(path...).(map[string]any)
	return m
}

func (o object) list(path ...string) []object {
	items, _ := o.at(path...).([]any)
	out := make([]object, 0, len(items))
	for _, it := range items {
		if m, ok := it.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func (o object) flag(path ...string) bool {
	b, _ := o.at(path...).(bool)
	return b
}

func text(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return v
	case json.Number:
		return v.String()
	case bool:
		if v {
			return "yes"
		}
		return "no"
	case []any:
		parts := []string{}
		for _, it := range v {
			if s := text(it); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ", ")
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// when shortens a timestamp to seconds, in UTC.
func when(s string) string {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return s
	}
	return t.UTC().Format("2006-01-02 15:04:05Z")
}

func col(title string, path ...string) column {
	return column{title, func(o object) string { return o.str(path...) }}
}

func timeCol(title string, path ...string) column {
	return column{title, func(o object) string { return when(o.str(path...)) }}
}

// printFields prints top-level values as "name: value" lines.
func printFields(doc object, names []string) {
	pairs := make([]output.Pair, len(names))
	for i, name := range names {
		pairs[i] = output.Pair{Label: name, Value: cmpOr(doc.str(strings.Split(name, ".")...), "-")}
	}
	output.Pairs(pairs...)
}

// member is one key of a JSON object in document order.
type member struct {
	key   string
	value json.RawMessage
}

func members(raw []byte) ([]member, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	var out []member
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := t.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		out = append(out, member{key, v})
	}
	return out, nil
}

// section prints a heading followed by lines, when there are any.
func section(title string, lines []string) {
	if len(lines) == 0 {
		return
	}
	fmt.Fprintf(output.Out(), "\n%s\n", title)
	for _, l := range lines {
		fmt.Fprintf(output.Out(), "  %s\n", output.Line(l))
	}
}

// paragraph prints free text, keeping its line breaks.
func paragraph(title, body string) {
	if strings.TrimSpace(body) == "" {
		return
	}
	fmt.Fprintf(output.Out(), "\n%s\n", title)
	for _, l := range strings.Split(strings.TrimSpace(output.Clean(body)), "\n") {
		fmt.Fprintf(output.Out(), "  %s\n", l)
	}
}

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }

// marshal encodes the CLI's own documents; "<" stays readable.
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	err := enc.Encode(v)
	return bytes.TrimSpace(b.Bytes()), err
}
