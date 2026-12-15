package agterm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
)

// Ctl adapts agtermctl's command-line interface to the small interfaces used
// by the daemon and CLI. The paths are kept on the adapter so every command
// uses the same explicitly resolved binary and control socket.
type Ctl struct {
	path string
	sock string
	// window pins the window-scoped commands to one window; empty is
	// agtermctl's default, the frontmost.
	window string
	run    Runner
	out    Outputter
	stream Streamer
	exec   Executor
}

// CtlOption customises NewCtl.
type CtlOption func(*Ctl)

// WithExecutor replaces the process executor behind Exec.
func WithExecutor(executor Executor) CtlOption {
	return func(c *Ctl) { c.exec = executor }
}

// NewCtl constructs an agtermctl adapter. Nil dependencies are replaced by a
// single process runner, which keeps production wiring small while allowing
// tests to inject each command shape independently.
func NewCtl(path, sock string, runner Runner, outputter Outputter, streamer Streamer, options ...CtlOption) *Ctl {
	if path == "" {
		path = CtlPath()
	}
	if sock == "" {
		sock = SocketPath()
	}
	execRunner := &ExecRunner{}
	if runner == nil {
		runner = execRunner
	}
	if outputter == nil {
		outputter = execRunner
	}
	if streamer == nil {
		streamer = execRunner
	}
	ctl := &Ctl{path: path, sock: sock, run: runner, out: outputter, stream: streamer, exec: execRunner}
	for _, option := range options {
		option(ctl)
	}
	return ctl
}

// Exec runs agtermctl with args against the daemon's control socket, streaming
// stdout and stderr to the writers. It returns the exit code; see
// ExecRunner.Exec for what an error means.
func (c *Ctl) Exec(ctx context.Context, stdin []byte, stdout, stderr io.Writer, args ...string) (int, error) {
	full := append(append([]string(nil), args...), "--socket", c.sock)
	return c.exec.Exec(ctx, stdin, stdout, stderr, c.path, full...)
}

// InWindow returns a copy of the adapter whose tree, picker and row commands
// address the given window instead of the frontmost one, so a flow started in
// one window stays there when the user switches. An empty id keeps the
// default.
func (c *Ctl) InWindow(window string) *Ctl {
	scoped := *c
	scoped.window = window
	return &scoped
}

// socket ends an argv with the control socket, and the pinned window when
// there is one.
func (c *Ctl) socket(args ...string) []string {
	if c.window != "" {
		args = append(args, "--window", c.window)
	}
	return append(args, "--socket", c.sock)
}

// HudOpen opens an agterm HUD for a row.
func (c *Ctl) HudOpen(ctx context.Context, row, message string) error {
	return c.run.Run(ctx, c.path, "session", "hud", "open", message, "--target", row, "--socket", c.sock)
}

// HudClose closes an agterm HUD for a row. Closing when no HUD is open is a
// success, not an error: the daemon closes the "reconnecting" HUD on every
// bound row whenever a bridge comes up, and most of the time none was shown.
func (c *Ctl) HudClose(ctx context.Context, row string) error {
	err := c.run.Run(ctx, c.path, "session", "hud", "close", "--target", row, "--socket", c.sock)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "no hud") {
		return nil
	}
	return err
}

// RestartPane replaces one pane's shell and runs its foreground program again.
func (c *Ctl) RestartPane(ctx context.Context, row, paneID string) error {
	return c.run.Run(ctx, c.path, "session", "restart", "--target", row, "--pane-id", paneID, "--socket", c.sock)
}

// SplitVisibility shows or hides a row's split.
func (c *Ctl) SplitVisibility(ctx context.Context, row string, visible bool) error {
	state := "off"
	if visible {
		state = "on"
	}
	return c.run.Run(ctx, c.path, "session", "split", "visibility", state, "--target", row, "--socket", c.sock)
}

