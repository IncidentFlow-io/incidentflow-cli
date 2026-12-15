package cli

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/incidentflow/incidentflow-cli/internal/errs"
	"github.com/incidentflow/incidentflow-cli/internal/openapi"
	"github.com/incidentflow/incidentflow-cli/internal/output"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Command metadata kept as cobra annotations, next to the command itself.
const (
	operationAnnotation = "incidentflow/operation"  // Public API operations, comma-separated
	itemsAnnotation     = "incidentflow/items"      // key of the list in the response
	compactAnnotation   = "incidentflow/compact"    // fields of --compact
	effectAnnotation    = "incidentflow/effect"     // see the effect constants
	sideEffects         = "incidentflow/sideeffect" // what a changing command does
	scopesAnnotation    = "incidentflow/scopes"     // browserLogin when API keys are refused
	outputAnnotation    = "incidentflow/output"     // JSON fields of commands without an operation
	paramAnnotation     = "incidentflow_param"      // flag: query parameter, then known values

	effectLocal = "local" // no request
	effectRead  = "read"
	effectWrite = "write"
)

var schemaCmd = &cobra.Command{
	Use:   "schema [command]...",
	Short: "Describe commands for scripts and AI agents",
	Long: `Describe commands for scripts and AI agents. Works offline and without login.

Without arguments, lists every command. With a command, prints its arguments,
flags, allowed values, required API key scopes, side effects and JSON fields.
--compact leaves out descriptions and the types of the response fields.`,
	Example: `  incidentflow schema -o json
  incidentflow schema incident list --compact -o json`,
	RunE: func(cmd *cobra.Command, args []string) error {
		compact, _ := cmd.Flags().GetBool("compact")
		args = strings.Fields(strings.Join(args, " ")) // "incident list" in quotes works too
		target, rest, err := rootCmd.Find(args)
		if err != nil || len(rest) > 0 || target.Hidden {
			return errs.New(errs.NotFound, "command_not_found", "unknown command %q. Run:\n  incidentflow schema", strings.Join(args, " "))
		}
		var doc any
		leaves := leafCommands(target)
		switch {
		case target.HasAvailableSubCommands() && compact:
			items := make([]map[string]any, len(leaves))
			for i, c := range leaves {
				items[i] = map[string]any{"command": commandName(c), "read_only": readOnly(c)}
			}
			doc = map[string]any{"commands": items}
		case target.HasAvailableSubCommands():
			items := make([]map[string]any, len(leaves))
			for i, c := range leaves {
				items[i] = map[string]any{"command": commandName(c), "description": c.Short, "read_only": readOnly(c)}
			}
			doc = map[string]any{"cli_version": rootCmd.Version, "api_version": openapi.Version(), "commands": items}
		default:
			doc = describe(target, compact)
		}
		if !output.IsJSON() {
			if target.HasAvailableSubCommands() {
				rows := [][]string{}
				for _, c := range leaves {
					access := "read"
					if !readOnly(c) {
						access = "changes data"
					}
					rows = append(rows, []string{commandName(c), access, c.Short})
				}
				return output.Table([]string{"COMMAND", "ACCESS", "DESCRIPTION"}, rows)
			}
			printSchema(describe(target, false))
			return nil
		}
		b, err := marshal(doc)
		if err != nil {
			return err
		}
		return output.Document(b, compact)
	},
}

func init() {
	schemaCmd.Flags().Bool("compact", false, "Short description on one line")
	annotate(schemaCmd, effectAnnotation, effectLocal)
}

func leafCommands(cmd *cobra.Command) []*cobra.Command {
	var out []*cobra.Command
	for _, c := range cmd.Commands() {
		switch {
		case c.Hidden || c.Deprecated != "" || c.Name() == "help" || c.Name() == "completion":
		case c.HasAvailableSubCommands():
			out = append(out, leafCommands(c)...)
		default:
			out = append(out, c)
		}
	}
	return out
}

func commandName(c *cobra.Command) string {
	return strings.TrimPrefix(c.CommandPath(), rootCmd.Name()+" ")
}

// readOnly treats a command without metadata as changing data (a test makes
// sure every command has it).
func readOnly(c *cobra.Command) bool {
	e := c.Annotations[effectAnnotation]
	return e == effectRead || e == effectLocal
}

type argSchema struct {
	Name     string `json:"name"`
	Required bool   `json:"required"`
}

