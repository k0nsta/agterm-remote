package remote

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/k0nsta/agterm-remote/internal/pkg/orderedjson"
)

const (
	hooksReadScript  = `p=$(readlink -f ~/.claude/settings.json 2>/dev/null || echo ~/.claude/settings.json); [ -e "$p" ] && cat "$p" || printf '{}'`
	hooksWriteScript = `p=$(readlink -f ~/.claude/settings.json 2>/dev/null || echo ~/.claude/settings.json); d=$(dirname "$p"); mkdir -p "$d"; if [ -e "$p" ]; then cp -p "$p" "$p.bak-agr"; fi; cat > "$p.tmp" && mv -f "$p.tmp" "$p"`
)

// skillWriteScript prints `written`, or `kept` when ~/.claude/skills/agr/SKILL.md
// exists without the agr-skill marker: the stdin is drained so ssh does not see
// a broken pipe. The marker text is skill.Marker.
const skillWriteScript = `d="$HOME/.claude/skills/agr"; t="$d/SKILL.md"; if [ -e "$t" ] && ! grep -q '^<!-- agr-skill ' "$t" 2>/dev/null; then cat >/dev/null; echo kept; exit 0; fi; mkdir -p "$d" && cat > "$t.tmp" && mv -f "$t.tmp" "$t" && echo written`

const agrHookPath = "$HOME/.local/bin/agr"

// sentFilesTool is Claude Code's tool that sends files to the user's apps.
const sentFilesTool = "SendUserFile"

// agrHookCommand is the hook line for `agr ARGS`. It exits 0 where the host
// script is not installed: ~/.claude is often synced between machines, and a
// Mac or a host without agr must not report a failing hook on every prompt.
func agrHookCommand(args string) string {
	return `[ -x "` + agrHookPath + `" ] || exit 0; "` + agrHookPath + `" ` + args
}

// MergeHooks adds or repairs agr's Claude Code hooks while preserving
// unrelated settings and hooks, and the file's key order. It performs no I/O;
// callers can refuse a malformed result before issuing the remote write
// command.
func MergeHooks(existing []byte) (merged []byte, changed bool, err error) {
	if len(bytes.TrimSpace(existing)) == 0 {
		existing = []byte("{}")
	}

	decoded, err := orderedjson.Decode(existing)
	if err != nil {
		return nil, false, fmt.Errorf("decode Claude Code settings: %w", err)
	}
	config, ok := decoded.(*orderedjson.Object)
	if !ok {
		return nil, false, errors.New("claude code settings root must be an object")
	}

	hooks, ok := config.Get("hooks")
	if !ok || hooks == nil {
		hooks = orderedjson.NewObject()
		config.Set("hooks", hooks)
	}
	hookConfig, ok := hooks.(*orderedjson.Object)
	if !ok {
		return nil, false, errors.New("claude code settings hooks must be an object")
	}

	for _, wanted := range []struct {
		event   string
		matcher string
		state   string
		args    string
	}{
		{event: "UserPromptSubmit", state: "active", args: "status active --blink"},
		{event: "PostToolUse", state: "active", args: "status active --blink"},
		{event: "Notification", matcher: "permission_prompt", state: "blocked", args: "status blocked"},
		{event: "Stop", state: "completed", args: "status completed --auto-reset"},
		// SessionStart and SessionEnd tell the host when the agent runs, so a
		// session recreated after a reboot resumes it, and only while it ran.
		{event: "SessionStart", state: "agent-start", args: "agent start"},
		{event: "SessionEnd", state: "agent-end", args: "agent end"},
		// Files Claude sends to the user's apps are shown on the Mac too.
		{event: "PostToolUse", matcher: sentFilesTool, state: "sent-files", args: "sent-files"},
	} {
		var didChange bool
		didChange, err = mergeHookEvent(hookConfig, wanted.event, wanted.matcher, wanted.state, agrHookCommand(wanted.args))
		if err != nil {
			return nil, false, err
		}
		changed = changed || didChange
	}

	formatted, err := orderedjson.MarshalIndent(config, "", "  ")
	if err != nil {
		return nil, false, fmt.Errorf("encode Claude Code settings: %w", err)
	}
	return append(formatted, '\n'), changed, nil
}

func mergeHookEvent(config *orderedjson.Object, event, matcher, state, wantCommand string) (bool, error) {
	value, exists := config.Get(event)
	if !exists || value == nil {
		config.Set(event, []any{canonicalHookEntry(matcher, wantCommand)})
		return true, nil
	}
	bucket, ok := value.([]any)
	if !ok {
		return false, fmt.Errorf("claude code hook %q must be an array", event)
	}

	found := false
	changed := false
	for _, entryValue := range bucket {
		entry, ok := entryValue.(*orderedjson.Object)
		if !ok {
			continue
		}
		hooksValue, _ := entry.Get("hooks")
		hookValues, ok := hooksValue.([]any)
		if !ok {
			continue
		}
		for _, hookValue := range hookValues {
			hook, ok := hookValue.(*orderedjson.Object)
			if !ok {
				continue
			}
			commandValue, _ := hook.Get("command")
			command, ok := commandValue.(string)
			if !ok {
				continue
			}
			hookState, direct := agrHookState(command)
			if hookState != state {
				continue
			}
			found = true
			if matcher != "" {
				if got, _ := entry.Get("matcher"); got != matcher {
					entry.Set("matcher", matcher)
					changed = true
				}
			}
			// A wrapper of the user's own (a script that runs agr) does the
			// job already; only a direct agr call is brought to the current line.
			if direct && command != wantCommand {
				hook.Set("command", wantCommand)
				changed = true
			}
		}
	}
	if !found {
		config.Set(event, append(bucket, canonicalHookEntry(matcher, wantCommand)))
		changed = true
	}
	return changed, nil
}

func canonicalHookEntry(matcher, command string) *orderedjson.Object {
	hook := orderedjson.NewObject()
	hook.Set("type", "command")
	hook.Set("command", command)
	entry := orderedjson.NewObject()
	if matcher != "" {
		entry.Set("matcher", matcher)
	}
	entry.Set("hooks", []any{hook})
	return entry
}

// agrHookState returns the agr state a hook command reports ("" for none),
// and whether it calls agr itself rather than through a wrapper script whose
// name starts with agr (agr-hook.sh status blocked).
func agrHookState(command string) (string, bool) {
	parts := strings.Fields(command)
	for index, part := range parts {
		part = strings.Trim(part, "\"'")
		base := part[strings.LastIndex(part, "/")+1:]
		direct := base == "agr"
		if !direct && !strings.HasPrefix(base, "agr-") {
			continue
		}
		stateIndex := index + 1
		if stateIndex < len(parts) && parts[stateIndex] == "sent-files" {
			return "sent-files", direct
		}
		if stateIndex+1 < len(parts) && parts[stateIndex] == "agent" {
			switch parts[stateIndex+1] {
			case "start":
				return "agent-start", direct
			case "end":
				return "agent-end", direct
			}
		}
		if stateIndex < len(parts) && parts[stateIndex] == "status" {
			stateIndex++
		}
		if stateIndex >= len(parts) {
			continue
		}
		switch parts[stateIndex] {
		case "active", "blocked", "completed":
			return parts[stateIndex], direct
		}
	}
	return "", false
}
