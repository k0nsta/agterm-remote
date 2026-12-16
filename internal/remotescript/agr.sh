#!/bin/sh
set -eu

AGR_VERSION="@VERSION@"

have() {
	command -v "$1" >/dev/null 2>&1
}

usage() {
	printf '%s\n' "agr $AGR_VERSION — remote session bridge" >&2
	printf '%s\n' "usage: agr {attach|sessions|remembered|cwd|reap|paste-put|status|agent|sent-files|ctl|--version} ..." >&2
	exit "${1:-2}"
}

valid_token() {
	case "${1:-}" in
		''|.*|-*|*[!A-Za-z0-9_.-]*) return 1 ;;
		*) return 0 ;;
	esac
}

valid_state() {
	case "${1:-}" in
		idle|active|completed|blocked) return 0 ;;
		*) return 1 ;;
	esac
}

if [ -f "$HOME/.config/agr/env" ]; then
	# shellcheck disable=SC1091
	. "$HOME/.config/agr/env"
fi

: "${AGR_MUX:=tmux}"
: "${AGR_SOCK:=$HOME/.cache/agr/bridge.sock}"

if [ -z "${AGR_RELAY:-}" ]; then
	# Match the -U flag itself: a bare 'U' also matches words like "UDP" or
	# "Usage" in help text, which would select nc on a build that cannot do
	# Unix sockets at all.
	if have nc && nc -h 2>&1 | grep -q -- '-U'; then
		AGR_RELAY=nc
	elif have python3; then
		AGR_RELAY=python3
	elif have socat; then
		AGR_RELAY=socat
	else
		AGR_RELAY=
	fi
fi

export AGR_MUX AGR_SOCK AGR_RELAY ZMX_DIR

header() {
	printf 'agr\t%s\n' "$AGR_VERSION"
}

tmux_option() {
	n=$1
	key=$2
	tmux show-option -t "=$n:" -qv "$key" 2>/dev/null || :
}

tmux_owned() {
	n=$1
	[ "$(tmux_option "$n" @agr)" = 1 ] || [ -n "$(tmux_option "$n" @agr_target)" ]
}

tmux_state() {
	n=$1
	label=$(tmux_option "$n" @agr_state)
	if [ -z "$label" ]; then
		printf '%s|%s\n' - -
		return 0
	fi

	case "$label" in
		*@*)
			state=${label%@*}
			epoch=${label##*@}
			;;
		*)
			printf '%s|%s\n' - -
			return 0
			;;
	esac
	if ! valid_state "$state"; then
		printf '%s|%s\n' - -
		return 0
	fi
	case "$epoch" in
		''|*[!0-9]*)
			printf '%s|%s\n' - -
			return 0
			;;
		*) ;;
	esac
	now=$(date +%s)
	idle=$((now - epoch))
	[ "$idle" -ge 0 ] || idle=0
	printf '%s|%s\n' "$state" "$idle"
}

tmux_commands() {
	n=$1
	commands=$(tmux list-panes -s -t "=$n" -F '#{pane_current_command}' 2>/dev/null | sort -u || :)
	non_shell=
	shells=
	while IFS= read -r command; do
		[ -n "$command" ] || continue
		case "$command" in
			sh|bash|zsh|fish|dash)
			if [ -n "$shells" ]; then shells="$shells,$command"; else shells="$command"; fi
				;;
			*)
				if [ -n "$non_shell" ]; then non_shell="$non_shell,$command"; else non_shell="$command"; fi
				;;
		esac
	done <<EOF
$commands
EOF
	if [ -n "$non_shell" ]; then
		printf '%s' "$non_shell"
	elif [ -n "$shells" ]; then
		printf '%s' "$shells"
	else
		printf '%s' -
	fi
}

tmux_sessions() {
	list=$(tmux list-sessions -F '#{session_name}' 2>/dev/null || :)
	while IFS= read -r n; do
		[ -n "$n" ] || continue
		if ! tmux_owned "$n"; then
			continue
		fi
		attached=$(tmux display-message -p -t "=$n:" '#{session_attached}' 2>/dev/null || :)
		[ -n "$attached" ] || attached=0
		state_idle=$(tmux_state "$n")
		state=${state_idle%|*}
		idle=${state_idle#*|}
		cmds=$(tmux_commands "$n")
		printf '%s\t%s\t%s\t%s\t%s\n' "$n" "$attached" "$idle" "$cmds" "$state"
	done <<EOF
$list
EOF
}

# Ms is the capability tmux uses to write the outer terminal's clipboard. Its
# own copy mode (a mouse selection under `mouse on`) sends OSC 52 with an
# empty selection field, and mosh 1.4 forwards OSC 52 only when that field is
# exactly "c" — so over mosh a selection never reached the Mac clipboard while
# a program's own "52;c;" (Claude Code) did. Fill an empty field with "c" and
# pass a non-empty one through. A server option: no tmux.conf edit, applies to
# every client attached afterwards, re-applied per attach in case the server
# restarted. ghostty over plain ssh accepts both forms.
AGR_TMUX_MS='Ms=\E]52;%?%p1%l%t%p1%s%ec%;;%p2%s\007'

tmux_clipboard_override() {
	case "$(tmux show-options -sv terminal-overrides 2>/dev/null || :)" in
		*"$AGR_TMUX_MS"*) ;;
		*) tmux set-option -sa terminal-overrides "*:$AGR_TMUX_MS" 2>/dev/null || : ;;
	esac
}

# Session memory: where a session worked and whether Claude ran in it, kept on
# disk so attach can recreate a session that a host reboot killed. One file per
# session name with key=value lines; the agent hooks keep it current.
AGR_STATE_DIR=$HOME/.cache/agr/sessions

