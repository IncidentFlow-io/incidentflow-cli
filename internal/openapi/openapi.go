// Package openapi reads the published IncidentFlow API contract embedded in
// the binary. It is the only source of operation paths, parameters, required
// scopes and response fields, so commands cannot drift from the API docs.
//
// v1.json is a copy of incidentflow-platform's export:
//
//	uv run python scripts/export_public_openapi.py <cli>/internal/openapi/v1.json
package openapi

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/incidentflow/incidentflow-cli/internal/errs"
)

//go:embed v1.json
var document []byte

// Schema is the part of JSON Schema the CLI needs.
type Schema struct {
	Ref         string             `json:"$ref"`
	Type        string             `json:"type"`
	Format      string             `json:"format"`
	Description string             `json:"description"`
	Enum        []any              `json:"enum"`
	Pattern     string             `json:"pattern"`
	Minimum     *float64           `json:"minimum"`
	Maximum     *float64           `json:"maximum"`
	MinLength   *int               `json:"minLength"`
	MaxLength   *int               `json:"maxLength"`
	MaxItems    *int               `json:"maxItems"`
	Default     any                `json:"default"`
	Items       *Schema            `json:"items"`
	AnyOf       []*Schema          `json:"anyOf"`
	Properties  map[string]*Schema `json:"properties"`
	Required    []string           `json:"required"`
}

// Param is one path or query parameter.
type Param struct {
	Name        string  `json:"name"`
	In          string  `json:"in"`
	Required    bool    `json:"required"`
	Description string  `json:"description"`
	Schema      *Schema `json:"schema"`
}

type content map[string]struct {
	Schema *Schema `json:"schema"`
}