// Rename changes the display name of an agterm row.
func (c *Ctl) Rename(ctx context.Context, row, name string) error {
	return c.run.Run(ctx, c.path, "session", "rename", name, "--target", row, "--socket", c.sock)
}

// Context sets the purpose/context line for an agterm row. Older agterm
// versions do not have this subcommand, so that specific failure is harmless.
func (c *Ctl) Context(ctx context.Context, row, text string) error {
	err := c.run.Run(ctx, c.path, "session", "context", text, "--target", row, "--socket", c.sock)
	if err != nil && unsupportedCommand(err) {
		log.Printf("warning: agterm session context unavailable: %v", err)
		return nil
	}
	return err
}

// RestoreMode reads agterm's restore mode. The command was added in agterm
// 0.26; older versions report an unknown subcommand and are represented by
// ErrUnsupported for doctor.
func (c *Ctl) RestoreMode(ctx context.Context) (string, error) {
	if c == nil || c.out == nil {
		return "", errors.New("agterm restore-mode client is unavailable")
	}
	out, exit, err := c.out.Output(ctx, nil, c.path, "restore", "mode", "--json", "--socket", c.sock)
	if err != nil || exit != 0 {
		if unsupportedCommand(err) {
			return "", ErrUnsupported
		}
		if err == nil {
			err = fmt.Errorf("command exited with status %d", exit)
		}
		return "", commandError("restore mode", out, exit, err)
	}
	mode, err := decodeRestoreMode(out)
	if err != nil {
		return "", err
	}
	return mode, nil
}

// SupportsContext checks for the agterm 0.26 session context command without
// mutating a row. It uses --help so no target or context text is required.
func (c *Ctl) SupportsContext(ctx context.Context) (bool, error) {
	if c == nil || c.run == nil {
		return false, errors.New("agterm context probe is unavailable")
	}
	err := c.run.Run(ctx, c.path, "session", "context", "--help", "--socket", c.sock)
	if err == nil {
		return true, nil
	}
	if unsupportedCommand(err) {
		return false, ErrUnsupported
	}
	return false, err
}

func unsupportedCommand(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "unknown subcommand") ||
		strings.Contains(message, "unknown command")
}

func decodeRestoreMode(out []byte) (string, error) {
	var value any
	if err := json.Unmarshal(bytes.TrimSpace(out), &value); err != nil {
		return "", fmt.Errorf("decode agterm restore mode: %w", err)
	}
	if mode := restoreModeValue(value); mode != "" {
		return mode, nil
	}
	return "", errors.New("decode agterm restore mode: missing mode")
}

func restoreModeValue(value any) string {
	if mode, ok := value.(string); ok {
		return mode
	}
	object, ok := value.(map[string]any)
	if !ok {
		return ""
	}
	for _, key := range []string{"mode", "restoreMode"} {
		if mode, ok := object[key].(string); ok {
			return mode
		}
	}
	// agterm 0.27 nests the answer: result.restore.{active, configured,
	// requestedAtLaunch, restartRequired}. The mode in force is "active";
	// "configured" only differs while a restart is pending.
	if restore, ok := object["restore"].(map[string]any); ok {
		for _, key := range []string{"active", "configured"} {
			if mode, ok := restore[key].(string); ok && mode != "" {
				return mode
			}
		}
	}
	if result, ok := object["result"]; ok {
		return restoreModeValue(result)
	}
	return ""
}

// Tree returns the ids of all live agterm rows.
func (c *Ctl) Tree(ctx context.Context) ([]string, error) {
	sessions, err := c.treeSessions(ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]string, 0, len(sessions))
	for _, session := range sessions {
		rows = append(rows, session.ID)
	}
	return rows, nil
}