# remember NAME KEY VALUE sets one line of NAME's file; an empty VALUE drops it.
remember() {
	valid_token "$1" || return 0
	case "$3" in
		*'
'*) return 0 ;;
	esac
	mkdir -p "$AGR_STATE_DIR" 2>/dev/null || return 0
	f=$AGR_STATE_DIR/$1
	tmp=$f.$$
	if {
		if [ -f "$f" ]; then grep -v -e "^$2=" -e '^at=' "$f" || :; fi
		if [ -n "$3" ]; then printf '%s=%s\n' "$2" "$3"; fi
		printf 'at=%s\n' "$(date +%s)"
	} >"$tmp" 2>/dev/null; then
		mv -f "$tmp" "$f" 2>/dev/null || rm -f "$tmp"
	else
		rm -f "$tmp"
	fi
	return 0
}

# recall NAME KEY prints KEY's value from NAME's file, or nothing.
recall() {
	[ -f "$AGR_STATE_DIR/$1" ] || return 0
	sed -n "s/^$2=//p" "$AGR_STATE_DIR/$1" | sed -n '1p'
}

forget() {
	valid_token "$1" || return 0
	rm -f "$AGR_STATE_DIR/$1"
}

# AGR_STATE_TTL drops the memory of a session nobody touched for 30 days.
AGR_STATE_TTL=2592000

# remembered prints one line per remembered session: name, seconds since it
# was last active, its directory, its agent, and 1 when the directory still
# exists. Memories older than AGR_STATE_TTL are removed instead.
remembered() {
	[ -d "$AGR_STATE_DIR" ] || return 0
	now=$(date +%s)
	for f in "$AGR_STATE_DIR"/*; do
		[ -f "$f" ] || continue
		name=${f##*/}
		valid_token "$name" || continue
		at=$(recall "$name" at)
		case "$at" in
			''|*[!0-9]*) at=$(stat -c %Y "$f" 2>/dev/null || stat -f %m "$f" 2>/dev/null || printf '%s' "$now") ;;
		esac
		age=$((now - at))
		[ "$age" -ge 0 ] || age=0
		if [ "$age" -gt "$AGR_STATE_TTL" ]; then
			rm -f "$f"
			continue
		fi
		dir=$(recall "$name" cwd)
		case "$dir" in
			*'	'*) dir= ;;
		esac
		exists=0
		[ -z "$dir" ] || [ ! -d "$dir" ] || exists=1
		printf '%s\t%s\t%s\t%s\t%s\n' "$name" "$age" "$dir" "$(recall "$name" agent)" "$exists"
	done
}

# hook_input holds a Claude Code hook's JSON, read from stdin once.
hook_input=
read_hook_input() {
	[ ! -t 0 ] || return 0
	hook_input=$(cat) || hook_input=
	return 0
}

# hook_field KEY prints a string field of the hook's JSON, or nothing.
hook_field() {
	printf '%s\n' "$hook_input" | sed -n "s/.*\"$1\"[[:space:]]*:[[:space:]]*\"\([^\"]*\)\".*/\1/p" | sed -n '1p'
}

# valid_conversation accepts a Claude conversation id: hex digits and dashes,
# so it is safe in a file name.
valid_conversation() {
	case "$1" in
		''|*[!0-9A-Fa-f-]*) return 1 ;;
	esac
	return 0
}

# hook_transcript_dir prints the directory of the hook's transcript, where
# Claude keeps every conversation of the project.
hook_transcript_dir() {
	tp=$(hook_field transcript_path)
	case "$tp" in
		/*/*) printf '%s\n' "${tp%/*}" ;;
		*) return 1 ;;
	esac
}

# continued_in FROM TO DIR succeeds when Claude recorded that conversation FROM
# continues in TO: the "continued-in" line /background writes into FROM's
# transcript when it forks the conversation out of its pane.
continued_in() {
	[ -f "$3/$1.jsonl" ] || return 1
	grep -qF "\"continuedInSessionId\":\"$2\"" "$3/$1.jsonl"
}

# conversation_session prints the session a pane-less hook belongs to: the
# one remembering the hook's conversation, or the one whose conversation was
# forked into it (which then remembers the new one). Exactly one match counts.
conversation_session() {
	id=$(hook_field session_id)
	valid_conversation "$id" || return 1
	[ -d "$AGR_STATE_DIR" ] || return 1
	dir=$(hook_transcript_dir) || dir=
	same=
	same_count=0
	forked=
	forked_count=0
	for f in "$AGR_STATE_DIR"/*; do
		[ -f "$f" ] || continue
		name=${f##*/}
		valid_token "$name" || continue
		known=$(recall "$name" claude_session)
		valid_conversation "$known" || continue
		if [ "$known" = "$id" ]; then
			same=$name
			same_count=$((same_count + 1))
		elif [ -n "$dir" ] && continued_in "$known" "$id" "$dir"; then
			forked=$name
			forked_count=$((forked_count + 1))
		fi
	done
	if [ "$same_count" -gt 0 ]; then
		[ "$same_count" -eq 1 ] || return 1
		printf '%s\n' "$same"
		return 0
	fi
	[ "$forked_count" -eq 1 ] || return 1
	remember "$forked" claude_session "$id"
	printf '%s\n' "$forked"
}

# pane_less says whether a hook must be placed by its conversation: Claude
# Code's background sessions run outside any pane, and inherit the daemon's
# environment, so their pane variables can name another session.
pane_less() {
	[ "${CLAUDE_CODE_SESSION_KIND:-}" = bg ]
}

# moved_on NAME ID succeeds when NAME's conversation was forked out of ID: the
# Claude left in the pane still runs ID and must not take the session back.
moved_on() {
	known=$(recall "$1" claude_session)
	valid_conversation "$known" || return 1
	[ "$known" != "$2" ] || return 1
	tdir=$(hook_transcript_dir) || return 1
	continued_in "$2" "$known" "$tdir"
}

# remember_agent records, from a Claude Code hook, where the agent works and
# its conversation id (from the hook's JSON), so a recreated session can
# resume it.
remember_agent() {
	[ -n "${CLAUDE_PROJECT_DIR:-}" ] || return 0
	remember "$1" cwd "$CLAUDE_PROJECT_DIR"
	remember "$1" agent claude
	id=$(hook_field session_id)
	valid_conversation "$id" || return 0
	! moved_on "$1" "$id" || return 0
	remember "$1" claude_session "$id"
	return 0
}

