package agterm_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/k0nsta/agterm-remote/internal/agterm"
	"github.com/k0nsta/agterm-remote/internal/agterm/mocks"
	"go.uber.org/mock/gomock"
)

const (
	testCtlPath = "/absolute/agtermctl"
	testCtlSock = "/tmp/agterm-test.sock"
)

func TestCtlRunnerMethodsUseExactArgv(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	runner := mocks.NewMockRunner(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, runner, nil, nil)
	ctx := context.Background()

	runner.EXPECT().Run(gomock.Any(), testCtlPath, "session", "hud", "open", "host unreachable", "--target", "row-1", "--socket", testCtlSock)
	if err := ctl.HudOpen(ctx, "row-1", "host unreachable"); err != nil {
		t.Fatalf("HudOpen() error = %v", err)
	}
	runner.EXPECT().Run(gomock.Any(), testCtlPath, "session", "hud", "close", "--target", "row-1", "--socket", testCtlSock)
	if err := ctl.HudClose(ctx, "row-1"); err != nil {
		t.Fatalf("HudClose() error = %v", err)
	}
	runner.EXPECT().Run(gomock.Any(), testCtlPath, "session", "rename", "new name", "--target", "row-1", "--socket", testCtlSock)
	if err := ctl.Rename(ctx, "row-1", "new name"); err != nil {
		t.Fatalf("Rename() error = %v", err)
	}
	runner.EXPECT().Run(gomock.Any(), testCtlPath, "session", "context", "purpose", "--target", "row-1", "--socket", testCtlSock)
	if err := ctl.Context(ctx, "row-1", "purpose"); err != nil {
		t.Fatalf("Context() error = %v", err)
	}
}

func TestCtlContextUnknownSubcommandIsBestEffort(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	runner := mocks.NewMockRunner(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, runner, nil, nil)
	runner.EXPECT().Run(gomock.Any(), testCtlPath, "session", "context", "purpose", "--target", "row-1", "--socket", testCtlSock).
		Return(errors.New("agtermctl: unknown subcommand context"))
	if err := ctl.Context(context.Background(), "row-1", "purpose"); err != nil {
		t.Fatalf("Context() error = %v, want nil for unknown subcommand", err)
	}
}

// TestCtlHudCloseTreatsNoHudAsSuccess pins the real-host finding: every bridge
// start logged `close reconnecting HUD … error: no hud` for rows that never
// had one. Only that answer is swallowed; any other failure still surfaces.
func TestCtlHudCloseTreatsNoHudAsSuccess(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	runner := mocks.NewMockRunner(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, runner, nil, nil)
	ctx := context.Background()

	runner.EXPECT().Run(gomock.Any(), testCtlPath, "session", "hud", "close", "--target", "row-1", "--socket", testCtlSock).
		Return(errors.New("agtermctl: exit status 1: error: no hud"))
	if err := ctl.HudClose(ctx, "row-1"); err != nil {
		t.Fatalf("HudClose() with no HUD open = %v, want nil", err)
	}
	runner.EXPECT().Run(gomock.Any(), testCtlPath, "session", "hud", "close", "--target", "row-1", "--socket", testCtlSock).
		Return(errors.New("agtermctl: exit status 1: error: no such session: row-1"))
	if err := ctl.HudClose(ctx, "row-1"); err == nil || !strings.Contains(err.Error(), "no such session") {
		t.Fatalf("HudClose() other error = %v, want it surfaced", err)
	}
}

func TestCtlRestoreModeUsesJSONOutput(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	outputter := mocks.NewMockOutputter(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
	outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, "restore", "mode", "--json", "--socket", testCtlSock).
		Return([]byte(`{"result":{"mode":"live"}}`), 0, nil)
	mode, err := ctl.RestoreMode(context.Background())
	if err != nil {
		t.Fatalf("RestoreMode() error = %v", err)
	}
	if mode != "live" {
		t.Fatalf("RestoreMode() = %q, want live", mode)
	}
}

// TestCtlRestoreModeDecodesAgterm027Shape pins the 0.27 response, which nests
// the mode under result.restore and reports the one in force as "active".
// Captured from agterm 0.27.1: doctor showed "missing mode" against it.
func TestCtlRestoreModeDecodesAgterm027Shape(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	outputter := mocks.NewMockOutputter(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
	outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, "restore", "mode", "--json", "--socket", testCtlSock).
		Return([]byte(`{"result":{"restore":{"restartRequired":false,"requestedAtLaunch":"rerun","configured":"rerun","active":"rerun"}},"ok":true}`), 0, nil)
	mode, err := ctl.RestoreMode(context.Background())
	if err != nil {
		t.Fatalf("RestoreMode() error = %v", err)
	}
	if mode != "rerun" {
		t.Fatalf("RestoreMode() = %q, want rerun", mode)
	}
}