// Surface is one terminal of an agterm row: its left/right (or top/bottom)
// split pane, or its scratch. A hidden pane is still listed, with Visible
// false; a pane whose process exited is not.
type Surface struct {
	Kind    string `json:"kind"`
	PaneID  string `json:"paneID"`
	Visible bool   `json:"visible"`
	// Foreground is the pane's foreground program, from the row's
	// foreground (primary pane) or splitForeground (split pane).
	Foreground []string `json:"-"`
}

// Surfaces returns every live row's surfaces, keyed by row id.
func (c *Ctl) Surfaces(ctx context.Context) (map[string][]Surface, error) {
	sessions, err := c.treeSessions(ctx)
	if err != nil {
		return nil, err
	}
	result := make(map[string][]Surface, len(sessions))
	for _, session := range sessions {
		surfaces := make([]Surface, len(session.Surfaces))
		for i, surface := range session.Surfaces {
			switch surface.Kind {
			case "left", "top", "primary":
				surface.Foreground = session.Foreground
			case "right", "bottom", "split":
				surface.Foreground = session.SplitForeground
			}
			surfaces[i] = surface
		}
		result[session.ID] = surfaces
	}
	return result, nil
}

// PaneText returns the visible screen of one pane.
func (c *Ctl) PaneText(ctx context.Context, row, paneID string) (string, error) {
	out, exit, err := c.out.Output(ctx, nil, c.path, c.socket("session", "text", "--target", row, "--pane-id", paneID)...)
	if err != nil || exit != 0 {
		if err == nil {
			err = fmt.Errorf("command exited with status %d", exit)
		}
		return "", commandError("session text", out, exit, err)
	}
	return string(out), nil
}

// Type types text into one pane without pressing Enter. It goes through stdin
// so the text is never an agtermctl flag.
func (c *Ctl) Type(ctx context.Context, row, paneID, text string) error {
	return c.typeText(ctx, row, paneID, []byte(text))
}

// TypeLine types text into one pane followed by a newline, which runs it at a
// shell prompt. It goes through stdin so the text is never an agtermctl flag.
func (c *Ctl) TypeLine(ctx context.Context, row, paneID, text string) error {
	return c.typeText(ctx, row, paneID, []byte(text+"\n"))
}

func (c *Ctl) typeText(ctx context.Context, row, paneID string, text []byte) error {
	out, exit, err := c.out.Output(ctx, text, c.path, c.socket("session", "type", "--stdin", "--target", row, "--pane-id", paneID)...)
	if err != nil || exit != 0 {
		if err == nil {
			err = fmt.Errorf("command exited with status %d", exit)
		}
		return commandError("session type", out, exit, err)
	}
	return nil
}

// TreeRow is one live row of tree --json with its panes and what each pane is
// running. The foreground fields are argv (the left pane's and the split's),
// with the login shell's name beside them; a pane agterm cannot read leaves
// them empty.
type TreeRow struct {
	ID                   string        `json:"id"`
	Name                 string        `json:"name"`
	Surfaces             []Surface     `json:"surfaces"`
	HasSplit             bool          `json:"hasSplit"`
	Foreground           []string      `json:"foreground"`
	ForegroundShell      string        `json:"foregroundShell"`
	SplitForeground      []string      `json:"splitForeground"`
	SplitForegroundShell string        `json:"splitForegroundShell"`
	HTMLOverlays         []HTMLOverlay `json:"htmlOverlays"`
}

// HTMLOverlay is one page in a row's overlay slots. Pane is "left" or "right"
// for a pane-scoped overlay and empty for a session-wide one.
type HTMLOverlay struct {
	ID    string `json:"id"`
	Pane  string `json:"pane"`
	State string `json:"state"`
}

// TreeRows returns every live row with its panes and foregrounds.
func (c *Ctl) TreeRows(ctx context.Context) ([]TreeRow, error) {
	return c.treeSessions(ctx)
}

type treeWorkspace struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Root     bool      `json:"root"`
	Sessions []TreeRow `json:"sessions"`
}