# sent_files is Claude Code's PostToolUse hook for SendUserFile, the tool that
# sends files to the user's Claude apps: in a remote row the terminal shows only
# their paths, so the files are also shown as a page on the Mac. One file opens
# as its own kind of page; several open as one page, images inline. Shipping
# them can take seconds, so it runs in the background and Claude never waits.
sent_files() {
	read_hook_input
	[ "${AGTERM_SOCKET:-}" = agr-proxy ] && [ -n "${AGTERM_SESSION_ID:-}" ] || return 0
	have python3 || return 0
	sent_dir=$(mktemp -d "${TMPDIR:-/tmp}/agr-sent.XXXXXX") || return 0
	sent_py='
import base64, html, json, os, sys

IMAGES = {"png": "image/png", "jpg": "image/jpeg", "jpeg": "image/jpeg", "gif": "image/gif", "webp": "image/webp"}
MARKDOWN = ("md", "markdown")
PAGES = ("html", "htm")
BUDGET = 30 << 20  # under the bridge limit for one call
TEXT_LIMIT = 256 << 10

try:
    data = json.loads(sys.stdin.read() or "{}")
except ValueError:
    sys.exit(0)
tool = data.get("tool_input") or {}
files = [f for f in tool.get("files") or [] if isinstance(f, str) and os.path.isfile(f)]
caption = tool.get("caption") if isinstance(tool.get("caption"), str) else ""
if not files:
    sys.exit(0)

def ext(path):
    return os.path.splitext(path)[1].lstrip(".").lower()

def text_of(path):
    with open(path, "rb") as handle:
        raw = handle.read(TEXT_LIMIT + 1)
    try:
        text = raw[:TEXT_LIMIT].decode("utf-8")
    except UnicodeDecodeError:
        return None
    return text + ("\n…" if len(raw) > TEXT_LIMIT else "")

if len(files) == 1:
    path, kind = files[0], ext(files[0])
    if kind in IMAGES:
        option = "--image"
    elif kind in MARKDOWN:
        option = "--markdown"
    elif kind in PAGES:
        option = "--html"
    elif text_of(path) is not None:
        option = "--text"
    else:
        sys.exit(0)
    print(option)
    print(path)
    sys.exit(0)

parts, skipped, used = [], [], 0
for path in files:
    name = html.escape(os.path.basename(path))
    kind = ext(path)
    if kind in IMAGES:
        size = os.path.getsize(path) * 4 // 3
        if used + size > BUDGET:
            skipped.append(path)
            continue
        used += size
        with open(path, "rb") as handle:
            encoded = base64.b64encode(handle.read()).decode("ascii")
        parts.append("<section><h2>%s</h2><img alt=\"%s\" src=\"data:%s;base64,%s\"></section>" % (name, name, IMAGES[kind], encoded))
        continue
    text = text_of(path)
    if text is None or used + len(text) > BUDGET:
        skipped.append(path)
        continue
    used += len(text)
    parts.append("<section><h2>%s</h2><pre>%s</pre></section>" % (name, html.escape(text)))
if skipped:
    parts.append("<section><h2>Not shown</h2><pre>%s</pre></section>" % html.escape("\n".join(skipped)))

page = os.path.join(sys.argv[1], "sent.html")
with open(page, "w", encoding="utf-8") as handle:
    handle.write("""<!doctype html><html><head><meta charset="utf-8"><title>%s</title><style>
:root { color-scheme: light dark; }
body { font: 14px -apple-system, system-ui, sans-serif; margin: 0 auto; padding: 16px 24px; max-width: 1600px; }
h1 { font-size: 18px; } h2 { font-size: 13px; opacity: .7; margin: 24px 0 8px; }
img { max-width: 100%%; border: 1px solid rgba(127,127,127,.3); }
pre { white-space: pre-wrap; padding: 12px; border: 1px solid rgba(127,127,127,.3); }
</style></head><body><h1>%s</h1>%s</body></html>""" % (html.escape(caption or "Sent files"), html.escape(caption or "%d files" % len(files)), "".join(parts)))
print("--html")
print(page)
'
	if ! sent_args=$(printf '%s' "$hook_input" | python3 -c "$sent_py" "$sent_dir") || [ -z "$sent_args" ]; then
		rm -rf "$sent_dir"
		return 0
	fi
	sent_option=$(printf '%s\n' "$sent_args" | sed -n '1p')
	sent_path=$(printf '%s\n' "$sent_args" | sed -n '2p')
	# Claude Code ends the hook's process group once the hook returns, so the
	# call runs in a session of its own, and the hook returns only once it is
	# there. A failure goes to the log, not to Claude.
	sent_log=$HOME/.cache/agr/sent-files.log
	mkdir -p "${sent_log%/*}"
	sent_detach='
import os, sys
ready, told = os.pipe()
if os.fork() == 0:
    os.close(ready)
    os.setsid()
    os.close(told)
    os.execvp(sys.argv[1], sys.argv[1:])
os.close(told)
os.read(ready, 1)
'
	# shellcheck disable=SC2016
	python3 -c "$sent_detach" sh -c '
		if ! "$1" ctl session overlay open "$2" "$3" --target "$4" --pane "$5" >/dev/null 2>>"$7"; then
			printf "%s: the page for %s did not open\n" "$(date)" "$3" >>"$7"
		fi
		rm -rf "$6"
	' sh "$0" "$sent_option" "$sent_path" "$AGTERM_SESSION_ID" "${AGTERM_PANE:-left}" "$sent_dir" "$sent_log" </dev/null >/dev/null 2>&1
	return 0
}

# forget_agent marks Claude as quit, unless the quitting Claude ran an older
# conversation than the one the session remembers.
forget_agent() {
	id=$(hook_field session_id)
	known=$(recall "$1" claude_session)
	if [ -n "$id" ] && [ -n "$known" ] && [ "$id" != "$known" ]; then
		return 0
	fi
	remember "$1" agent ""
	remember "$1" claude_session ""
}