func TestCtlRestoreModeReportsUnsupported(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	outputter := mocks.NewMockOutputter(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
	outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, "restore", "mode", "--json", "--socket", testCtlSock).
		Return(nil, 1, errors.New("agtermctl: unknown subcommand restore"))
	_, err := ctl.RestoreMode(context.Background())
	if !errors.Is(err, agterm.ErrUnsupported) {
		t.Fatalf("RestoreMode() error = %v, want ErrUnsupported", err)
	}
}

func TestCtlSupportsContextUsesHelpAndReportsUnsupported(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	runner := mocks.NewMockRunner(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, runner, nil, nil)
	runner.EXPECT().Run(gomock.Any(), testCtlPath, "session", "context", "--help", "--socket", testCtlSock).
		Return(nil)
	supported, err := ctl.SupportsContext(context.Background())
	if err != nil || !supported {
		t.Fatalf("SupportsContext() = %v, %v, want true, nil", supported, err)
	}

	runner.EXPECT().Run(gomock.Any(), testCtlPath, "session", "context", "--help", "--socket", testCtlSock).
		Return(errors.New("agtermctl: unknown subcommand context"))
	supported, err = ctl.SupportsContext(context.Background())
	if supported || !errors.Is(err, agterm.ErrUnsupported) {
		t.Fatalf("SupportsContext() = %v, %v, want false, ErrUnsupported", supported, err)
	}
}

func TestCtlTreeUsesOutputterAndDecodesRows(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	outputter := mocks.NewMockOutputter(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
	tree := `{"result":{"tree":{"workspaces":[{"sessions":[{"id":"row-1"},{"id":"row-2"}]}]}}}`
	outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, "tree", "--json", "--socket", testCtlSock).
		Return([]byte(tree), 0, nil)
	rows, err := ctl.Tree(context.Background())
	if err != nil {
		t.Fatalf("Tree() error = %v", err)
	}
	if want := []string{"row-1", "row-2"}; !equalStrings(t, rows, want) {
		t.Fatalf("Tree() = %#v, want %#v", rows, want)
	}
}

func TestCtlTreeReportsMalformedOutput(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	outputter := mocks.NewMockOutputter(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
	outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, "tree", "--json", "--socket", testCtlSock).
		Return([]byte("not json"), 0, nil)
	if _, err := ctl.Tree(context.Background()); err == nil || !strings.Contains(err.Error(), "decode agterm tree") {
		t.Fatalf("Tree() error = %v, want tree decode error", err)
	}
}

