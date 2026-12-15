// Package output separates command data from messages.
//
// Contract:
//   - stdout carries only command data: a human-readable view with
//     --output text, exactly one JSON document with --output json.
//   - stderr carries progress, warnings and errors.
//     With --log-format json they are JSON Lines in the platform log format
//     (see log.go). With --log-format text and --output json, progress is
//     suppressed and the final error is written as {"error": {...}}.
//   - Colors only for a terminal on stderr, never in JSON modes, never with NO_COLOR.
package output

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/incidentflow/incidentflow-cli/internal/errs"
	"golang.org/x/term"
)

const (
	FormatText     = "text"
	FormatJSON     = "json"
	FormatJSONL    = "jsonl"
	FormatMarkdown = "markdown"
)

var (
	// useJSON is true for both machine formats: no progress, no prompts, no
	// colors, errors as JSON. format tells them apart.
	useJSON        bool
	format         = FormatText
	noColor        bool
	nonInteractive bool
	debug          bool
	stdout         io.Writer = redactingWriter{os.Stdout}
	stderr         io.Writer = redactingWriter{os.Stderr}
	// rawStderr is the unwrapped stderr, for terminal detection.
	rawStderr io.Writer = os.Stderr
)

// SetFormat selects the data format from the --output flag value.
func SetFormat(f string) error {
	switch f {
	case "", FormatText:
		format, useJSON = FormatText, false
	case FormatMarkdown:
		format, useJSON = FormatMarkdown, false
	case FormatJSON, FormatJSONL:
		format, useJSON = f, true
	default:
		return errs.Usage("unknown output format %q — valid values: text, json, jsonl, markdown", f)
	}
	return nil
}

func SetJSON(v bool) {
	format, useJSON = FormatText, v
	if v {
		format = FormatJSON
	}
}

// IsJSON reports whether a machine format (json or jsonl) is selected.
func IsJSON() bool { return useJSON }

// Format is the selected output format.
func Format() string { return format }

// SetNoColor disables colors (--no-color).
func SetNoColor(v bool) { noColor = v }

// SetNonInteractive forbids prompts and opening a browser (--non-interactive).
func SetNonInteractive(v bool) { nonInteractive = v }

func NonInteractive() bool { return nonInteractive }

// SetDebug enables request diagnostics on stderr (--debug).
func SetDebug(v bool) { debug = v }

// Debug reports a diagnostic event. Fields never contain credentials, and
// registered secrets are removed from the text like everywhere else.
func Debug(event, msg string, fields Fields) {
	switch {
	case !debug:
	case jsonLogs:
		writeRecord(LevelDebug, event, msg, fields)
	default:
		fmt.Fprintf(stderr, "debug: %s\n", redactString(msg))
	}
}

// SetWriters redirects stdout/stderr (tests).
func SetWriters(out, err io.Writer) {
	stdout, stderr, rawStderr = redactingWriter{out}, redactingWriter{err}, err
}

// Out is where command data goes (stdout).
func Out() io.Writer { return stdout }

// Err is where human-readable progress goes (stderr).
func Err() io.Writer { return stderr }

// Text reports whether human-readable progress should be printed.
func Text() bool { return !useJSON && !jsonLogs }

// Interactive reports whether the CLI may prompt the user.
func Interactive() bool {
	return !useJSON && !jsonLogs && !nonInteractive && term.IsTerminal(int(os.Stdin.Fd()))
}

func colorEnabled() bool {
	if useJSON || jsonLogs || noColor || os.Getenv("NO_COLOR") != "" {
		return false
	}
	f, ok := rawStderr.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

func paint(code, s string) string {
	if !colorEnabled() {
		return s
	}
	return "\033[" + code + "m" + s + "\033[0m"
}

// Green colors s for stderr when colors are enabled.
func Green(s string) string { return paint("32", s) }

// Done reports a completed step. event is a stable snake_case id for JSON logs.
func Done(event, msg string, fields Fields) {
	if jsonLogs {
		writeRecord(LevelInfo, event, msg, fields)
		return
	}
	if !useJSON {
		fmt.Fprintf(stderr, "%s %s\n", paint("32", "✓"), msg)
	}
}

func Success(msg string) { Done("cli_step_succeeded", msg, nil) }

func Warn(msg string) {
	if jsonLogs {
		writeRecord(LevelWarning, "cli_warning", msg, nil)
		return
	}
	if !useJSON {
		fmt.Fprintf(stderr, "%s %s\n", paint("33", "!"), redactString(msg))
	}
}

func Step(msg string) {
	if jsonLogs {
		writeRecord(LevelInfo, "cli_message", msg, nil)
		return
	}
	if !useJSON {
		fmt.Fprintf(stderr, "  %s\n", msg)
	}
}

func Info(msg string) {
	if jsonLogs {
		writeRecord(LevelInfo, "cli_message", msg, nil)
		return
	}
	if !useJSON {
		fmt.Fprintf(stderr, "%s\n", msg)
	}
}

// Notice is a message the user must see in every mode, such as the device
// login code. event names it in JSON logs.
func Notice(event, msg string, fields Fields) {
	if jsonLogs {
		writeRecord(LevelInfo, event, msg, fields)
		return
	}
	fmt.Fprintf(stderr, "%s\n", msg)
}

func Header(msg string) {
	if jsonLogs {
		return // headers are decoration; events carry the meaning
	}
	if !useJSON {
		fmt.Fprintf(stderr, "\n%s\n\n", msg)
	}
}

// Error prints a non-fatal problem. It is shown in every mode.
func Error(msg string) {
	switch {
	case jsonLogs:
		writeRecord(LevelError, "cli_error", msg, nil)
	case useJSON:
		_ = writeJSON(stderr, map[string]any{"warning": redactString(msg)})
	default:
		fmt.Fprintf(stderr, "%s %s\n", paint("31", "✗"), redactString(msg))
	}
}

// Fatal prints the error that ends the command.
func Fatal(err error) {
	fields := Fields{"kind": string(errs.KindOf(err)), "retryable": errs.Retryable(err)}
	var withFields interface{ JSONFields() map[string]any }
	if errors.As(err, &withFields) {
		for k, v := range withFields.JSONFields() {
			fields[k] = v
		}
	}

	switch {
	case jsonLogs:
		// "code" is a redacted key in platform logs (OAuth codes).
		if code, ok := fields["code"]; ok {
			fields["error_code"] = code
			delete(fields, "code")
		}
		writeRecord(LevelError, "command_failed", err.Error(), fields)
	case useJSON:
		body := map[string]any{"message": err.Error()}
		for k, v := range fields {
			body[k] = v
		}
		safe := Redact(body).(map[string]any)
		if code, ok := body["code"].(string); ok {
			// An error code, not an OAuth code: scripts branch on it.
			safe["code"] = redactString(code)
		}
		_ = writeJSON(stderr, map[string]any{"error": safe})
	default:
		// Same redaction as the JSON modes: an error can quote a server
		// response or a failed helm command.
		fmt.Fprintln(stderr, redactString(err.Error()))
	}
}

// JSON writes v to stdout as the command's single JSON result.
func JSON(v any) error {
	return writeJSON(stdout, v)
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

func FormatDuration(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	default:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
}