# restore_session fills in what a session that no longer exists was doing:
# its directory, and Claude resumed in it. --cwd, --command and --fresh win.
restore_session() {
	[ "$attach_fresh" = 0 ] || return 0
	[ -f "$AGR_STATE_DIR/$1" ] || return 0
	restored=
	if [ -z "$attach_cwd" ]; then
		dir=$(recall "$1" cwd)
		case "$dir" in
			/*) if [ -d "$dir" ]; then attach_cwd=$dir; restored="in $dir"; fi ;;
		esac
	fi
	if [ -z "$attach_command" ] && [ "$(recall "$1" agent)" = claude ]; then
		id=$(recall "$1" claude_session)
		case "$id" in
			''|*[!0-9A-Fa-f-]*) resume='claude --continue' ;;
			# A conversation that never saved a message cannot be resumed:
			# start a new one in its place rather than leave a bare shell.
			*) resume="claude --resume $id || claude" ;;
		esac
		attach_command="\"\${SHELL:-/bin/sh}\" -lc '$resume'"
		restored="${restored:+$restored, }resuming Claude"
	fi
	[ -z "$restored" ] || printf 'agr: restoring %s %s\n' "$1" "$restored" >&2
	return 0
}

tmux_attach() {
	n=$1
	if ! tmux has-session -t "=$n" 2>/dev/null; then
		restore_session "$n"
		set -- new-session -d -s "$n"
		if [ -n "$attach_cwd" ]; then
			# -c is format-expanded: a literal # must be doubled, or a path
			# like /d/a#{x} lands in $HOME (and #() would run a command).
			set -- "$@" -c "$(printf '%s' "$attach_cwd" | sed 's/#/##/g')"
		fi
		while IFS= read -r pair; do
			[ -z "$pair" ] || set -- "$@" -e "$pair"
		done <<EOF
$attach_env
EOF
		# CMD runs once, in the new session only, and leaves a login shell.
		[ -z "$attach_command" ] || set -- "$@" "$attach_command
exec \"\${SHELL:-/bin/sh}\" -l"
		tmux "$@"
	else
		dir=$(tmux_cwd "$n")
		case "$dir" in
			/*) remember "$n" cwd "$dir" ;;
		esac
		# A re-attach reaches new windows and panes only; the running shell
		# keeps the values it started with.
		while IFS= read -r pair; do
			[ -z "$pair" ] || tmux set-environment -t "=$n" "${pair%%=*}" "${pair#*=}" 2>/dev/null || :
		done <<EOF
$attach_env
EOF
	fi
	tmux set-option -t "=$n:" @agr 1
	[ -z "$attach_parent" ] || tmux set-option -t "=$n:" @agr_parent "$attach_parent"
	tmux_clipboard_override
	exec tmux attach -t "=$n"
}

tmux_cwd() {
	tmux display-message -p -t "=$1:" '#{pane_current_path}' 2>/dev/null || :
}

# tmux_children prints the owned sessions recorded as children of $1 — the
# side-pane sessions `agr open --parent` created for it.
tmux_children() {
	parent=$1
	sessions=$(tmux_list_names) || return 1
	while IFS= read -r child; do
		[ -n "$child" ] || continue
		tmux_owned "$child" || continue
		[ "$(tmux_option "$child" @agr_parent)" = "$parent" ] || continue
		printf '%s\n' "$child"
	done <<EOF
$sessions
EOF
}

# tmux_reap kills $1 and every child recorded for it. Children whose parent
# is already gone are still reaped, so a parent ended by hand never strands
# its side panes.
# tmux_list_names lists session names. No server at all is an empty list;
# any other failure (a client/server protocol mismatch after an upgrade, a
# socket it cannot open) fails, so it is never mistaken for "no sessions".
tmux_list_names() {
	if names=$(tmux list-sessions -F '#{session_name}' 2>&1); then
		printf '%s\n' "$names"
		return 0
	fi
	case "$names" in
		*"no server running"*|*"error connecting to"*"No such file or directory"*) return 0 ;;
	esac
	printf 'agr: tmux query failed: %s\n' "$names" >&2
	return 1
}

# tmux_session_state prints present or absent for $1, and fails on a query
# error: only an absent answer may become reap's missing-session exit.
tmux_session_state() {
	if out=$(tmux has-session -t "=$1" 2>&1); then
		printf 'present\n'
		return 0
	fi
	case "$out" in
		*"can't find session"*|*"no server running"*|*"error connecting to"*"No such file or directory"*)
			printf 'absent\n'
			return 0
			;;
	esac
	printf 'agr: tmux query failed: %s\n' "$out" >&2
	return 1
}

tmux_reap() {
	n=$1
	state=$(tmux_session_state "$n") || return 1
	children=$(tmux_children "$n") || return 1
	if [ "$state" = present ]; then
		if ! tmux_owned "$n"; then
			printf "agr: '%s' exists but is not agr-managed\n" "$n" >&2
			return 1
		fi
		tmux kill-session -t "=$n"
		forget "$n"
		printf 'killed %s\n' "$n"
	elif [ -f "$AGR_STATE_DIR/$n" ]; then
		forget "$n"
		printf 'forgot %s\n' "$n"
	elif [ -z "$children" ]; then
		printf "agr: no session '%s'\n" "$n" >&2
		return "$AGR_NO_SESSION"
	fi
	while IFS= read -r child; do
		[ -n "$child" ] || continue
		tmux kill-session -t "=$child" 2>/dev/null && forget "$child" && printf 'killed %s\n' "$child"
	done <<EOF
$children
EOF
	return 0
}

relay() {
	n=$1
	state=$2
	shift 2
	valid_token "$n" || return 0

	args=
	for arg in "$@"; do
		case "$arg" in
			--blink|--auto-reset)
				if [ -n "$args" ]; then args="$args,\"$arg\""; else args="\"$arg\""; fi
				;;
			*) ;;
		esac
	done
	payload=$(printf '{"cmd":"session-status","session":"%s","state":"%s","args":[%s]}\n' "$n" "$state" "$args")

	case "$AGR_RELAY" in
		nc)
			if printf '%s' "$payload" | nc -U -w1 "$AGR_SOCK"; then :; fi
			;;
		python3)
			if printf '%s' "$payload" | python3 -c '
import socket
import sys

sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
sock.settimeout(1)
sock.connect(sys.argv[1])
sock.sendall(sys.stdin.buffer.read())
' "$AGR_SOCK"; then :; fi
			;;
		socat)
			# Bounded like the nc (-w1) and python3 (settimeout) relays, in
			# both phases: connect-timeout=1 bounds the connect itself (a
			# present socket whose accept backlog is full would otherwise
			# block), -T2 bounds inactivity once connected (a forwarded socket
			# whose ssh peer stopped accepting). A blocked hook stalls the
			# agent turn, which is the one thing this script must never do.
			if printf '%s' "$payload" | socat -T2 - "UNIX-CONNECT:$AGR_SOCK,connect-timeout=1"; then :; fi
			;;
		*) : ;;
	esac
	return 0
}

# tmux_current_session prints the agr-owned session the calling pane belongs
# to, and fails (printing nothing) outside tmux or outside an owned session.
tmux_current_session() {
	[ -n "${TMUX_PANE:-}" ] || return 1
	cur=$(tmux display-message -p -t "$TMUX_PANE" '#{session_name}' 2>/dev/null) || return 1
	[ -n "$cur" ] || return 1
	tmux_owned "$cur" || return 1
	printf '%s\n' "$cur"
}

# tmux_hook_session prints the session a Claude hook belongs to: its pane's,
# or, outside a pane, its conversation's.
tmux_hook_session() {
	if ! pane_less && tmux_current_session; then
		return 0
	fi
	n=$(conversation_session) || return 1
	tmux_owned "$n" || return 1
	printf '%s\n' "$n"
}

tmux_status() {
	state=$1
	shift
	read_hook_input
	n=$(tmux_hook_session) || exit 0
	label="$state@$(date +%s)"
	if ! tmux set-option -t "=$n:" @agr_state "$label" 2>/dev/null; then
		exit 0
	fi
	remember_agent "$n"
	relay "$n" "$state" "$@"
	exit 0
}

zmx_value() {
	line=$1
	key=$2
	tab=$(printf '\t')
	while [ -n "$line" ]; do
		case "$line" in
			*"$tab"*)
				field=${line%%"$tab"*}
				line=${line#*"$tab"}
				;;
			*)
				field=$line
				line=
				;;
		esac
		case "$field" in
			"$key"=*)
				printf '%s\n' "${field#*=}"
				return 0
				;;
		esac
	done
	return 1
}

zmx_state() {
	line=$1
	label=$(zmx_value "$line" agr_state 2>/dev/null || :)
	if [ -z "$label" ]; then
		printf '%s|%s\n' - -
		return 0
	fi

	case "$label" in
		*@*)
			state=${label%@*}
			epoch=${label##*@}
			;;
		*)
			printf '%s|%s\n' - -
			return 0
			;;
	esac
	if ! valid_state "$state"; then
		printf '%s|%s\n' - -
		return 0
	fi
	case "$epoch" in
		''|*[!0-9]*)
			printf '%s|%s\n' - -
			return 0
			;;
		*) ;;
	esac
	now=$(date +%s)
	idle=$((now - epoch))
	[ "$idle" -ge 0 ] || idle=0
	printf '%s|%s\n' "$state" "$idle"
}

zmx_command() {
	current=$1
	deepest=
	depth=0
	while [ "$depth" -lt 8 ]; do
		children=$(pgrep -P "$current" 2>/dev/null || :)
		[ -n "$children" ] || break
		child=$(printf '%s\n' "$children" | sed -n '1p')
		[ -n "$child" ] || break
		deepest=$child
		current=$child
		depth=$((depth + 1))
	done
	if [ -n "$deepest" ]; then
		command=$(ps -p "$deepest" -o comm= 2>/dev/null || :)
		[ -n "$command" ] && { printf '%s' "$command"; return 0; }
	fi
	printf '%s' -
}

zmx_sessions() {
	list=$(zmx list 2>/dev/null || :)
	tab=$(printf '\t')
	while IFS= read -r line; do
		[ -n "$line" ] || continue
		case "$line" in
			'→ '*) line=${line#'→ '};;
		esac
		name=${line%%"$tab"*}
		name=${name#name=}
		valid_token "$name" || continue
		[ "$(zmx_value "$line" agr 2>/dev/null || :)" = 1 ] || continue
		attached=$(zmx_value "$line" clients 2>/dev/null || :)
		[ -n "$attached" ] || attached=0
		state_idle=$(zmx_state "$line")
		state=${state_idle%|*}
		idle=${state_idle#*|}
		pid=$(zmx_value "$line" pid 2>/dev/null || :)
		cmds=-
		[ -n "$pid" ] && cmds=$(zmx_command "$pid")
		printf '%s\t%s\t%s\t%s\t%s\n' "$name" "$attached" "$idle" "$cmds" "$state"
		done <<EOF
$list
EOF
}

zmx_label_retry() {
	n=$1
	i=0
	while [ "$i" -lt 10 ]; do
		if zmx_set_labels "$n"; then
			return 0
		fi
		i=$((i + 1))
		sleep 0.2
	done
	return 0
}

zmx_set_labels() {
	if [ -n "$attach_parent" ]; then
		zmx set "$1" agr=1 "agr_parent=$attach_parent" 2>/dev/null
	else
		zmx set "$1" agr=1 2>/dev/null
	fi
}

zmx_attach() {
	n=$1
	# Env and CMD apply to a new session only: zmx has no way to refresh a
	# running one's environment, and CMD must not run twice.
	fresh=1
	if zmx_line "$n" >/dev/null; then
		fresh=0
	else
		restore_session "$n"
	fi
	zmx_set_labels "$n" || true
	# A new zmx session starts its shell in the caller's directory; an
	# existing one ignores it, which is the re-attach behaviour wanted.
	[ -z "$attach_cwd" ] || cd "$attach_cwd" 2>/dev/null || :
	if [ "${AGR_ZMX_LABELS:-0}" = 1 ]; then
		set -- --labels "agr=1"
		[ -z "$attach_parent" ] || set -- "$@" --labels "agr_parent=$attach_parent"
	else
		set --
		zmx_label_retry "$n" &
	fi
	set -- zmx attach "$@" "$n"
	if [ "$fresh" = 1 ] && [ -n "$attach_command" ]; then
		set -- "$@" sh -c "$attach_command
exec \"\${SHELL:-/bin/sh}\" -l"
	fi
	if [ "$fresh" = 1 ]; then
		while IFS= read -r pair; do
			[ -z "$pair" ] || set -- env "$pair" "$@"
		done <<EOF
$attach_env
EOF
	fi
	exec "$@"
}

zmx_line() {
	list=$(zmx list 2>/dev/null || :)
	tab=$(printf '\t')
	while IFS= read -r line; do
		line=${line#'→ '}
		name=${line%%"$tab"*}
		if [ "${name#name=}" = "$1" ]; then
			printf '%s\n' "$line"
			return 0
		fi
	done <<EOF
$list
EOF
	return 1
}

# zmx reports the pid of the process that owns the session; the shell it
# started is its first child. /proc is Linux-only, so elsewhere this prints
# nothing and the caller falls back to the remote home.
zmx_cwd() {
	line=$(zmx_line "$1") || return 0
	pid=$(zmx_value "$line" pid 2>/dev/null || :)
	case "$pid" in ''|*[!0-9]*) return 0 ;; esac
	shell=$(pgrep -P "$pid" 2>/dev/null | sed -n '1p' || :)
	[ -n "$shell" ] || shell=$pid
	readlink "/proc/$shell/cwd" 2>/dev/null || :
}

# zmx_scan reads one `zmx list` ($2) for session $1: its first line is
# "present" or "absent", the rest are the owned sessions labelled as its
# children. Presence and children come from the same listing, so a query
# that fails can never be read as a session that is gone.
zmx_scan() {
	parent=$1
	entries=$2
	sep=$(printf '\t')
	found=absent
	kids=
	while IFS= read -r entry; do
		entry=${entry#'→ '}
		child=${entry%%"$sep"*}
		child=${child#name=}
		[ -n "$child" ] || continue
		if [ "$child" = "$parent" ]; then
			found=present
			continue
		fi
		valid_token "$child" || continue
		[ "$(zmx_value "$entry" agr 2>/dev/null || :)" = 1 ] || continue
		[ "$(zmx_value "$entry" agr_parent 2>/dev/null || :)" = "$parent" ] || continue
		kids="$kids$child
"
	done <<EOF
$entries
EOF
	printf '%s\n%s' "$found" "$kids"
}

zmx_reap() {
	n=$1
	# A failed listing must not read as "no such session": that answer lets
	# `agr end` close a row whose agent is still running.
	if ! entries=$(zmx list 2>/dev/null); then
		printf '%s\n' 'agr: zmx list failed' >&2
		return 1
	fi
	scan=$(zmx_scan "$n" "$entries")
	state=$(printf '%s\n' "$scan" | sed -n '1p')
	children=$(printf '%s\n' "$scan" | sed '1d')
	if [ "$state" = present ]; then
		# Must match zmx_sessions' test exactly (= 1, not merely non-empty): a
		# session labelled agr=0 is hidden from `agr ls`, so accepting it here
		# would let `agr kill` destroy a session the tool never claimed to own.
		agr=$(zmx get "$n" agr 2>/dev/null || :)
		if [ "$agr" != 1 ]; then
			printf "agr: '%s' exists but is not agr-managed\n" "$n" >&2
			return 1
		fi
		zmx kill "$n"
		forget "$n"
		printf 'killed %s\n' "$n"
	elif [ -f "$AGR_STATE_DIR/$n" ]; then
		forget "$n"
		printf 'forgot %s\n' "$n"
	elif [ -z "$children" ]; then
		printf "agr: no session '%s'\n" "$n" >&2
		return "$AGR_NO_SESSION"
	fi
	while IFS= read -r child; do
		[ -n "$child" ] || continue
		zmx kill "$child" 2>/dev/null && forget "$child" && printf 'killed %s\n' "$child"
	done <<EOF
$children
EOF
	return 0
}

# zmx_current_session prints the agr-owned session the caller runs in, and
# fails (printing nothing) outside zmx or outside an owned session.
zmx_current_session() {
	[ -n "${ZMX_SESSION:-}" ] || return 1
	zmx_owned "$ZMX_SESSION" || return 1
	printf '%s\n' "$ZMX_SESSION"
}

zmx_owned() {
	v=$(zmx get "$1" agr 2>/dev/null) || return 1
	[ "$v" = 1 ]
}

# zmx_hook_session prints the session a Claude hook belongs to: its own, or,
# outside one, its conversation's.
zmx_hook_session() {
	if ! pane_less && zmx_current_session; then
		return 0
	fi
	n=$(conversation_session) || return 1
	zmx_owned "$n" || return 1
	printf '%s\n' "$n"
}

zmx_status() {
	state=$1
	shift
	read_hook_input
	n=$(zmx_hook_session) || exit 0
	label="$state@$(date +%s)"
	if ! zmx set "$n" "agr_state=$label" 2>/dev/null; then
		exit 0
	fi
	remember_agent "$n"
	relay "$n" "$state" "$@"
	exit 0
}

paste_put() {
	[ "$#" -eq 1 ] || usage 2
	name=$1
	valid_token "$name" || { printf '%s\n' 'agr: invalid paste name' >&2; exit 2; }
	header

	umask 077
	dir=$HOME/.cache/agr/paste
	mkdir -p "$dir"
	find "$dir" -type f -mtime +7 -exec rm -f {} +

	tmp=
	trap 'rm -f "$tmp"' 0 1 2 3 15
	tmp=$(mktemp "$dir/.paste.XXXXXX")
	cat >"$tmp"
	stamp=$(date -u +%Y%m%d%H%M%S)
	target=$dir/$stamp-${tmp##*/.paste.}-$name
	mv "$tmp" "$target"
	tmp=
	printf '%s\n' "$target"
}