func TestCtlPickUsesOutputterAndAllowsEmptyItems(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	outputter := mocks.NewMockOutputter(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
	outputter.EXPECT().Output(gomock.Any(), []byte("[]"), testCtlPath, "pick", "open", "--prompt", "choose a session", "--allow-custom", "--socket", testCtlSock).
		Return([]byte(`{"result":"custom","query":"new-session"}`), 0, nil)
	result, err := ctl.Pick(context.Background(), []agterm.PickItem{}, "choose a session")
	if err != nil {
		t.Fatalf("Pick() error = %v", err)
	}
	if result != (agterm.PickResult{Kind: "custom", Query: "new-session"}) {
		t.Fatalf("Pick() = %#v, want custom result", result)
	}
}

func TestCtlPickDecodesCancellationEvenWhenCommandReturnsExitError(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	outputter := mocks.NewMockOutputter(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
	outputter.EXPECT().Output(gomock.Any(), []byte("[]"), testCtlPath, "pick", "open", "--prompt", "choose", "--allow-custom", "--socket", testCtlSock).
		Return([]byte(`{"result":"cancelled"}`), 2, errors.New("agtermctl: exit status 2"))
	_, err := ctl.Pick(context.Background(), []agterm.PickItem{}, "choose")
	if !errors.Is(err, agterm.ErrCancelled) {
		t.Fatalf("Pick() error = %v, want ErrCancelled", err)
	}
}

func TestDecodePick(t *testing.T) {
	t.Helper()
	tests := []struct {
		name string
		out  string
		exit int
		want agterm.PickResult
		err  error
	}{
		{name: "picked", out: `{"result":"picked","id":"row-1"}`, want: agterm.PickResult{Kind: "picked", ID: "row-1"}},
		{name: "custom preserves query", out: `{"result":"custom","query":"a query with spaces"}`, want: agterm.PickResult{Kind: "custom", Query: "a query with spaces"}},
		{name: "cancelled result", out: `{"result":"cancelled"}`, err: agterm.ErrCancelled},
		{name: "cancelled exit", exit: 2, err: agterm.ErrCancelled},
		{name: "exit one", exit: 1, err: errors.New("agtermctl pick exited with status 1")},
		{name: "malformed", out: "{", err: errors.New("decode agterm picker result")},
		{name: "empty picked id", out: `{"result":"picked"}`, err: errors.New("empty picked id")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Helper()
			got, err := agterm.DecodePick([]byte(tt.out), tt.exit)
			if tt.err != nil {
				if err == nil || !strings.Contains(err.Error(), tt.err.Error()) {
					t.Fatalf("DecodePick() error = %v, want text %q", err, tt.err)
				}
				if errors.Is(tt.err, agterm.ErrCancelled) && !errors.Is(err, agterm.ErrCancelled) {
					t.Fatalf("DecodePick() error = %v, want ErrCancelled", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("DecodePick() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("DecodePick() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestCtlClosedRowsUsesStreamerAndCloses(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	streamer := mocks.NewMockStreamer(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, nil, streamer)
	stopCalled := false
	streamer.EXPECT().Stream(gomock.Any(), testCtlPath, "events", "--json", "--kind", "session.closed", "--socket", testCtlSock).
		Return(io.NopCloser(strings.NewReader("{\"kind\":\"session.closed\",\"id\":\"row-1\"}\n{\"kind\":\"session.closed\",\"session_id\":\"row-2\"}\n{\"kind\":\"session.closed\",\"session\":\"row-3\",\"workspace\":\"ws-1\",\"window\":\"win-1\",\"payload\":{\"name\":\"x\"}}\n")), func() error {
			stopCalled = true
			return nil
		}, nil)
	rows, err := ctl.ClosedRows(context.Background())
	if err != nil {
		t.Fatalf("ClosedRows() error = %v", err)
	}
	var got []string
	for row := range rows {
		got = append(got, row)
	}
	if want := []string{"row-1", "row-2", "row-3"}; !equalStrings(t, got, want) {
		t.Fatalf("ClosedRows() = %#v, want %#v", got, want)
	}
	if !stopCalled {
		t.Fatal("ClosedRows() did not stop stream")
	}
}

func TestCtlClosedRowsCancelClosesCleanly(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	streamer := mocks.NewMockStreamer(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, nil, streamer)
	reader, writer := io.Pipe()
	stopCalled := make(chan struct{})
	streamer.EXPECT().Stream(gomock.Any(), testCtlPath, "events", "--json", "--kind", "session.closed", "--socket", testCtlSock).
		Return(reader, func() error {
			close(stopCalled)
			return nil
		}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	rows, err := ctl.ClosedRows(ctx)
	if err != nil {
		t.Fatalf("ClosedRows() error = %v", err)
	}
	cancel()
	_ = writer.Close()
	for row := range rows {
		if row != "" {
			t.Fatalf("ClosedRows() yielded row %q after cancellation", row)
		}
	}
	select {
	case <-stopCalled:
	default:
		t.Fatal("ClosedRows() did not stop stream after cancellation")
	}
}

func equalStrings(t *testing.T, got, want []string) bool {
	t.Helper()
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestPickItemJSONTags(t *testing.T) {
	t.Helper()
	got, err := json.Marshal([]agterm.PickItem{{ID: "row", Label: "Row", Subtitle: "cmd · active · 1m"}})
	if err != nil {
		t.Fatalf("marshal PickItem: %v", err)
	}
	if want := `[{"id":"row","label":"Row","subtitle":"cmd · active · 1m"}]`; string(got) != want {
		t.Fatalf("marshal PickItem = %s, want %s", got, want)
	}
}

func TestCtlSurfacesDecodesPanesPerRow(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	outputter := mocks.NewMockOutputter(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
	tree := `{"result":{"tree":{"workspaces":[{"sessions":[
		{"id":"row-1","foreground":["agr","open","h","a"],"splitForeground":["zsh"],"surfaces":[{"kind":"left","paneID":"L","visible":true,"active":false},
			{"kind":"right","paneID":"R","visible":true},{"kind":"scratch","paneID":"S","visible":false}]},
		{"id":"row-2"}]}]}}}`
	outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, "tree", "--json", "--socket", testCtlSock).
		Return([]byte(tree), 0, nil)
	got, err := ctl.Surfaces(context.Background())
	if err != nil {
		t.Fatalf("Surfaces() error = %v", err)
	}
	want := []agterm.Surface{
		{Kind: "left", PaneID: "L", Visible: true, Foreground: []string{"agr", "open", "h", "a"}},
		{Kind: "right", PaneID: "R", Visible: true, Foreground: []string{"zsh"}},
		{Kind: "scratch", PaneID: "S"},
	}
	if len(got["row-1"]) != 3 || !reflect.DeepEqual(got["row-1"], want) {
		t.Fatalf("Surfaces()[row-1] = %#v, want %#v", got["row-1"], want)
	}
	if surfaces, ok := got["row-2"]; !ok || len(surfaces) != 0 {
		t.Fatalf("Surfaces()[row-2] = %#v, %v; want present and empty", surfaces, ok)
	}
}

func TestCtlPaneTextAndTypeLineTargetThePaneByID(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	outputter := mocks.NewMockOutputter(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
	ctx := context.Background()

	outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, "session", "text", "--target", "row-1", "--pane-id", "P", "--socket", testCtlSock).
		Return([]byte("$ \n"), 0, nil)
	if text, err := ctl.PaneText(ctx, "row-1", "P"); err != nil || text != "$ \n" {
		t.Fatalf("PaneText() = (%q, %v)", text, err)
	}
	outputter.EXPECT().Output(gomock.Any(), []byte("--help\n"), testCtlPath, "session", "type", "--stdin", "--target", "row-1", "--pane-id", "P", "--socket", testCtlSock).
		Return(nil, 0, nil)
	if err := ctl.TypeLine(ctx, "row-1", "P", "--help"); err != nil {
		t.Fatalf("TypeLine() error = %v", err)
	}
	outputter.EXPECT().Output(gomock.Any(), []byte("/tmp/image.png "), testCtlPath, "session", "type", "--stdin", "--target", "row-1", "--pane-id", "P", "--socket", testCtlSock).
		Return(nil, 0, nil)
	if err := ctl.Type(ctx, "row-1", "P", "/tmp/image.png "); err != nil {
		t.Fatalf("Type() error = %v", err)
	}
	outputter.EXPECT().Output(gomock.Any(), gomock.Any(), testCtlPath, "session", "type", "--stdin", "--target", "row-1", "--pane-id", "gone", "--socket", testCtlSock).
		Return([]byte("error: unknown pane"), 1, nil)
	if err := ctl.TypeLine(ctx, "row-1", "gone", "x"); err == nil || !strings.Contains(err.Error(), "unknown pane") {
		t.Fatalf("TypeLine() error = %v, want the agtermctl refusal", err)
	}
}

func TestCtlConfirmFailsClosed(t *testing.T) {
	t.Helper()
	args := []any{"ask", "open", "End a1?", "--message", "kills it",
		"--button", "end=End", "--button", "cancel=Cancel", "--destructive", "end", "--default", "cancel",
		"--target", "row-1", "--socket", testCtlSock}
	for _, tc := range []struct {
		name string
		out  string
		exit int
		err  error
		want bool
		fail bool
	}{
		// The answered shape probed on agterm 0.27 with a real click.
		{name: "confirmed", out: `{"id":"end","index":0,"result":"answered","label":"End"}`, want: true},
		{name: "other button", out: `{"id":"cancel","index":1,"result":"answered","label":"Cancel"}`},
		// ExecRunner reports every non-zero exit with an error as well, so
		// the cancel and failure rows carry one, as the real runner does.
		{name: "cancelled", out: `{"result":"cancelled"}`, exit: 2, err: errors.New("exit status 2")},
		{name: "unknown shape", out: `{"result":"pending","id":"end"}`},
		{name: "not json", out: `End`, fail: true},
		{name: "dialog failed", out: `error: no session`, exit: 1, err: errors.New("exit status 1"), fail: true},
		{name: "exec failed", err: errors.New("no agtermctl"), fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			outputter := mocks.NewMockOutputter(ctrl)
			ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
			outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, args...).Return([]byte(tc.out), tc.exit, tc.err)
			got, err := ctl.Confirm(context.Background(), "row-1", "End a1?", "kills it", "end", "End")
			if got != tc.want || (err != nil) != tc.fail {
				t.Fatalf("Confirm() = (%v, %v), want (%v, failure %v)", got, err, tc.want, tc.fail)
			}
		})
	}
}

func TestCtlCloseRow(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	runner := mocks.NewMockRunner(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, runner, nil, nil)
	runner.EXPECT().Run(gomock.Any(), testCtlPath, "session", "close", "--target", "row-1", "--socket", testCtlSock)
	if err := ctl.CloseRow(context.Background(), "row-1"); err != nil {
		t.Fatalf("CloseRow() error = %v", err)
	}
}

// TestCtlConfigPathsReadsListedPaths uses the `hooks list` / `keymap list`
// shapes probed on agterm 0.35.
func TestCtlConfigPathsReadsListedPaths(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	outputter := mocks.NewMockOutputter(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
	outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, "hooks", "list", "--json", "--socket", testCtlSock).
		Return([]byte(`{"result":{"hooks":{"diagnostics":[],"hooks":[],"path":"\/cfg\/hooks.conf"}},"ok":true}`), 0, nil)
	outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, "keymap", "list", "--json", "--socket", testCtlSock).
		Return([]byte(`{"result":{"keymap":{"commands":[],"diagnostics":[],"path":"/cfg/keymap.conf"}},"ok":true}`), 0, nil)
	hooks, keymap, err := ctl.ConfigPaths(context.Background())
	if err != nil || hooks != "/cfg/hooks.conf" || keymap != "/cfg/keymap.conf" {
		t.Fatalf("ConfigPaths() = (%q, %q, %v)", hooks, keymap, err)
	}
}

func TestCtlConfigPathsRejectsMissingPath(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		name string
		out  string
		exit int
		err  error
	}{
		{name: "no path", out: `{"result":{"hooks":{"hooks":[]}},"ok":true}`},
		{name: "relative path", out: `{"result":{"hooks":{"path":"hooks.conf"}},"ok":true}`},
		{name: "not json", out: `ok`},
		{name: "old agterm", out: `Error: Unexpected argument 'hooks'`, exit: 64, err: errors.New("exit status 64")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			outputter := mocks.NewMockOutputter(ctrl)
			ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
			outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, "hooks", "list", "--json", "--socket", testCtlSock).
				Return([]byte(tc.out), tc.exit, tc.err)
			if _, _, err := ctl.ConfigPaths(context.Background()); err == nil {
				t.Fatal("ConfigPaths() error = nil, want failure")
			}
		})
	}
}

func TestCtlReloadReturnsDiagnosticCount(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	outputter := mocks.NewMockOutputter(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
	outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, "keymap", "reload", "--json", "--socket", testCtlSock).
		Return([]byte(`{"ok":true,"result":{"count":2}}`), 0, nil)
	if count, err := ctl.Reload(context.Background(), "keymap"); err != nil || count != 2 {
		t.Fatalf("Reload() = (%d, %v), want (2, nil)", count, err)
	}
	outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, "hooks", "reload", "--json", "--socket", testCtlSock).
		Return([]byte(`no socket`), 1, errors.New("exit status 1"))
	if _, err := ctl.Reload(context.Background(), "hooks"); err == nil {
		t.Fatal("Reload() error = nil, want failure")
	}
}

func TestCtlTreeRowsDecodesPanesAndForegrounds(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	outputter := mocks.NewMockOutputter(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
	tree := `{"result":{"tree":{"workspaces":[{"sessions":[
		{"id":"row-1","name":"agr","hasSplit":true,
			"foreground":["claude","--resume","abc"],"foregroundShell":"zsh",
			"splitForeground":["codex"],"splitForegroundShell":"bash",
			"surfaces":[{"kind":"left","paneID":"L","visible":true},{"kind":"right","paneID":"R","visible":true}]},
		{"id":"row-2","name":"plain","splitForegroundShell":"zsh","surfaces":[{"kind":"left","paneID":"P","visible":true}]},
		{"name":"no id"}]}]}}}`
	outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, "tree", "--json", "--socket", testCtlSock).
		Return([]byte(tree), 0, nil)
	got, err := ctl.TreeRows(context.Background())
	if err != nil {
		t.Fatalf("TreeRows() error = %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("TreeRows() = %#v, want the two rows that have an id", got)
	}
	first := got[0]
	if first.ID != "row-1" || first.Name != "agr" || !first.HasSplit {
		t.Fatalf("first row = %#v", first)
	}
	if strings.Join(first.Foreground, " ") != "claude --resume abc" || first.ForegroundShell != "zsh" {
		t.Fatalf("left foreground = %#v, %q", first.Foreground, first.ForegroundShell)
	}
	if strings.Join(first.SplitForeground, " ") != "codex" || first.SplitForegroundShell != "bash" {
		t.Fatalf("split foreground = %#v, %q", first.SplitForeground, first.SplitForegroundShell)
	}
	wantPanes := []agterm.Surface{{Kind: "left", PaneID: "L", Visible: true}, {Kind: "right", PaneID: "R", Visible: true}}
	if len(first.Surfaces) != 2 || !reflect.DeepEqual(first.Surfaces, wantPanes) {
		t.Fatalf("panes = %#v, want %#v", first.Surfaces, wantPanes)
	}
	second := got[1]
	if second.HasSplit || second.Foreground != nil || second.SplitForeground != nil || second.SplitForegroundShell != "zsh" {
		t.Fatalf("a row without those fields = %#v", second)
	}
}

func TestCtlTreeRowsReportsCommandFailure(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	outputter := mocks.NewMockOutputter(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
	outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, "tree", "--json", "--socket", testCtlSock).
		Return([]byte("boom"), 1, errors.New("exit 1"))
	if _, err := ctl.TreeRows(context.Background()); err == nil || !strings.Contains(err.Error(), "tree") {
		t.Fatalf("TreeRows() error = %v", err)
	}
}

func TestCtlExecAppendsTheSocketAndStreams(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	executor := mocks.NewMockExecutor(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, nil, nil, agterm.WithExecutor(executor))
	var stdout, stderr strings.Builder
	executor.EXPECT().Exec(gomock.Any(), []byte("in"), &stdout, &stderr, testCtlPath, "tree", "--json", "--socket", testCtlSock).
		Return(2, nil)
	code, err := ctl.Exec(context.Background(), []byte("in"), &stdout, &stderr, "tree", "--json")
	if code != 2 || err != nil {
		t.Fatalf("Exec() = %d, %v, want 2 passed through", code, err)
	}
}

func TestCtlAskOpenUsesExactArgvAndReadsTheID(t *testing.T) {
	t.Helper()
	request := agterm.AskRequest{
		Title: "Anything on h wants to type", Message: "From session w1: ⟦hi⟧",
		Buttons: []agterm.AskButton{{ID: "once", Label: "Allow once"}, {ID: "deny", Label: "Deny"}},
		Default: "deny", Row: "row-1", PaneID: "pane-1",
	}
	args := []any{"ask", "open", request.Title, "--message", request.Message,
		"--button", "once=Allow once", "--button", "deny=Deny", "--default", "deny", "--no-block",
		"--pane-id", "pane-1", "--target", "row-1", "--socket", testCtlSock}
	for _, tc := range []struct{ name, out string }{
		{"bare", `{"id":"dlg-1"}`},
		{"wrapped", `{"ok":true,"result":{"id":"dlg-1"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			outputter := mocks.NewMockOutputter(ctrl)
			ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
			outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, args...).Return([]byte(tc.out), 0, nil)
			id, err := ctl.AskOpen(context.Background(), request)
			if err != nil || id != "dlg-1" {
				t.Fatalf("AskOpen() = %q, %v, want dlg-1", id, err)
			}
		})
	}
}

func TestCtlAskOpenFailures(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		name    string
		out     string
		exit    int
		err     error
		pending bool
	}{
		{name: "dialog already pending", out: "error: ask already pending", exit: 1, err: errors.New("exit status 1"), pending: true},
		{name: "other failure", out: "error: no session", exit: 1, err: errors.New("exit status 1")},
		{name: "not json", out: "dlg-1"},
		{name: "no id", out: `{"ok":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			outputter := mocks.NewMockOutputter(ctrl)
			ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
			outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, gomock.Any()).Return([]byte(tc.out), tc.exit, tc.err)
			_, err := ctl.AskOpen(context.Background(), agterm.AskRequest{Title: "t", Default: "d"})
			if err == nil || errors.Is(err, agterm.ErrAskPending) != tc.pending {
				t.Fatalf("AskOpen() error = %v, want a failure (pending %v)", err, tc.pending)
			}
		})
	}
}

func TestCtlAskResultStates(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		name string
		out  string
		exit int
		err  error
		want agterm.AskAnswer
		fail bool
	}{
		{name: "pending", out: `{"result":"pending"}`, exit: 1, err: errors.New("exit status 1"), want: agterm.AskAnswer{State: agterm.AskPending}},
		{name: "cancelled", out: `{"result":"cancelled"}`, exit: 2, err: errors.New("exit status 2"), want: agterm.AskAnswer{State: agterm.AskCancelled}},
		{name: "answered", out: `{"result":"answered","id":"pair"}`, want: agterm.AskAnswer{State: agterm.AskAnswered, ID: "pair"}},
		{name: "exit 1 but not pending", out: `{"result":"answered","id":"x"}`, exit: 1, err: errors.New("exit status 1"), fail: true},
		{name: "error text", out: "error: no such dialog", exit: 1, err: errors.New("exit status 1"), fail: true},
		{name: "exec failed", err: errors.New("no agtermctl"), fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			outputter := mocks.NewMockOutputter(ctrl)
			ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
			outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, "ask", "result", "dlg-1", "--socket", testCtlSock).
				Return([]byte(tc.out), tc.exit, tc.err)
			got, err := ctl.AskResult(context.Background(), "dlg-1")
			if (err != nil) != tc.fail || got != tc.want {
				t.Fatalf("AskResult() = %+v, %v, want %+v (failure %v)", got, err, tc.want, tc.fail)
			}
		})
	}
}

func TestCtlAskCancelUsesExactArgv(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	runner := mocks.NewMockRunner(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, runner, nil, nil)
	runner.EXPECT().Run(gomock.Any(), testCtlPath, "ask", "cancel", "dlg-1", "--socket", testCtlSock).Return(nil)
	if err := ctl.AskCancel(context.Background(), "dlg-1"); err != nil {
		t.Fatalf("AskCancel() error = %v", err)
	}
}

func TestCtlTreeRowsDecodesHTMLOverlays(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	outputter := mocks.NewMockOutputter(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
	tree := `{"result":{"tree":{"workspaces":[{"sessions":[
		{"id":"row-1","htmlOverlays":[{"id":"PG1","pane":"left","state":"loaded","javascript":true},{"id":"PG2","state":"loading"}]},
		{"id":"row-2"}]}]}}}`
	outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, "tree", "--json", "--socket", testCtlSock).
		Return([]byte(tree), 0, nil)
	rows, err := ctl.TreeRows(context.Background())
	if err != nil {
		t.Fatalf("TreeRows() error = %v", err)
	}
	want := []agterm.HTMLOverlay{{ID: "PG1", Pane: "left", State: "loaded"}, {ID: "PG2", State: "loading"}}
	if len(rows[0].HTMLOverlays) != 2 || rows[0].HTMLOverlays[0] != want[0] || rows[0].HTMLOverlays[1] != want[1] || rows[1].HTMLOverlays != nil {
		t.Fatalf("overlays = %+v / %+v, want %+v and none", rows[0].HTMLOverlays, rows[1].HTMLOverlays, want)
	}
}

func TestCtlNotifyUsesExactArgv(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	runner := mocks.NewMockRunner(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, runner, nil, nil)
	runner.EXPECT().Run(gomock.Any(), testCtlPath, "notify", "body text", "--title", "a title", "--target", "row-1", "--socket", testCtlSock).Return(nil)
	if err := ctl.Notify(context.Background(), "row-1", "a title", "body text"); err != nil {
		t.Fatalf("Notify() error = %v", err)
	}
}

func TestCtlWorkspacesListsRowsPerWorkspace(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	outputter := mocks.NewMockOutputter(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
	tree := `{"result":{"tree":{"workspaces":[
		{"id":"W1","name":"local","active":false,"sessions":[{"id":"row-1"}]},
		{"id":"W2","name":"myhost - tools","active":true,"sessions":[{"id":"row-2"},{"id":"row-3"}]}]}}}`
	outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, "tree", "--json", "--socket", testCtlSock).
		Return([]byte(tree), 0, nil)
	got, err := ctl.Workspaces(context.Background())
	if err != nil {
		t.Fatalf("Workspaces() error = %v", err)
	}
	want := []agterm.Workspace{
		{ID: "W1", Name: "local", Rows: []string{"row-1"}},
		{ID: "W2", Name: "myhost - tools", Rows: []string{"row-2", "row-3"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Workspaces() = %#v, want %#v", got, want)
	}
}

func TestCtlNewRowPlacesTheRow(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		name  string
		row   agterm.NewRow
		where []any
	}{
		{name: "after a row", row: agterm.NewRow{Name: "a2", After: "row-1"}, where: []any{"--after", "row-1"}},
		{name: "in a workspace", row: agterm.NewRow{Name: "a2", Workspace: "W2"}, where: []any{"--workspace", "W2"}},
		{name: "in a named workspace", row: agterm.NewRow{Name: "a2", WorkspaceName: "staging box"},
			where: []any{"--workspace-name", "staging box", "--create-workspace"}},
		{name: "current workspace", row: agterm.NewRow{Name: "a2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			outputter := mocks.NewMockOutputter(ctrl)
			ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
			args := append(append([]any{"session", "new", "--name", "a2"}, tc.where...), "--json", "--socket", testCtlSock)
			outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, args...).
				Return([]byte(`{"ok":true,"result":{"id":"NEW"}}`), 0, nil)
			if id, err := ctl.NewRow(context.Background(), tc.row); err != nil || id != "NEW" {
				t.Fatalf("NewRow() = (%q, %v), want NEW", id, err)
			}
		})
	}
}

func TestCtlNewRowReportsFailures(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		name string
		out  string
		exit int
		err  error
		want string
	}{
		{name: "refused", out: `error: workspace not found`, exit: 1, err: errors.New("exit status 1"), want: "workspace not found"},
		{name: "no id", out: `{"ok":true,"result":{}}`, want: "no id"},
		{name: "not json", out: `ok`, want: "decode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			outputter := mocks.NewMockOutputter(ctrl)
			ctl := agterm.NewCtl(testCtlPath, testCtlSock, nil, outputter, nil)
			outputter.EXPECT().Output(gomock.Any(), gomock.Any(), testCtlPath, gomock.Any()).
				Return([]byte(tc.out), tc.exit, tc.err).AnyTimes()
			if _, err := ctl.NewRow(context.Background(), agterm.NewRow{Name: "a2"}); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("NewRow() error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCtlInWindowPinsTheFlowsCommands(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	outputter := mocks.NewMockOutputter(ctrl)
	runner := mocks.NewMockRunner(ctrl)
	base := agterm.NewCtl(testCtlPath, testCtlSock, runner, outputter, nil)
	ctl := base.InWindow("WIN")
	ctx := context.Background()
	pinned := []any{"--window", "WIN", "--socket", testCtlSock}
	tree := `{"result":{"tree":{"workspaces":[]}}}`

	outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, append([]any{"tree", "--json"}, pinned...)...).Return([]byte(tree), 0, nil)
	if _, err := ctl.Workspaces(ctx); err != nil {
		t.Fatalf("Workspaces() error = %v", err)
	}
	outputter.EXPECT().Output(gomock.Any(), gomock.Any(), testCtlPath, append([]any{"pick", "open", "--prompt", "p", "--allow-custom"}, pinned...)...).
		Return([]byte(`{"result":"picked","id":"x"}`), 0, nil)
	if _, err := ctl.Pick(ctx, nil, "p"); err != nil {
		t.Fatalf("Pick() error = %v", err)
	}
	outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, append([]any{"session", "new", "--name", "a2", "--after", "row-1", "--json"}, pinned...)...).
		Return([]byte(`{"ok":true,"result":{"id":"NEW"}}`), 0, nil)
	if _, err := ctl.NewRow(ctx, agterm.NewRow{Name: "a2", After: "row-1"}); err != nil {
		t.Fatalf("NewRow() error = %v", err)
	}
	outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, append([]any{"session", "text", "--target", "NEW", "--pane-id", "P"}, pinned...)...).Return(nil, 0, nil)
	if _, err := ctl.PaneText(ctx, "NEW", "P"); err != nil {
		t.Fatalf("PaneText() error = %v", err)
	}
	outputter.EXPECT().Output(gomock.Any(), []byte("x\n"), testCtlPath, append([]any{"session", "type", "--stdin", "--target", "NEW", "--pane-id", "P"}, pinned...)...).Return(nil, 0, nil)
	if err := ctl.TypeLine(ctx, "NEW", "P", "x"); err != nil {
		t.Fatalf("TypeLine() error = %v", err)
	}
	runner.EXPECT().Run(gomock.Any(), testCtlPath, append([]any{"session", "close", "--target", "NEW"}, pinned...)...)
	if err := ctl.CloseRow(ctx, "NEW"); err != nil {
		t.Fatalf("CloseRow() error = %v", err)
	}
	outputter.EXPECT().Output(gomock.Any(), []byte(nil), testCtlPath, "tree", "--json", "--socket", testCtlSock).Return([]byte(tree), 0, nil)
	if _, err := base.Workspaces(ctx); err != nil {
		t.Fatalf("unscoped Workspaces() error = %v", err)
	}
}

