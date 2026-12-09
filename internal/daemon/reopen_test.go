package daemon

import (
	"bytes"
	"context"
	"errors"
	"log"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k0nsta/agterm-remote/internal/agterm"
	"github.com/k0nsta/agterm-remote/internal/bindings"
	"github.com/k0nsta/agterm-remote/internal/bridge"
	"github.com/k0nsta/agterm-remote/internal/paths/pathstest"
	"github.com/k0nsta/agterm-remote/internal/remote"
)

type fakePanes struct {
	rows       []agterm.TreeRow
	treeErr    error
	notReady   int // restarts that fail "not realized" before one succeeds
	restartErr error
	calls      []string
}

func (f *fakePanes) TreeRows(context.Context) ([]agterm.TreeRow, error) {
	f.calls = append(f.calls, "tree")
	return f.rows, f.treeErr
}

func (f *fakePanes) RestartPane(_ context.Context, row, paneID string) error {
	f.calls = append(f.calls, "restart "+row+" "+paneID)
	if f.notReady > 0 {
		f.notReady--
		return errors.New("agtermctl: exit status 1: error: session not realized")
	}
	return f.restartErr
}

func (f *fakePanes) SplitVisibility(_ context.Context, row string, visible bool) error {
	state := "off"
	if visible {
		state = "on"
	}
	f.calls = append(f.calls, "split "+state+" "+row)
	return nil
}

func reopenDaemon(t *testing.T, panes *fakePanes) (*Daemon, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	d := New(Config{Dirs: pathstest.Dirs(t), Panes: panes, Logger: log.New(&logs, "", 0)})
	d.paneRetry = time.Millisecond
	return d, &logs
}

func oldBinding(t *testing.T, row, host, name string) bindings.Binding {
	t.Helper()
	binding := daemonBinding(t, row, host, name)
	binding.BoundAt = time.Now().Add(-time.Hour)
	return binding
}

func treeRow(t *testing.T, id string, left []string, right []string, rightVisible bool) agterm.TreeRow {
	t.Helper()
	row := agterm.TreeRow{ID: id, Foreground: left, Surfaces: []agterm.Surface{{Kind: "left", PaneID: "pane-" + id, Visible: true}}}
	if right != nil {
		row.SplitForeground = right
		row.Surfaces = append(row.Surfaces, agterm.Surface{Kind: "right", PaneID: "split-" + id, Visible: rightVisible})
	}
	return row
}

func TestReopenStuckRestartsPanesWaitingOnAGoneSession(t *testing.T) {
	t.Helper()
	host := "myhost"
	panes := &fakePanes{rows: []agterm.TreeRow{
		treeRow(t, "row-gone", []string{"/opt/homebrew/bin/agr", "open", host, "api", "--cwd", "/home/me/api"}, nil, false),
		treeRow(t, "row-live", []string{"agr", "open", host, "web"}, nil, false),
		treeRow(t, "row-shell", []string{"zsh"}, nil, false),
		treeRow(t, "row-other", []string{"agr", "open", "otherhost", "db"}, nil, false),
	}}
	d, logs := reopenDaemon(t, panes)
	bound := []bindings.Binding{
		oldBinding(t, "row-gone", host, "api"),
		oldBinding(t, "row-live", host, "web"),
		oldBinding(t, "row-shell", host, "notes"),
		oldBinding(t, "row-other", host, "db"),
	}
	d.reopenStuck(context.Background(), host, bound, map[string]remote.Session{"web": {Name: "web"}})

	want := []string{"tree", "restart row-gone pane-row-gone"}
	if !reflect.DeepEqual(panes.calls, want) {
		t.Fatalf("calls = %#v, want %#v", panes.calls, want)
	}
	if !strings.Contains(logs.String(), "session api is gone") {
		t.Fatalf("log = %q, want the reopen named", logs.String())
	}
}

func TestReopenStuckShowsAHiddenSplitForTheRestart(t *testing.T) {
	t.Helper()
	host := "myhost"
	panes := &fakePanes{notReady: 2, rows: []agterm.TreeRow{
		treeRow(t, "row", []string{"agr", "open", host, "api"}, []string{"agr", "open", host, "api-2"}, false),
	}}
	d, _ := reopenDaemon(t, panes)
	split := oldBinding(t, "row", host, "api-2")
	split.Pane, split.PaneID = "right", "split-row"
	d.reopenStuck(context.Background(), host, []bindings.Binding{oldBinding(t, "row", host, "api"), split}, map[string]remote.Session{"api": {Name: "api"}})

	want := []string{"tree", "split on row", "restart row split-row", "restart row split-row", "restart row split-row", "split off row"}
	if !reflect.DeepEqual(panes.calls, want) {
		t.Fatalf("calls = %#v, want %#v", panes.calls, want)
	}
}