# ctl is the remote half of the agtermctl proxy: one header line, the Mac's
# "ack 1" line, then the file and stdin bytes, then the o/e/x frames back. The
# client is python3 (stdlib only); its source sits in single quotes, so a literal
# single quote in it is written '\''.
ctl() {
	if ! have python3; then
		printf '%s\n' 'agtermctl (via agr): python3 is required on this host' >&2
		exit 1
	fi
	case "$AGR_MUX" in
		tmux) ctl_session=$(tmux_current_session) || ctl_session= ;;
		zmx) ctl_session=$(zmx_current_session) || ctl_session= ;;
		*) ctl_session= ;;
	esac
	if [ -z "$ctl_session" ] || ! valid_token "$ctl_session"; then
		printf '%s\n' 'agtermctl (via agr): not inside a row opened with agr open' >&2
		exit 1
	fi
	ctl_py='
import json
import os
import socket
import sys

PREFIX = "agtermctl (via agr): "
FILE_OPTIONS = ("--html", "--markdown", "--text", "--image")
# These pages are picked by extension, so their reference carries it.
EXT_OPTIONS = ("--markdown", "--text", "--image")
ACK_TIMEOUT = 5


def fail(message, code=1):
    sys.stderr.write(PREFIX + message + "\n")
    sys.stderr.flush()
    sys.exit(code)