func TestCtlRestartPaneAndSplitVisibility(t *testing.T) {
	t.Helper()
	ctrl := gomock.NewController(t)
	runner := mocks.NewMockRunner(ctrl)
	ctl := agterm.NewCtl(testCtlPath, testCtlSock, runner, nil, nil)
	ctx := context.Background()

	gomock.InOrder(
		runner.EXPECT().Run(gomock.Any(), testCtlPath, "session", "restart", "--target", "row-1", "--pane-id", "pane-1", "--socket", testCtlSock).Return(nil),
		runner.EXPECT().Run(gomock.Any(), testCtlPath, "session", "split", "visibility", "on", "--target", "row-1", "--socket", testCtlSock).Return(nil),
		runner.EXPECT().Run(gomock.Any(), testCtlPath, "session", "split", "visibility", "off", "--target", "row-1", "--socket", testCtlSock).Return(errors.New("boom")),
	)
	if err := ctl.RestartPane(ctx, "row-1", "pane-1"); err != nil {
		t.Fatalf("RestartPane() = %v", err)
	}
	if err := ctl.SplitVisibility(ctx, "row-1", true); err != nil {
		t.Fatalf("SplitVisibility(on) = %v", err)
	}
	if err := ctl.SplitVisibility(ctx, "row-1", false); err == nil {
		t.Fatal("SplitVisibility(off) error = nil, want the runner's")
	}
}