// Operation is one published API operation.
type Operation struct {
	ID          string   `json:"operationId"`
	Summary     string   `json:"summary"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
	Scopes      []string `json:"x-required-scopes"`
	Params      []Param  `json:"parameters"`
	RequestBody *struct {
		Content content `json:"content"`
	} `json:"requestBody"`
	Responses map[string]struct {
		Content content `json:"content"`
	} `json:"responses"`

	Method string `json:"-"`
	Path   string `json:"-"`
}

type spec struct {
	Info struct {
		Version string `json:"version"`
	} `json:"info"`
	Paths      map[string]map[string]*Operation `json:"paths"`
	Components struct {
		Schemas map[string]*Schema `json:"schemas"`
	} `json:"components"`

	operations []*Operation
	byID       map[string]*Operation
}

// load parses the document on first use: most commands never need it.
var load = sync.OnceValue(func() *spec {
	s := &spec{byID: map[string]*Operation{}}
	if err := json.Unmarshal(document, s); err != nil {
		panic("embedded OpenAPI document: " + err.Error()) // covered by tests
	}
	for path, methods := range s.Paths {
		for method, op := range methods {
			op.Method, op.Path = strings.ToUpper(method), path
			s.operations = append(s.operations, op)
			s.byID[op.ID] = op
		}
	}
	sort.Slice(s.operations, func(i, j int) bool {
		a, b := s.operations[i], s.operations[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.Method < b.Method
	})
	return s
})

// Version is the version of the embedded contract.
func Version() string { return load().Info.Version }

// Operations lists every published operation, ordered by path.
func Operations() []*Operation { return load().operations }

// Find returns an operation by its operationId.
func Find(id string) (*Operation, bool) {
	op, ok := load().byID[id]
	return op, ok
}

// MustFind is Find for identifiers written in the CLI's own code.
func MustFind(id string) *Operation {
	op, ok := Find(id)
	if !ok {
		panic("operation " + id + " is not in the embedded OpenAPI document")
	}
	return op
}

// ReadOnly reports whether the operation has no side effects.
func (o *Operation) ReadOnly() bool { return o.Method == http.MethodGet }

// Param returns a parameter by name.
func (o *Operation) Param(name string) *Param {
	for i := range o.Params {
		if o.Params[i].Name == name {
			return &o.Params[i]
		}
	}
	return nil
}

// Response is the schema of a successful response.
func (o *Operation) Response() *Schema {
	for _, code := range []string{"200", "201", "202"} {
		if r, ok := o.Responses[code]; ok {
			return resolve(r.Content["application/json"].Schema)
		}
	}
	return nil
}

// Body is the schema of the request body, or nil.
func (o *Operation) Body() *Schema {
	if o.RequestBody == nil {
		return nil
	}
	return resolve(o.RequestBody.Content["application/json"].Schema)
}

// Item is the schema of one element of a list response, or nil.
func (o *Operation) Item(key string) *Schema {
	r := o.Response()
	if r == nil || r.Properties[key] == nil {
		return nil
	}
	return resolve(resolve(r.Properties[key]).Items)
}

// resolve follows $ref and unwraps "T or null".
func resolve(s *Schema) *Schema {
	for s != nil {
		if name, ok := strings.CutPrefix(s.Ref, "#/components/schemas/"); ok {
			s = load().Components.Schemas[name]
			continue
		}
		var only *Schema
		for _, alt := range s.AnyOf {
			if alt.Type == "null" {
				continue
			}
			if only != nil {
				return s
			}
			only = alt
		}
		if only == nil {
			return s
		}
		s = only
	}
	return nil
}

// Fields lists the property names of an object schema, sorted.
func (s *Schema) Fields() []string {
	if s == nil {
		return nil
	}
	names := make([]string, 0, len(s.Properties))
	for name := range s.Properties {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Property returns a resolved property.
func (s *Schema) Property(name string) *Schema {
	if s == nil {
		return nil
	}
	return resolve(s.Properties[name])
}

// Resolved follows references and drops nullability.
func (s *Schema) Resolved() *Schema { return resolve(s) }

// Describe renders a schema compactly: {"id":"string","items":[{...}]}.
// depth limits nesting; deeper objects become "object".
func (s *Schema) Describe(depth int) any {
	s = resolve(s)
	switch {
	case s == nil:
		return "any"
	case len(s.Enum) > 0:
		values := make([]string, len(s.Enum))
		for i, v := range s.Enum {
			values[i] = fmt.Sprint(v)
		}
		return strings.Join(values, "|")
	case s.Type == "array":
		return []any{s.Items.Describe(depth)}
	case len(s.Properties) > 0:
		if depth <= 0 {
			return "object"
		}
		out := make(map[string]any, len(s.Properties))
		for name, p := range s.Properties {
			out[name] = p.Describe(depth - 1)
		}
		return out
	case s.Type == "string" && s.Format != "":
		return s.Format
	case s.Type != "":
		return s.Type
	case len(s.AnyOf) > 0:
		kinds := []string{}
		for _, alt := range s.AnyOf {
			if k := resolve(alt).Type; k != "null" && !slices.Contains(kinds, k) {
				kinds = append(kinds, k)
			}
		}
		return strings.Join(kinds, "|")
	}
	return "any"
}

// CheckField verifies a dotted field path against the schema. Values below
// free-form objects cannot be checked and are accepted.
func (s *Schema) CheckField(path string) error {
	cur := resolve(s)
	seen := ""
	for _, name := range strings.Split(path, ".") {
		for cur != nil && cur.Type == "array" {
			cur = resolve(cur.Items)
		}
		if cur == nil || len(cur.Properties) == 0 {
			if cur == nil || cur.Type == "object" || cur.Type == "" {
				return nil
			}
			return errs.Usage("unknown field %q: %q has no fields", path, strings.TrimSuffix(seen, "."))
		}
		next, ok := cur.Properties[name]
		if !ok || name == "" {
			where := ""
			if seen != "" {
				where = " in " + strings.TrimSuffix(seen, ".")
			}
			return errs.Usage("unknown field %q. Available%s: %s", path, where, strings.Join(cur.Fields(), ", "))
		}
		seen += name + "."
		cur = resolve(next)
	}
	return nil
}

// Check validates one raw parameter value before anything is sent.
func (p *Param) Check(value string) error {
	if err := check(resolve(p.Schema), value); err != nil {
		return errs.Usage("invalid %s %q: %v", p.Name, value, err)
	}
	return nil
}

func check(s *Schema, value string) error {
	if s == nil {
		return nil
	}
	if len(s.Enum) > 0 {
		allowed := make([]string, len(s.Enum))
		for i, v := range s.Enum {
			allowed[i] = fmt.Sprint(v)
		}
		if !slices.Contains(allowed, value) {
			return fmt.Errorf("allowed values: %s", strings.Join(allowed, ", "))
		}
		return nil
	}
	switch s.Type {
	case "array":
		return check(resolve(s.Items), value)
	case "boolean":
		if value != "true" && value != "false" {
			return fmt.Errorf("expected true or false")
		}
	case "integer":
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return fmt.Errorf("expected an integer")
		}
		if s.Minimum != nil && float64(n) < *s.Minimum {
			return fmt.Errorf("minimum is %v", *s.Minimum)
		}
		if s.Maximum != nil && float64(n) > *s.Maximum {
			return fmt.Errorf("maximum is %v", *s.Maximum)
		}
	case "string":
		n := len([]rune(value))
		if s.MinLength != nil && n < *s.MinLength {
			return fmt.Errorf("shorter than %d characters", *s.MinLength)
		}
		if s.MaxLength != nil && n > *s.MaxLength {
			return fmt.Errorf("longer than %d characters", *s.MaxLength)
		}
		if s.Format == "date-time" {
			if _, err := time.Parse(time.RFC3339, value); err != nil {
				return fmt.Errorf("expected RFC 3339 with a time zone, e.g. 2026-12-13T12:00:00Z")
			}
		}
		if s.Pattern != "" {
			if re, err := regexp.Compile(s.Pattern); err == nil && !re.MatchString(value) {
				if alts, ok := alternatives(s.Pattern); ok {
					return fmt.Errorf("allowed values: %s", strings.Join(alts, ", "))
				}
				return fmt.Errorf("does not match %s", s.Pattern)
			}
		}
	}
	return nil
}

var simpleChoice = regexp.MustCompile(`^\^\(([a-z0-9_|.-]+)\)\$$`)

// alternatives reads "^(a|b|c)$", which FastAPI uses instead of an enum.
func alternatives(pattern string) ([]string, bool) {
	m := simpleChoice.FindStringSubmatch(pattern)
	if m == nil {
		return nil, false
	}
	return strings.Split(m[1], "|"), true
}

// Choices returns the allowed values of a parameter, if it has a fixed set.
func (p *Param) Choices() []string {
	s := resolve(p.Schema)
	if s != nil && s.Type == "array" {
		s = resolve(s.Items)
	}
	if s == nil {
		return nil
	}
	if len(s.Enum) > 0 {
		out := make([]string, len(s.Enum))
		for i, v := range s.Enum {
			out[i] = fmt.Sprint(v)
		}
		return out
	}
	alts, _ := alternatives(s.Pattern)
	return alts
}

// Type is the parameter type shown to users.
func (p *Param) Type() string {
	s := resolve(p.Schema)
	switch {
	case s == nil || s.Type == "":
		return "string"
	case s.Type == "string" && s.Format != "":
		return s.Format
	}
	return s.Type
}

// Bounds returns the numeric limits of a parameter.
func (p *Param) Bounds() (minimum, maximum *float64) {
	if s := resolve(p.Schema); s != nil {
		return s.Minimum, s.Maximum
	}
	return nil, nil
}

// Request validates parameters and returns the path and query to send.
func (o *Operation) Request(params url.Values) (string, url.Values, error) {
	path, query := o.Path, url.Values{}
	for name, values := range params {
		p := o.Param(name)
		if p == nil {
			known := make([]string, len(o.Params))
			for i := range o.Params {
				known[i] = o.Params[i].Name
			}
			return "", nil, errs.Usage("%s has no parameter %q. Available: %s", o.ID, name, strings.Join(known, ", "))
		}
		if len(values) > 1 && (p.In == "path" || resolve(p.Schema).Type != "array") {
			return "", nil, errs.Usage("parameter %q was given more than once", name)
		}
		for _, v := range values {
			if err := p.Check(v); err != nil {
				return "", nil, err
			}
		}
		if p.In == "path" {
			v := strings.TrimSpace(values[0])
			if v == "" || v == "." || v == ".." {
				return "", nil, errs.Usage("%s must not be empty", name)
			}
			path = strings.ReplaceAll(path, "{"+name+"}", url.PathEscape(v))
			continue
		}
		query[name] = values
	}
	for _, p := range o.Params {
		if p.Required && len(params[p.Name]) == 0 {
			return "", nil, errs.Usage("%s requires parameter %q", o.ID, p.Name)
		}
	}
	return path, query, nil
}