def read_file(path):
    if not os.path.isfile(path):
        fail("not a readable regular file: " + path)
    try:
        with open(path, "rb") as handle:
            return handle.read()
    except OSError as error:
        fail("cannot read " + path + ": " + error.strerror)


def reference(option, path, index):
    ref = "@" + str(index)
    if option in EXT_OPTIONS:
        ext = os.path.splitext(path)[1][1:].lower()
        if ext and len(ext) <= 12 and ext.isascii() and ext.isalnum():
            ref += "." + ext
    return ref


def prepare(argv):
    # File options become @<index>; the bytes travel after the ack.
    files = []
    out = []
    index = 0
    while index < len(argv):
        arg = argv[index]
        if arg == "--":
            out.extend(argv[index:])
            break
        if arg in FILE_OPTIONS and index + 1 < len(argv):
            out.extend([arg, reference(arg, argv[index + 1], len(files))])
            files.append(read_file(argv[index + 1]))
            index += 2
            continue
        name, equals, value = arg.partition("=")
        if equals and name in FILE_OPTIONS:
            out.append(name + "=" + reference(name, value, len(files)))
            files.append(read_file(value))
            index += 1
            continue
        out.append(arg)
        index += 1
    return out, files


def wants_stdin(argv):
    for arg in argv:
        if arg == "--":
            return False
        if arg == "--stdin":
            return True
    return False


