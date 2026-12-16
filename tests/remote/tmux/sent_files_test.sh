#!/bin/sh
set -eu

test_dir=$(CDPATH= cd -- "$(dirname "$0")" && pwd)
# shellcheck disable=SC1091
. "$test_dir/../lib.sh"

start_ctl_server
printf 'o 2\nokx 0\n' > "$CTL_DIR/reply"
: > "$CTL_DIR/mode"

"$REAL_TMUX" -L agr-test new-session -d -s owned
"$REAL_TMUX" -L agr-test set-option -t '=owned:' @agr 1
TMUX_PANE=$("$REAL_TMUX" -L agr-test list-panes -s -t '=owned' -F '#{pane_id}')
AGTERM_SESSION_ID=row-1
AGTERM_PANE=left
export TMUX_PANE AGTERM_SESSION_ID AGTERM_PANE

shot=$REMOTE_TEST_TMP/shot.png
notes=$REMOTE_TEST_TMP/notes.md
printf '\211PNG\r\n\032\nfake' > "$shot"
printf '# Checklist\n\n- header & footer\n' > "$notes"

hook() { # hook FILE...: the PostToolUse input of SendUserFile for FILEs
	files=
	for file in "$@"; do files="$files${files:+,}\"$file\""; done
	# Like Claude Code, end the hook's process group as soon as the hook returns.
	printf '{"tool_name":"SendUserFile","tool_input":{"files":[%s],"caption":"Review <pairs>"}}' "$files" |
		python3 -c '
import os, signal, subprocess, sys
hook = subprocess.Popen(sys.argv[1:], start_new_session=True)
hook.wait()
try:
    os.killpg(hook.pid, signal.SIGKILL)
except ProcessLookupError:
    pass
' "$REMOTE_SCRIPT" sent-files
}

# wait_call N: the bridge got its Nth connection (the hook ships in the background).
wait_call() {
	tries=0
	until [ "$(cat "$CTL_DIR/conns" 2>/dev/null || echo 0)" -ge "$1" ] && [ -s "$CTL_DIR/header" ]; do
		tries=$((tries + 1))
		[ "$tries" -lt 100 ] || { printf 'no bridge call %s\n' "$1" >&2; cat "$HOME/.cache/agr/sent-files.log" >&2 2>/dev/null; exit 1; }
		sleep 0.1
	done
}

# Outside an agr row (no proxy socket in the environment): nothing is sent.
hook "$shot"
sleep 0.5
[ ! -e "$CTL_DIR/conns" ] || { printf '%s\n' 'a non-agr row reached the bridge' >&2; exit 1; }

AGTERM_SOCKET=agr-proxy
export AGTERM_SOCKET

# One image opens as an image page on the caller's own pane.
hook "$shot"
wait_call 1
header=$(cat "$CTL_DIR/header")
assert_contains '"argv":["session","overlay","open","--image","@0.png","--target","row-1","--pane","left"]' "$header" 'one image is an image page'

# Several files open as one page, the image inline and the markdown as text.
rm -f "$CTL_DIR/header"
hook "$shot" "$notes" "$REMOTE_TEST_TMP/missing.png"
wait_call 2
tries=0
until grep -q '</html>' "$CTL_DIR/body" 2>/dev/null; do
	tries=$((tries + 1))
	[ "$tries" -lt 100 ] || break
	sleep 0.1
done
assert_contains '"argv":["session","overlay","open","--html","@0","--target","row-1","--pane","left"]' "$(cat "$CTL_DIR/header")" 'several files are one page'
body=$(cat "$CTL_DIR/body")
assert_contains 'data:image/png;base64,' "$body" 'the image is inline'
assert_contains 'header &amp; footer' "$body" 'the markdown is escaped text'
assert_contains 'Review &lt;pairs&gt;' "$body" 'the caption is the title'
assert_not_contains 'missing.png' "$body" 'a file that does not exist is skipped'

# Nothing that exists: no call.
rm -f "$CTL_DIR/header"
hook "$REMOTE_TEST_TMP/missing.png"
sleep 0.5
assert_eq 2 "$(cat "$CTL_DIR/conns")" 'no files, no call'
