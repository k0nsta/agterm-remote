package remote

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestMergeHooksTable(t *testing.T) {
	t.Helper()
	hookJSON := func(args string) string { return encodedHook(t, args) }
	tests := []struct {
		name        string
		existing    string
		wantChanged bool
		checks      []string
	}{
		{
			name:        "missing settings",
			existing:    "{}",
			wantChanged: true,
			checks: []string{
				`"UserPromptSubmit"`,
				hookJSON("status active --blink"),
				hookJSON("status blocked"),
				`"SessionStart"`,
				hookJSON("agent start"),
				`"SessionEnd"`,
				hookJSON("agent end"),
			},
		},
		{
			name:        "foreign keys kept",
			existing:    `{"enabled":true,"hooks":{"Other":[{"hooks":[{"type":"command","command":"echo keep"}]}]}}`,
			wantChanged: true,
			checks:      []string{`"enabled": true`, `"Other"`, `echo keep`},
		},
		{
			name:        "one bucket already wired",
			existing:    `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"$HOME/.local/bin/agr status active --blink"}]}]}}`,
			wantChanged: true,
			checks:      []string{`"PostToolUse"`, `"Stop"`},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Helper()
			got, changed, err := MergeHooks([]byte(test.existing))
			if err != nil {
				t.Fatalf("MergeHooks() error = %v", err)
			}
			if changed != test.wantChanged {
				t.Fatalf("MergeHooks() changed = %v, want %v", changed, test.wantChanged)
			}
			for _, check := range test.checks {
				if !bytes.Contains(got, []byte(check)) {
					t.Fatalf("MergeHooks() output missing %q:\n%s", check, got)
				}
			}
			if !json.Valid(got) || !strings.Contains(string(got), "\n  ") {
				t.Fatalf("MergeHooks() output is not indented JSON:\n%s", got)
			}
		})
	}
}

func TestMergeHooksReplacesLegacyCommands(t *testing.T) {
	t.Helper()
	hookJSON := func(args string) string { return encodedHook(t, args) }
	legacy := `{
  "hooks": {
    "UserPromptSubmit": [{"hooks": [{"type": "command", "command": "$HOME/.local/bin/agr active --blink"}]}],
    "PostToolUse": [{"hooks": [{"type": "command", "command": "/tmp/agr active --blink"}]}],
    "Notification": [{"matcher": "permission_prompt", "hooks": [{"type": "command", "command": "$HOME/.local/bin/agr blocked"}]}],
    "Stop": [{"hooks": [{"type": "command", "command": "$HOME/.local/bin/agr completed --auto-reset"}]}]
  }
}`
	got, changed, err := MergeHooks([]byte(legacy))
	if err != nil {
		t.Fatalf("MergeHooks() error = %v", err)
	}
	if !changed {
		t.Fatal("MergeHooks() changed = false, want legacy commands replaced")
	}
	if bytes.Contains(got, []byte("/agr active")) || bytes.Contains(got, []byte("/agr blocked")) || bytes.Contains(got, []byte("/agr completed")) {
		t.Fatalf("MergeHooks() left a legacy command:\n%s", got)
	}
	if n := bytes.Count(got, []byte(hookJSON("status active --blink"))); n != 2 {
		t.Fatalf("MergeHooks() active command count = %d, want 2", n)
	}
}

func TestMergeHooksIsIdempotent(t *testing.T) {
	t.Helper()
	first, changed, err := MergeHooks([]byte("{}"))
	if err != nil || !changed {
		t.Fatalf("first MergeHooks() = changed %v, error %v", changed, err)
	}
	second, changed, err := MergeHooks(first)
	if err != nil {
		t.Fatalf("second MergeHooks() error = %v", err)
	}
	if changed {
		t.Fatal("second MergeHooks() changed = true, want false")
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("idempotent output differs:\nfirst:\n%s\nsecond:\n%s", first, second)
	}
}

func TestMergeHooksRejectsMalformedSettings(t *testing.T) {
	t.Helper()
	for _, existing := range []string{"{", `{"hooks":{"Stop":{}}}`, "[]"} {
		if _, changed, err := MergeHooks([]byte(existing)); err == nil || changed {
			t.Fatalf("MergeHooks(%q) = changed %v, error %v; want refusal", existing, changed, err)
		}
	}
}

func TestMergeHooksEmptyInput(t *testing.T) {
	t.Helper()
	merged, changed, err := MergeHooks(nil)
	if err != nil || !changed || !json.Valid(merged) {
		t.Fatalf("MergeHooks(nil) = changed %v, error %v, JSON %q", changed, err, merged)
	}
}