def read_line(sock, buf):
    while b"\n" not in buf:
        if len(buf) > 4096:
            return None, buf
        chunk = sock.recv(4096)
        if not chunk:
            return None, buf
        buf += chunk
    line, _, rest = buf.partition(b"\n")
    return line, rest


def demux(sock, buf):
    # Frames: "o <n>" stdout, "e <n>" stderr, each followed by n bytes; one
    # "x <code>" ends the call.
    while True:
        line, buf = read_line(sock, buf)
        if line is None:
            fail("the bridge to the Mac dropped")
        kind, _, number = line.decode("ascii", "replace").partition(" ")
        if kind == "x" and number.lstrip("-").isdigit():
            code = int(number)
            sys.exit(code if 0 <= code <= 255 else 1)
        if kind not in ("o", "e") or not number.isdigit():
            fail("unexpected reply from the Mac'\''s agr daemon")
        size = int(number)
        while len(buf) < size:
            chunk = sock.recv(65536)
            if not chunk:
                fail("the bridge to the Mac dropped")
            buf += chunk
        data, buf = buf[:size], buf[size:]
        stream = sys.stdout if kind == "o" else sys.stderr
        try:
            stream.buffer.write(data)
            stream.buffer.flush()
        except BrokenPipeError:
            sys.exit(1)


def main():
    sock_path, session = sys.argv[1], sys.argv[2]
    argv, files = prepare(sys.argv[3:])
    stdin = b""
    if wants_stdin(argv):
        stdin = sys.stdin.buffer.read()
    cwd = os.environ.get("PWD") or os.getcwd()
    header = {
        "cmd": "ctl",
        "v": 1,
        "session": session,
        "self": {
            "row": os.environ.get("AGTERM_SESSION_ID", ""),
            "pane_id": os.environ.get("AGTERM_PANE_ID", ""),
        },
        "cwd": cwd,
        "argv": argv,
        "files": [len(data) for data in files],
        "stdin": len(stdin),
    }
    sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    sock.settimeout(ACK_TIMEOUT)
    try:
        sock.connect(sock_path)
    except OSError:
        fail("the bridge to the Mac is down (run agr up <host> on the Mac)")
    old = "the Mac'\''s agr daemon is too old or not running"
    try:
        sock.sendall(json.dumps(header, separators=(",", ":")).encode("ascii") + b"\n")
        line, buf = read_line(sock, b"")
    except OSError:
        fail(old)
    if line is None:
        fail(old)
    sock.settimeout(None)
    if line == b"ack 1":
        try:
            for data in files:
                sock.sendall(data)
            sock.sendall(stdin)
        except OSError:
            pass
    else:
        # A refusal before the ack arrives as frames; read them as they are.
        buf = line + b"\n" + buf
    demux(sock, buf)


try:
    main()
except KeyboardInterrupt:
    sys.exit(130)
