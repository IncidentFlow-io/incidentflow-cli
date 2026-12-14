package output

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/incidentflow/incidentflow-cli/internal/errs"
)

// Structured logs follow the IncidentFlow platform standard
// (incidentflow-platform/packages/incidentflow-logging):
//
//   - one JSON object per line (JSON Lines), written to stderr;
//   - fields: timestamp (UTC ISO-8601), level (lowercase), event (snake_case
//     id), logger, service, plus event-specific fields;
//   - secrets are redacted by key name and by value before writing;
//   - enabled with --log-format json or INCIDENTFLOW_LOG_FORMAT=json,
//     the same variable the platform services use.
//
// The human-readable text of a message, when there is one, goes in "message".

const (
	LogFormatText = "text"
	LogFormatJSON = "json"

	serviceName = "incidentflow-cli"
	loggerName  = "incidentflow.cli"
)

// Level names match structlog's add_log_level output.
const (
	LevelDebug   = "debug"
	LevelInfo    = "info"
	LevelWarning = "warning"
	LevelError   = "error"
)

// Fields are event-specific key/values added to a log record.
type Fields map[string]any

var (
	jsonLogs bool
	command  string
	logMu    sync.Mutex
	now      = time.Now
)

// SetLogFormat selects the log format. An empty value falls back to
// INCIDENTFLOW_LOG_FORMAT, then to text.
func SetLogFormat(format string) error {
	if format == "" {
		format = strings.ToLower(strings.TrimSpace(os.Getenv("INCIDENTFLOW_LOG_FORMAT")))
	}
	switch format {
	case "", LogFormatText:
		jsonLogs = false
	case LogFormatJSON:
		jsonLogs = true
	default:
		return errs.Usage("unknown log format %q — valid values: text, json", format)
	}
	return nil
}

func JSONLogs() bool { return jsonLogs }

// SetCommand records the running command (e.g. "incidentflow cluster install")
// so every log record carries it.
func SetCommand(path string) { command = path }

// Event writes a structured log record when JSON logs are enabled.
// In text mode it does nothing: text output is handled by Success/Info/etc.
func Event(level, event string, fields Fields) {
	if !jsonLogs {
		return
	}
	writeRecord(level, event, "", fields)
}

func writeRecord(level, event, message string, fields Fields) {
	rec := make(map[string]any, len(fields)+7)
	for k, v := range fields {
		rec[k] = v
	}
	rec["timestamp"] = now().UTC().Format("2006-01-02T15:04:05.000000Z")
	rec["level"] = level
	rec["event"] = event
	rec["logger"] = loggerName
	rec["service"] = serviceName
	if command != "" {
		rec["command"] = command
	}
	if message = strings.TrimSpace(message); message != "" {
		rec["message"] = message
	}

	b, err := json.Marshal(Redact(rec))
	if err != nil {
		b, _ = json.Marshal(map[string]any{
			"timestamp": rec["timestamp"], "level": LevelError, "event": "log_encoding_failed",
			"logger": loggerName, "service": serviceName, "message": err.Error(),
		})
	}

	logMu.Lock()
	defer logMu.Unlock()
	_, _ = stderr.Write(append(b, '\n'))
}

// ── redaction (mirrors incidentflow_logging.redact_sensitive) ─────────────────

var redactKeys = map[string]bool{
	"password": true, "passwd": true, "pwd": true,
	"token": true, "access_token": true, "refresh_token": true, "registration_token": true,
	"authorization": true, "cookie": true, "set-cookie": true,
	"secret": true, "api_key": true, "signing_secret": true, "client_secret": true,
	"private_key": true, "code": true, "state": true, "device_code": true,
}

const redacted = "[REDACTED]"

var (
	secretValue = regexp.MustCompile(
		`(?i)(\b(?:code|state|access_token|refresh_token|registration_token|authorization|` +
			`client_secret|api_key|password|passwd|pwd|token|secret)\s*[:=]\s*['"]?)[^\s&;,'"}]+`)
	bearer          = regexp.MustCompile(`(?i)\bBearer\s+[^\s,'"}]+`)
	urlCreds        = regexp.MustCompile(`(?i)(\b[a-z]+://)([^:@\s/]+:)[^@\s/]+@`)
	incidentflowKey = regexp.MustCompile(`\bif_(?:pat|wst|oac|rt)_[A-Za-z0-9_\-]+`)
)

// Redact returns a copy of v with secrets removed by key name and by value.
func Redact(v any) any {
	switch t := v.(type) {
	case string:
		return redactString(t)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, item := range t {
			if redactKeys[strings.ToLower(k)] {
				out[k] = redacted
			} else {
				out[k] = Redact(item)
			}
		}
		return out
	case Fields:
		return Redact(map[string]any(t))
	case map[string]string:
		out := make(map[string]any, len(t))
		for k, item := range t {
			out[k] = item
		}
		return Redact(out)
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = Redact(item)
		}
		return out
	case []string:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = redactString(item)
		}
		return out
	default:
		return v
	}
}

func redactString(s string) string {
	s = RedactSecrets(s)
	s = urlCreds.ReplaceAllString(s, "${1}${2}***@")
	s = bearer.ReplaceAllString(s, "Bearer "+redacted)
	s = incidentflowKey.ReplaceAllString(s, redacted)
	return secretValue.ReplaceAllString(s, "${1}"+redacted)
}
