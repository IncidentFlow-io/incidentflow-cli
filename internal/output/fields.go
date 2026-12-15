package output

import (
	"bytes"
	"encoding/json"
	"strings"
)

// A field tree keeps the requested order: --fields id,scope.namespace gives
// {"id": ..., "scope": {"namespace": ...}}.
type fieldTree struct {
	names    []string
	children map[string]*fieldTree
}

func newFieldTree(paths []string) *fieldTree {
	root := &fieldTree{children: map[string]*fieldTree{}}
	for _, path := range paths {
		node := root
		for _, name := range strings.Split(path, ".") {
			next, ok := node.children[name]
			if !ok {
				next = &fieldTree{children: map[string]*fieldTree{}}
				node.children[name] = next
				node.names = append(node.names, name)
			}
			node = next
		}
	}
	return root
}

// Project keeps only the given dotted fields of an object, or of every
// element when raw is an array. A field the server did not send is null, so
// every element has the same shape.
func Project(raw json.RawMessage, fields []string) (json.RawMessage, error) {
	return newFieldTree(fields).apply(raw)
}

func (t *fieldTree) apply(raw json.RawMessage) (json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if len(t.names) == 0 || len(raw) == 0 || (raw[0] != '{' && raw[0] != '[') {
		return raw, nil
	}
	var buf bytes.Buffer
	if raw[0] == '[' {
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, err
		}
		buf.WriteByte('[')
		for i, item := range items {
			if i > 0 {
				buf.WriteByte(',')
			}
			v, err := t.apply(item)
			if err != nil {
				return nil, err
			}
			buf.Write(v)
		}
		buf.WriteByte(']')
		return buf.Bytes(), nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	buf.WriteByte('{')
	for i, name := range t.names {
		if i > 0 {
			buf.WriteByte(',')
		}
		key, _ := json.Marshal(name)
		buf.Write(key)
		buf.WriteByte(':')
		value, ok := obj[name]
		if !ok {
			buf.WriteString("null")
			continue
		}
		v, err := t.children[name].apply(value)
		if err != nil {
			return nil, err
		}
		buf.Write(v)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}