func TestMergeHooksKeepsOneSessionEndHook(t *testing.T) {
	t.Helper()
	hookJSON := func(args string) string { return encodedHook(t, args) }
	existing := `{"hooks":{"SessionEnd":[{"hooks":[{"type":"command","command":"/usr/local/bin/agr agent end"}]}]}}`
	got, _, err := MergeHooks([]byte(existing))
	if err != nil {
		t.Fatalf("MergeHooks() error = %v", err)
	}
	if n := strings.Count(string(got), "agent end"); n != 1 {
		t.Fatalf("MergeHooks() has %d agent end hooks, want the old one repointed:\n%s", n, got)
	}
	if !strings.Contains(string(got), hookJSON("agent end")) {
		t.Fatalf("MergeHooks() kept the old agr path:\n%s", got)
	}
}

// encodedHook is agr's hook line for ARGS as it appears inside the JSON file.
func encodedHook(t *testing.T, args string) string {
	t.Helper()
	encoded, err := json.Marshal(agrHookCommand(args))
	if err != nil {
		t.Fatalf("encode hook: %v", err)
	}
	return strings.Trim(string(encoded), `"`)
}

func TestMergeHooksKeepsTheFileKeyOrder(t *testing.T) {
	t.Helper()
	existing := "{\n  \"zeta\": true,\n  \"model\": \"opus\",\n  \"hooks\": {\n    \"Stop\": [],\n    \"Other\": []\n  },\n  \"alpha\": 1.0\n}\n"
	got, _, err := MergeHooks([]byte(existing))
	if err != nil {
		t.Fatalf("MergeHooks() error = %v", err)
	}
	text := string(got)
	order := []string{`"zeta"`, `"model"`, `"hooks"`, `"Stop"`, `"Other"`, `"UserPromptSubmit"`, `"alpha": 1.0`}
	last := -1
	for _, key := range order {
		at := strings.Index(text, key)
		if at <= last {
			t.Fatalf("key %s out of order (at %d after %d):\n%s", key, at, last, text)
		}
		last = at
	}
}

func TestMergeHooksLeavesAWrapperScriptAlone(t *testing.T) {
	t.Helper()
	existing := `{"hooks":{"Notification":[{"matcher":"permission_prompt","hooks":[{"type":"command","command":"$HOME/.claude/hooks/agr-hook.sh status blocked"}]}]}}`
	got, _, err := MergeHooks([]byte(existing))
	if err != nil {
		t.Fatalf("MergeHooks() error = %v", err)
	}
	if n := strings.Count(string(got), "status blocked"); n != 1 {
		t.Fatalf("Notification has %d blocked hooks, want only the wrapper:\n%s", n, got)
	}
	if !strings.Contains(string(got), "agr-hook.sh status blocked") {
		t.Fatalf("the wrapper was rewritten:\n%s", got)
	}
}

func TestAgrHookCommandExitsQuietlyWithoutAgr(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	run := func() (string, error) {
		command := exec.Command("sh", "-c", agrHookCommand("status active --blink"))
		command.Env = append(os.Environ(), "HOME="+home)
		out, err := command.CombinedOutput()
		return string(out), err
	}
	if out, err := run(); err != nil || out != "" {
		t.Fatalf("hook without agr: err = %v, output %q; want a silent exit 0", err, out)
	}
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "agr"), []byte("#!/bin/sh\necho \"ran $*\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := run(); err != nil || out != "ran status active --blink\n" {
		t.Fatalf("hook with agr: err = %v, output %q", err, out)
	}
}

func TestMergeHooksShowsSentFiles(t *testing.T) {
	t.Helper()
	existing := `{"hooks":{"PostToolUse":[{"hooks":[{"type":"command","command":"$HOME/.local/bin/agr status active --blink"}]}]}}`
	got, changed, err := MergeHooks([]byte(existing))
	if err != nil || !changed {
		t.Fatalf("MergeHooks() = changed %v, error %v", changed, err)
	}
	var settings struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(got, &settings); err != nil {
		t.Fatal(err)
	}
	entries := settings.Hooks["PostToolUse"]
	if len(entries) != 2 || entries[0].Matcher != "" || entries[1].Matcher != "SendUserFile" {
		t.Fatalf("PostToolUse = %+v, want the active hook for every tool and sent-files for SendUserFile", entries)
	}
	if entries[1].Hooks[0].Command != agrHookCommand("sent-files") {
		t.Fatalf("sent-files command = %q", entries[1].Hooks[0].Command)
	}
	if _, again, err := MergeHooks(got); err != nil || again {
		t.Fatalf("second MergeHooks() = changed %v, error %v; want no change", again, err)
	}
}