'
	exec python3 -I -c "$ctl_py" "$AGR_SOCK" "$ctl_session" "$@"
}

attach_cwd=
attach_fresh=0
attach_parent=
attach_env=
attach_command=

# reap's exit status for a session that does not exist, so the Mac can tell
# "already gone" from a refusal without parsing stderr.
AGR_NO_SESSION=3

# valid_env accepts one AGTERM_* assignment whose value is an id or a token:
# attach hands it to tmux and env, so nothing else may reach them.
valid_env() {
	case "${1:-}" in
		*=*) ;;
		*) return 1 ;;
	esac
	case "${1%%=*}" in
		AGTERM_?*) ;;
		*) return 1 ;;
	esac
	case "${1%%=*}" in
		*[!ABCDEFGHIJKLMNOPQRSTUVWXYZ_]*) return 1 ;;
	esac
	case "${1#*=}" in
		''|*[!A-Za-z0-9_.-]*) return 1 ;;
	esac
	return 0
}

# attach's options follow the session name. An unusable directory is dropped
# rather than refused: the attach matters more than where a new session starts.
parse_attach_options() {
	while [ "$#" -gt 0 ]; do
		case "$1" in
			--cwd)
				[ "$#" -ge 2 ] || usage 2
				case "$2" in
					/*) [ ! -d "$2" ] || attach_cwd=$2 ;;
				esac
				shift 2
				;;
			--fresh)
				attach_fresh=1
				shift
				;;
			--parent)
				[ "$#" -ge 2 ] || usage 2
				valid_token "$2" || { printf '%s\n' 'agr: invalid parent name' >&2; exit 2; }
				attach_parent=$2
				shift 2
				;;
			--env)
				[ "$#" -ge 2 ] || usage 2
				valid_env "$2" || { printf '%s\n' 'agr: invalid --env' >&2; exit 2; }
				attach_env="$attach_env$2
"
				shift 2
				;;
			--command)
				[ "$#" -ge 2 ] || usage 2
				[ -n "$2" ] || { printf '%s\n' 'agr: empty --command' >&2; exit 2; }
				attach_command=$2
				shift 2
				;;
			*) usage 2 ;;
		esac
	done
}

dispatch() {
	sub=${1:-}
	shift || :
	case "$sub" in
		attach)
			[ "$#" -ge 1 ] || usage 2
			valid_token "$1" || { printf '%s\n' 'agr: invalid session name' >&2; exit 2; }
			n=$1
			shift
			parse_attach_options "$@"
			case "$AGR_MUX" in
				tmux) tmux_attach "$n" ;;
				zmx) zmx_attach "$n" ;;
				*) printf 'agr: unsupported multiplexer %s\n' "$AGR_MUX" >&2; exit 2 ;;
			esac
			;;
		cwd)
			[ "$#" -eq 1 ] || usage 2
			valid_token "$1" || { printf '%s\n' 'agr: invalid session name' >&2; exit 2; }
			header
			case "$AGR_MUX" in
				tmux) dir=$(tmux_cwd "$1") ;;
				zmx) dir=$(zmx_cwd "$1") ;;
				*) printf 'agr: unsupported multiplexer %s\n' "$AGR_MUX" >&2; exit 2 ;;
			esac
			case "$dir" in
				/*) printf '%s\n' "$dir" ;;
				*) printf '\n' ;;
			esac
			;;
		sessions)
			[ "$#" -eq 0 ] || usage 2
			header
			case "$AGR_MUX" in
				tmux) tmux_sessions ;;
				zmx) zmx_sessions ;;
				*) printf 'agr: unsupported multiplexer %s\n' "$AGR_MUX" >&2; exit 2 ;;
			esac
			;;
		remembered)
			[ "$#" -eq 0 ] || usage 2
			header
			remembered
			;;
		reap)
			[ "$#" -eq 1 ] || usage 2
			valid_token "$1" || { printf '%s\n' 'agr: invalid session name' >&2; exit 2; }
			header
			case "$AGR_MUX" in
				tmux) tmux_reap "$1" ;;
				zmx) zmx_reap "$1" ;;
				*) printf 'agr: unsupported multiplexer %s\n' "$AGR_MUX" >&2; exit 2 ;;
			esac
			;;
		paste-put)
			paste_put "$@"
			;;
		agent)
			# Claude Code's SessionStart and SessionEnd hooks: record the
			# agent as soon as it starts (or resumes), and forget it when it
			# leaves, so a recreated session resumes only a running agent.
			[ "$#" -eq 1 ] || exit 2
			case "$1" in
				start|end) ;;
				*) exit 2 ;;
			esac
			read_hook_input
			case "$AGR_MUX" in
				tmux) n=$(tmux_hook_session) || exit 0 ;;
				zmx) n=$(zmx_hook_session) || exit 0 ;;
				*) exit 0 ;;
			esac
			if [ "$1" = start ]; then
				remember_agent "$n"
			else
				forget_agent "$n"
			fi
			exit 0
			;;
		status)
			[ "$#" -ge 1 ] || exit 0
			state=$1
			shift
			valid_state "$state" || exit 2
			case "$#" in
				0|1|2) ;;
				*) exit 2 ;;
			esac
			valid_args=1
			for arg in "$@"; do
				case "$arg" in
					--blink|--auto-reset) ;;
					*) valid_args=0 ;;
				esac
			done
			[ "$valid_args" -eq 1 ] || exit 2
			case "$AGR_MUX" in
				tmux) tmux_status "$state" "$@" ;;
				zmx) zmx_status "$state" "$@" ;;
				*) exit 2 ;;
			esac
			;;
		sent-files)
			sent_files
			exit 0
			;;
		ctl)
			ctl "$@"
			;;
		--version|-V)
			[ "$#" -eq 0 ] || usage 2
			printf 'agr %s\n' "$AGR_VERSION"
			;;
		''|-h|--help) usage 0 ;;
		*) printf 'agr: unknown command %s\n' "$sub" >&2; usage 2 ;;
	esac
}

dispatch "$@"