func TestReopenStuckLeavesFreshAndUnreadablePanes(t *testing.T) {
	t.Helper()
	host := "myhost"
	fresh := daemonBinding(t, "row", host, "api") // bound just now: may still be starting
	noPane := oldBinding(t, "row", host, "api")
	noPane.PaneID = ""
	for _, tc := range []struct {
		name  string
		bound bindings.Binding
		want  []string
	}{
		{"bound just now", fresh, nil},
		{"binding without a pane id", noPane, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			panes := &fakePanes{rows: []agterm.TreeRow{treeRow(t, "row", []string{"agr", "open", host, "api"}, nil, false)}}
			d, _ := reopenDaemon(t, panes)
			d.reopenStuck(context.Background(), host, []bindings.Binding{tc.bound}, map[string]remote.Session{})
			if !reflect.DeepEqual(panes.calls, tc.want) {
				t.Fatalf("calls = %#v, want %#v", panes.calls, tc.want)
			}
		})
	}
}

func TestReopenStuckLogsFailures(t *testing.T) {
	t.Helper()
	host := "myhost"
	bound := []bindings.Binding{oldBinding(t, "row", host, "api")}
	rows := []agterm.TreeRow{treeRow(t, "row", []string{"agr", "open", host, "api"}, nil, false)}
	for _, tc := range []struct {
		name  string
		panes *fakePanes
		log   string
	}{
		{"tree unreadable", &fakePanes{treeErr: errors.New("socket gone")}, "read agterm panes: socket gone"},
		{"restart refused", &fakePanes{rows: rows, restartErr: errors.New("no such session")}, "reopen api on myhost: no such session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, logs := reopenDaemon(t, tc.panes)
			d.reopenStuck(context.Background(), host, bound, map[string]remote.Session{})
			if !strings.Contains(logs.String(), tc.log) {
				t.Fatalf("log = %q, want %q", logs.String(), tc.log)
			}
		})
	}
}

func TestReopenStuckWithoutPanesDoesNothing(t *testing.T) {
	t.Helper()
	d := New(Config{Dirs: pathstest.Dirs(t)})
	d.reopenStuck(context.Background(), "myhost", []bindings.Binding{oldBinding(t, "row", "myhost", "api")}, nil)
}

func TestBridgeUpReopensARowWhoseSessionDiedWithTheHost(t *testing.T) {
	t.Helper()
	dirs := pathstest.Dirs(t)
	trace := newTask10Trace(t)
	r := newTask10Remote(t, trace)
	host := "host-a"
	r.home[host] = "/home/test"
	r.sessions[host] = []remote.Session{} // the host rebooted: nothing runs
	store := bindings.New(dirs)
	if err := store.Save([]bindings.Binding{oldBinding(t, "row-api", host, "api")}); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	panes := &syncPanes{fakePanes: fakePanes{rows: []agterm.TreeRow{treeRow(t, "row-api", []string{"agr", "open", host, "api"}, nil, false)}}}
	factory := &task10Supervisors{}
	config := task10Config(t, dirs, r, newTask10UI(t, trace), nil, newTask10Sink(t, trace), factory, store)
	config.Panes = panes
	d := New(config)
	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer func() { _ = d.Close() }()
	factory.latest(t).changes <- bridge.StateUp

	waitForTask10(t, func() bool {
		return panes.has(t, "restart row-api pane-row-api")
	})
}

// syncPanes guards fakePanes for a test where the daemon calls it from its own goroutine.
type syncPanes struct {
	mu sync.Mutex
	fakePanes
}

func (s *syncPanes) TreeRows(ctx context.Context) ([]agterm.TreeRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fakePanes.TreeRows(ctx)
}

func (s *syncPanes) RestartPane(ctx context.Context, row, paneID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fakePanes.RestartPane(ctx, row, paneID)
}

func (s *syncPanes) SplitVisibility(ctx context.Context, row string, visible bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fakePanes.SplitVisibility(ctx, row, visible)
}

func (s *syncPanes) has(t *testing.T, call string) bool {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, got := range s.calls {
		if got == call {
			return true
		}
	}
	return false
}