func (c *Ctl) tree(ctx context.Context) ([]treeWorkspace, error) {
	out, exit, err := c.out.Output(ctx, nil, c.path, c.socket("tree", "--json")...)
	if err != nil || exit != 0 {
		if err == nil {
			err = fmt.Errorf("command exited with status %d", exit)
		}
		return nil, commandError("tree", out, exit, err)
	}

	var response struct {
		Result *struct {
			Tree *struct {
				Workspaces []treeWorkspace `json:"workspaces"`
			} `json:"tree"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &response); err != nil {
		return nil, fmt.Errorf("decode agterm tree: %w", err)
	}
	if response.Result == nil || response.Result.Tree == nil {
		return nil, errors.New("decode agterm tree: missing result.tree")
	}
	return response.Result.Tree.Workspaces, nil
}

func (c *Ctl) treeSessions(ctx context.Context) ([]TreeRow, error) {
	workspaces, err := c.tree(ctx)
	if err != nil {
		return nil, err
	}
	sessions := make([]TreeRow, 0)
	for _, workspace := range workspaces {
		for _, session := range workspace.Sessions {
			if session.ID != "" {
				sessions = append(sessions, session)
			}
		}
	}
	return sessions, nil
}

// Workspace is one agterm workspace and the ids of its rows. Names are not
// unique; the id is the address.
type Workspace struct {
	ID   string
	Name string
	// Root is agterm's top-level slot for rows in no workspace; it has no name.
	Root bool
	Rows []string
}

// Workspaces returns the frontmost window's workspaces in sidebar order.
func (c *Ctl) Workspaces(ctx context.Context) ([]Workspace, error) {
	tree, err := c.tree(ctx)
	if err != nil {
		return nil, err
	}
	workspaces := make([]Workspace, 0, len(tree))
	for _, workspace := range tree {
		rows := make([]string, 0, len(workspace.Sessions))
		for _, session := range workspace.Sessions {
			rows = append(rows, session.ID)
		}
		workspaces = append(workspaces, Workspace{ID: workspace.ID, Name: workspace.Name, Root: workspace.Root, Rows: rows})
	}
	return workspaces, nil
}

// NewRow is where `session new` puts a row: right after the After row, in the
// Workspace with that id, or in the workspace named WorkspaceName, created
// when there is none. With all three empty it goes to the current workspace.
type NewRow struct {
	Name          string
	After         string
	Workspace     string
	WorkspaceName string
}

// NewRow creates a row with a login shell, selects it, and returns its id.
func (c *Ctl) NewRow(ctx context.Context, row NewRow) (string, error) {
	args := []string{"session", "new", "--name", row.Name}
	switch {
	case row.After != "":
		args = append(args, "--after", row.After)
	case row.Workspace != "":
		args = append(args, "--workspace", row.Workspace)
	case row.WorkspaceName != "":
		args = append(args, "--workspace-name", row.WorkspaceName, "--create-workspace")
	}
	out, exit, err := c.out.Output(ctx, nil, c.path, c.socket(append(args, "--json")...)...)
	if err != nil || exit != 0 {
		if err == nil {
			err = fmt.Errorf("command exited with status %d", exit)
		}
		return "", commandError("session new", out, exit, err)
	}
	var response struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &response); err != nil {
		return "", fmt.Errorf("decode agtermctl session new: %w", err)
	}
	if response.Result.ID == "" {
		return "", errors.New("agtermctl session new returned no id")
	}
	return response.Result.ID, nil
}

// Confirm asks a yes/no question in a dialog anchored on row and reports
// whether the confirm button was pressed. It fails closed: a cancel, any
// other button, an unknown answer shape or a failed dialog is not a yes.
func (c *Ctl) Confirm(ctx context.Context, row, title, message, confirmID, confirmLabel string) (bool, error) {
	out, exit, err := c.out.Output(ctx, nil, c.path, "ask", "open", title,
		"--message", message,
		"--button", confirmID+"="+confirmLabel, "--button", "cancel=Cancel",
		"--destructive", confirmID, "--default", "cancel",
		"--target", row, "--socket", c.sock)
	// ExecRunner returns an error for every non-zero exit, so the cancel
	// exit has to be recognised before the error is: it is a "no", not a
	// failure.
	if exit == 2 {
		return false, nil
	}
	if err != nil || exit != 0 {
		if err == nil {
			err = fmt.Errorf("command exited with status %d", exit)
		}
		return false, commandError("ask", out, exit, err)
	}
	var answer struct {
		Result string `json:"result"`
		ID     string `json:"id"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &answer); err != nil {
		return false, fmt.Errorf("decode agterm ask: %w", err)
	}
	return answer.Result == "answered" && answer.ID == confirmID, nil
}

// AskButton is one button of a dialog.
type AskButton struct {
	ID    string
	Label string
}

// AskRequest describes a dialog opened without waiting for the answer.
type AskRequest struct {
	Title   string
	Message string
	Buttons []AskButton
	// Default is the id of the highlighted button.
	Default string
	// Row and PaneID anchor the dialog on the pane it concerns.
	Row    string
	PaneID string
}

// ErrAskPending means the row already has a dialog open; agterm allows one
// per row.
var ErrAskPending = errors.New("agterm: a dialog is already open on that row")

// Dialog states reported by AskResult.
const (
	AskPending   = "pending"
	AskCancelled = "cancelled"
	AskAnswered  = "answered"
)

// AskAnswer is the current or final state of a dialog. ID is the pressed
// button once State is AskAnswered.
type AskAnswer struct {
	State string
	ID    string
}

// AskOpen opens a dialog without blocking and returns its id.
func (c *Ctl) AskOpen(ctx context.Context, request AskRequest) (string, error) {
	args := []string{"ask", "open", request.Title, "--message", request.Message}
	for _, button := range request.Buttons {
		args = append(args, "--button", button.ID+"="+button.Label)
	}
	args = append(args, "--default", request.Default, "--no-block",
		"--pane-id", request.PaneID, "--target", request.Row, "--socket", c.sock)
	out, exit, err := c.out.Output(ctx, nil, c.path, append([]string{}, args...)...)
	if err != nil || exit != 0 {
		if err == nil {
			err = fmt.Errorf("command exited with status %d", exit)
		}
		if strings.Contains(string(out), "already pending") || strings.Contains(err.Error(), "already pending") {
			return "", ErrAskPending
		}
		return "", commandError("ask open", out, exit, err)
	}
	var opened struct {
		ID     string `json:"id"`
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &opened); err != nil {
		return "", fmt.Errorf("decode agterm ask: %w", err)
	}
	id := opened.ID
	if id == "" {
		id = opened.Result.ID
	}
	if id == "" {
		return "", errors.New("decode agterm ask: no dialog id")
	}
	return id, nil
}

// AskResult reads a dialog without waiting: pending exits 1, cancelled 2 and
// answered 0 in agtermctl.
func (c *Ctl) AskResult(ctx context.Context, id string) (AskAnswer, error) {
	out, exit, err := c.out.Output(ctx, nil, c.path, "ask", "result", id, "--socket", c.sock)
	var body struct {
		Result string `json:"result"`
		ID     string `json:"id"`
	}
	decoded := json.Unmarshal(bytes.TrimSpace(out), &body) == nil
	switch {
	case exit == 2:
		return AskAnswer{State: AskCancelled}, nil
	case exit == 1 && decoded && body.Result == AskPending:
		return AskAnswer{State: AskPending}, nil
	case exit == 0 && err == nil && decoded && body.Result == AskAnswered:
		return AskAnswer{State: AskAnswered, ID: body.ID}, nil
	}
	if err == nil {
		err = fmt.Errorf("unexpected dialog state (exit %d)", exit)
	}
	return AskAnswer{}, commandError("ask result", out, exit, err)
}

// AskCancel closes a dialog that is still open.
func (c *Ctl) AskCancel(ctx context.Context, id string) error {
	return c.run.Run(ctx, c.path, "ask", "cancel", id, "--socket", c.sock)
}

// Notify posts a desktop notification for row.
func (c *Ctl) Notify(ctx context.Context, row, title, body string) error {
	return c.run.Run(ctx, c.path, "notify", body, "--title", title, "--target", row, "--socket", c.sock)
}

// CloseRow closes an agterm row.
func (c *Ctl) CloseRow(ctx context.Context, row string) error {
	return c.run.Run(ctx, c.path, c.socket("session", "close", "--target", row)...)
}

// ConfigPaths returns the hooks.conf and keymap.conf agterm actually reads,
// which follow its config-directory setting rather than a fixed location.
func (c *Ctl) ConfigPaths(ctx context.Context) (hooks, keymap string, err error) {
	if hooks, err = c.listedPath(ctx, "hooks"); err != nil {
		return "", "", err
	}
	if keymap, err = c.listedPath(ctx, "keymap"); err != nil {
		return "", "", err
	}
	return hooks, keymap, nil
}

// listedPath reads `.result.<file>.path` from `agtermctl <file> list --json`.
func (c *Ctl) listedPath(ctx context.Context, file string) (string, error) {
	out, exit, err := c.out.Output(ctx, nil, c.path, file, "list", "--json", "--socket", c.sock)
	if err != nil || exit != 0 {
		if err == nil {
			err = fmt.Errorf("command exited with status %d", exit)
		}
		return "", commandError(file+" list", out, exit, err)
	}
	var response struct {
		Result map[string]struct {
			Path string `json:"path"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &response); err != nil {
		return "", fmt.Errorf("decode agtermctl %s list: %w", file, err)
	}
	path := response.Result[file].Path
	if !strings.HasPrefix(path, "/") {
		return "", fmt.Errorf("agtermctl %s list returned no absolute path", file)
	}
	return path, nil
}

// Reload re-reads hooks.conf or keymap.conf (file is "hooks" or "keymap") and
// returns agterm's count of diagnostics, the lines it could not apply.
func (c *Ctl) Reload(ctx context.Context, file string) (int, error) {
	out, exit, err := c.out.Output(ctx, nil, c.path, file, "reload", "--json", "--socket", c.sock)
	if err != nil || exit != 0 {
		if err == nil {
			err = fmt.Errorf("command exited with status %d", exit)
		}
		return 0, commandError(file+" reload", out, exit, err)
	}
	var response struct {
		Result struct {
			Count int `json:"count"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &response); err != nil {
		return 0, fmt.Errorf("decode agtermctl %s reload: %w", file, err)
	}
	return response.Result.Count, nil
}

// PickItem is one row offered to agterm's native picker.
type PickItem struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Subtitle string `json:"subtitle,omitempty"`
}

// PickResult is the decoded result of agtermctl pick.
type PickResult struct {
	Kind  string
	ID    string
	Query string
}

// ErrCancelled identifies a picker cancellation.
var ErrCancelled = errors.New("agterm picker cancelled")

// Pick opens agterm's picker with the supplied items.
func (c *Ctl) Pick(ctx context.Context, items []PickItem, prompt string) (PickResult, error) {
	stdin, err := json.Marshal(items)
	if err != nil {
		return PickResult{}, fmt.Errorf("encode picker items: %w", err)
	}
	out, exit, runErr := c.out.Output(ctx, stdin, c.path, c.socket("pick", "open", "--prompt", prompt, "--allow-custom")...)
	if runErr != nil && exit != 2 {
		return PickResult{}, commandError("pick", out, exit, runErr)
	}
	return DecodePick(out, exit)
}

// DecodePick decodes agtermctl's single bare JSON picker result.
func DecodePick(out []byte, exit int) (PickResult, error) {
	if exit == 2 {
		return PickResult{}, ErrCancelled
	}
	if exit != 0 {
		return PickResult{}, fmt.Errorf("agtermctl pick exited with status %d", exit)
	}

	var result struct {
		Kind  string `json:"result"`
		ID    string `json:"id"`
		Query string `json:"query"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &result); err != nil {
		return PickResult{}, fmt.Errorf("decode agterm picker result: %w", err)
	}
	switch result.Kind {
	case "picked":
		if result.ID == "" {
			return PickResult{}, errors.New("agterm picker returned an empty picked id")
		}
		return PickResult{Kind: result.Kind, ID: result.ID}, nil
	case "custom":
		return PickResult{Kind: result.Kind, Query: result.Query}, nil
	case "cancelled":
		return PickResult{}, ErrCancelled
	default:
		return PickResult{}, fmt.Errorf("agterm picker returned unknown result %q", result.Kind)
	}
}

// ClosedRows streams ids from agterm's session.closed event stream.
func (c *Ctl) ClosedRows(ctx context.Context) (<-chan string, error) {
	reader, stop, err := c.stream.Stream(ctx, c.path, "events", "--json", "--kind", "session.closed", "--socket", c.sock)
	if err != nil {
		return nil, err
	}
	if reader == nil || stop == nil {
		return nil, errors.New("agterm events stream returned no reader or stop function")
	}

	rows := make(chan string)
	go func() {
		defer close(rows)
		defer func() {
			if err := stop(); err != nil && ctx.Err() == nil {
				log.Printf("warning: stopping agterm event stream: %v", err)
			}
		}()

		scanner := bufio.NewScanner(reader)
		scanner.Buffer(make([]byte, 4096), 1<<20)
		for scanner.Scan() {
			row, err := decodeClosedRow(scanner.Bytes())
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				log.Printf("warning: decode agterm session.closed event: %v", err)
				continue
			}
			select {
			case rows <- row:
			case <-ctx.Done():
				return
			}
		}
		if err := scanner.Err(); err != nil && ctx.Err() == nil {
			log.Printf("warning: read agterm event stream: %v", err)
		}
	}()
	return rows, nil
}

func decodeClosedRow(line []byte) (string, error) {
	var value any
	if err := json.Unmarshal(line, &value); err != nil {
		return "", fmt.Errorf("invalid JSON: %w", err)
	}
	object, ok := value.(map[string]any)
	if !ok {
		return "", errors.New("event is not an object")
	}
	if row, found := findClosedRow(object); found {
		return row, nil
	}
	return "", errors.New("session.closed event has no row id")
}

func findClosedRow(object map[string]any) (string, bool) {
	kind := stringValue(object["kind"])
	if kind == "" {
		kind = stringValue(object["event"])
	}
	if kind == "session.closed" {
		// agterm 0.27 carries the row as a plain string under "session"
		// (alongside workspace/window ids); older shapes used the other keys.
		for _, key := range []string{"session_id", "sessionID", "id", "target", "session"} {
			if row := stringValue(object[key]); row != "" {
				return row, true
			}
		}
		if session, ok := object["session"].(map[string]any); ok {
			for _, key := range []string{"id", "session_id"} {
				if row := stringValue(session[key]); row != "" {
					return row, true
				}
			}
		}
	}
	if nested, ok := object["event"].(map[string]any); ok {
		return findClosedRow(nested)
	}
	return "", false
}

func stringValue(value any) string {
	text, _ := value.(string)
	return text
}

func commandError(command string, output []byte, exit int, err error) error {
	if len(bytes.TrimSpace(output)) == 0 {
		return fmt.Errorf("agtermctl %s (exit %d): %w", command, exit, err)
	}
	return fmt.Errorf("agtermctl %s (exit %d): %w: %s", command, exit, err, strings.TrimSpace(string(output)))
}
