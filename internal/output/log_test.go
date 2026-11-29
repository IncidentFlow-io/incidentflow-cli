package output

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func capture(t *testing.T, logFormat, outFormat string) (*bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	var out, errb bytes.Buffer
	SetWriters(&out, &errb)
	if err := SetLogFormat(logFormat); err != nil {
		t.Fatal(err)
	}
	if err := SetFormat(outFormat); err != nil {
		t.Fatal(err)
	}
	now = func() time.Time { return time.Date(2026, 11, 29, 10, 0, 0, 123456000, time.UTC) }
	SetCommand("incidentflow cluster install")
	t.Cleanup(func() {
		SetWriters(os.Stdout, os.Stderr)
		jsonLogs, useJSON, command, now = false, false, "", time.Now
	})
	return &out, &errb
}

func records(t *testing.T, b *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(b.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("not a JSON line: %q (%v)", line, err)
		}
		out = append(out, rec)
	}
	return out
}

func TestJSONLogsMatchPlatformFormat(t *testing.T) {
	out, errb := capture(t, "json", "text")

	Done("helm_release_installed", "Helm release installed", Fields{"release": "agent"})
	Warn("helm diff failed")

	if out.Len() != 0 {
		t.Errorf("logs must not go to stdout, got %q", out.String())
	}
	recs := records(t, errb)
	if len(recs) != 2 {
		t.Fatalf("got %d records", len(recs))
	}
	r := recs[0]
	for k, want := range map[string]any{
		"timestamp": "2026-11-29T10:00:00.123456Z",
		"level":     "info",
		"event":     "helm_release_installed",
		"logger":    "incidentflow.cli",
		"service":   "incidentflow-cli",
		"command":   "incidentflow cluster install",
		"message":   "Helm release installed",
		"release":   "agent",
	} {
		if r[k] != want {
			t.Errorf("%s = %v, want %v", k, r[k], want)
		}
	}
	if recs[1]["level"] != "warning" {
		t.Errorf("warning level = %v", recs[1]["level"])
	}
}

func TestEnvEnablesJSONLogs(t *testing.T) {
	t.Setenv("INCIDENTFLOW_LOG_FORMAT", "json")
	_, errb := capture(t, "", "text")
	Info("hello")
	if recs := records(t, errb); len(recs) != 1 || recs[0]["event"] != "cli_message" {
		t.Errorf("unexpected records: %v", recs)
	}
}

func TestRedaction(t *testing.T) {
	_, errb := capture(t, "json", "text")
	Done("x", "calling with Authorization: Bearer abc.def and if_pat_SECRET123", Fields{
		"refresh_token":      "r-secret",
		"registration_token": "reg-secret",
		"nested":             map[string]any{"password": "p", "url": "redis://u:pw@host"},
		"user_code":          "ABCD-1234", // shown to the user on purpose
	})
	line := errb.String()
	for _, secret := range []string{"abc.def", "if_pat_SECRET123", "r-secret", "reg-secret", ":pw@"} {
		if strings.Contains(line, secret) {
			t.Errorf("secret %q leaked: %s", secret, line)
		}
	}
	if !strings.Contains(line, "ABCD-1234") {
		t.Errorf("user_code should stay visible: %s", line)
	}
}

func TestFatalJSONOutputWithoutJSONLogs(t *testing.T) {
	out, errb := capture(t, "text", "json")
	Info("progress is suppressed in --output json")
	Fatal(errors.New("boom"))

	if out.Len() != 0 {
		t.Errorf("stdout must stay empty on error, got %q", out.String())
	}
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(errb.Bytes(), &body); err != nil || body.Error.Message != "boom" {
		t.Errorf("unexpected stderr %q (%v)", errb.String(), err)
	}
}

func TestTextModeHasNoColorWhenNotTTY(t *testing.T) {
	_, errb := capture(t, "text", "text")
	Success("done")
	if strings.Contains(errb.String(), "\033[") {
		t.Errorf("colors written to a non-terminal: %q", errb.String())
	}
}