type flagSchema struct {
	Type        string   `json:"type"`
	Short       string   `json:"short,omitempty"`
	Required    bool     `json:"required,omitempty"`
	Default     string   `json:"default,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Minimum     *float64 `json:"minimum,omitempty"`
	Maximum     *float64 `json:"maximum,omitempty"`
	Description string   `json:"description,omitempty"`
}

type commandSchema struct {
	Command     string                `json:"command"`
	Description string                `json:"description"`
	Usage       string                `json:"usage,omitempty"`
	Aliases     []string              `json:"aliases,omitempty"`
	ReadOnly    bool                  `json:"read_only"`
	SideEffects string                `json:"side_effects,omitempty"`
	Arguments   []argSchema           `json:"arguments"`
	Flags       map[string]flagSchema `json:"flags"`
	Formats     []string              `json:"output_formats"`
	Scopes      []string              `json:"required_scopes"`
	// RequiresLogin: API keys are refused whatever their scopes.
	RequiresLogin bool     `json:"requires_browser_login,omitempty"`
	Operations    []string `json:"api_operations,omitempty"`
	CompactFields []string `json:"compact_fields,omitempty"`
	Output        any      `json:"output,omitempty"`
}

// describe builds the contract of one command from the registered command and
// the embedded API document. Nothing here is written by hand per command.
func describe(c *cobra.Command, compact bool) commandSchema {
	s := commandSchema{
		Command: commandName(c), Description: c.Short, ReadOnly: readOnly(c), SideEffects: c.Annotations[sideEffects],
		Arguments: arguments(c.Use), Flags: map[string]flagSchema{}, Formats: commandFormats(c), Scopes: []string{},
	}
	var op *openapi.Operation
	for _, id := range splitList(c.Annotations[operationAnnotation]) {
		o := openapi.MustFind(id)
		if op == nil {
			op = o
		}
		s.Operations = append(s.Operations, id)
		for _, scope := range o.Scopes {
			if !slices.Contains(s.Scopes, scope) {
				s.Scopes = append(s.Scopes, scope)
			}
		}
	}
	s.RequiresLogin = c.Annotations[scopesAnnotation] == browserLogin
	s.CompactFields = splitList(c.Annotations[compactAnnotation])
	c.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) {
		if f.Hidden || f.Name == "help" {
			return
		}
		s.Flags[f.Name] = describeFlag(f, op, compact, c.Flags().Lookup("all") != nil)
	})

	if c.Annotations[outputAnnotation] != "" {
		s.Output = splitList(c.Annotations[outputAnnotation])
	}
	if op != nil && s.Output == nil {
		schema := op.Response()
		if key := c.Annotations[itemsAnnotation]; key != "" {
			schema = op.Item(key)
			if compact {
				s.Output = map[string]any{key: schema.Fields()}
			} else {
				s.Output = map[string]any{key: []any{schema.Describe(2)},
					"pagination": map[string]string{"limit": "integer", "offset": "integer", "returned": "integer",
						"total": "integer|null", "has_more": "boolean|null"}}
			}
		} else if compact {
			s.Output = schema.Fields()
		} else {
			s.Output = schema.Describe(3)
		}
	}
	if !compact {
		s.Usage, s.Aliases = c.UseLine(), c.Aliases
	}
	return s
}

func describeFlag(f *pflag.Flag, op *openapi.Operation, compact, paged bool) flagSchema {
	fs := flagSchema{Type: f.Value.Type(), Short: f.Shorthand, Required: f.Annotations[cobra.BashCompOneRequiredFlag] != nil}
	switch fs.Type {
	case "stringSlice", "stringArray", "intSlice":
		fs.Type = "array"
	case "int":
		fs.Type = "integer"
	case "bool":
		fs.Type = "boolean"
	}
	if f.DefValue != "" && f.DefValue != "[]" && f.DefValue != "false" && f.DefValue != "0" && f.DefValue != "0s" {
		fs.Default = f.DefValue
	}
	param := f.Name
	if a := f.Annotations[paramAnnotation]; len(a) > 0 {
		param, fs.Enum = a[0], a[1:]
	} else if f.Name != "limit" && f.Name != "offset" && f.Name != "max-bytes" {
		op = nil // not a request parameter
	}
	if op != nil {
		if p := op.Param(strings.ReplaceAll(param, "-", "_")); p != nil {
			if len(fs.Enum) == 0 {
				fs.Enum = p.Choices()
			}
			if t := p.Type(); t != "array" && f.Name != "since" {
				fs.Type = t
			}
			fs.Minimum, fs.Maximum = p.Bounds()
			if paged && f.Name == "limit" {
				fs.Maximum = nil // larger limits are fetched page by page
			}
		}
	}
	if len(fs.Enum) == 0 {
		fs.Enum = nil
	}
	if !compact {
		fs.Description = f.Usage
	}
	return fs
}

// arguments reads "<required>" and "[optional]" from a Use line.
func arguments(use string) []argSchema {
	out := []argSchema{}
	for _, word := range strings.Fields(use)[1:] {
		name := strings.TrimSuffix(word, "...")
		switch {
		case strings.HasPrefix(name, "<"):
			out = append(out, argSchema{strings.Trim(name, "<>"), true})
		case strings.HasPrefix(name, "[") && name != "[flags]":
			out = append(out, argSchema{strings.Trim(name, "[]"), false})
		}
	}
	return out
}

func printSchema(s commandSchema) {
	effect := "none"
	if !s.ReadOnly {
		effect = cmpOr(s.SideEffects, "changes data")
	}
	scopes := cmpOr(strings.Join(s.Scopes, ", "), "none needed")
	if s.RequiresLogin {
		scopes = "not available to API keys, needs a browser login"
	}
	output.Pairs(
		output.Pair{Label: "Command", Value: s.Usage},
		output.Pair{Label: "Description", Value: s.Description},
		output.Pair{Label: "Side effects", Value: effect},
		output.Pair{Label: "API key scopes", Value: scopes},
		output.Pair{Label: "Formats", Value: strings.Join(s.Formats, ", ")},
	)
	lines := []string{}
	for _, name := range sortedKeys(s.Flags) {
		f := s.Flags[name]
		line := fmt.Sprintf("--%s (%s)", name, f.Type)
		if f.Required {
			line += " required"
		}
		if f.Minimum != nil && f.Maximum != nil {
			line += " " + strconv.FormatFloat(*f.Minimum, 'f', -1, 64) + "–" + strconv.FormatFloat(*f.Maximum, 'f', -1, 64)
		}
		lines = append(lines, line+"  "+f.Description)
	}
	section("Flags", lines)
	section("Details", []string{"Run with --output json for response fields."})
}
