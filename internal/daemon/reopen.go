package daemon

import (
	"context"
	"path"
	"strings"
	"time"

	"github.com/k0nsta/agterm-remote/internal/bindings"
	"github.com/k0nsta/agterm-remote/internal/remote"
)

// stuckMinAge keeps a pane `agr open` bound moments ago out of reopenStuck:
// its session may still be starting on the host.
const stuckMinAge = time.Minute

// defaultPaneRetry spaces the restart attempts on a hidden split, which agterm
// needs a moment to realize once shown.
const defaultPaneRetry = 500 * time.Millisecond

// paneRetries bounds those attempts.
const paneRetries = 10

// paneState is what one agterm pane runs, and whether it is a hidden split.
type paneState struct {
	foreground  []string
	hiddenSplit bool
}

// reopenStuck restarts every bound pane that still runs `agr open <host>
// <name>` while <name> no longer runs on the host. After a host reboot a mosh
// client waits forever for a server that is gone, so `agr open` never returns
// and never restores the session. Restarting the pane runs the same `agr open`
// again, which restores the session, and its Claude, from what the host
// remembers. A pane that runs anything else is left alone.
func (d *Daemon) reopenStuck(ctx context.Context, host string, bound []bindings.Binding, live map[string]remote.Session) {
	if d.panes == nil {
		return
	}
	now := time.Now()
	stuck := make([]bindings.Binding, 0, len(bound))
	for _, binding := range bound {
		if _, ok := live[binding.Name]; ok || binding.PaneID == "" || now.Sub(binding.BoundAt) < stuckMinAge {
			continue
		}
		stuck = append(stuck, binding)
	}
	if len(stuck) == 0 {
		return
	}
	rows, err := d.panes.TreeRows(ctx)
	if err != nil {
		d.logf("warning: reopen sessions for %s: read agterm panes: %v", host, err)
		return
	}
	panes := make(map[string]paneState)
	for _, row := range rows {
		for _, surface := range row.Surfaces {
			switch surface.Kind {
			case "left", "top", "primary":
				panes[row.ID+"/"+surface.PaneID] = paneState{foreground: row.Foreground}
			case "right", "bottom", "split":
				panes[row.ID+"/"+surface.PaneID] = paneState{foreground: row.SplitForeground, hiddenSplit: !surface.Visible}
			}
		}
	}
	for _, binding := range stuck {
		pane, ok := panes[binding.Row+"/"+binding.PaneID]
		if !ok || !opensSession(pane.foreground, host, binding.Name) {
			continue
		}
		d.logf("%s: session %s is gone but its pane still waits on it; restarting the pane to restore it", host, binding.Name)
		if err := d.restartPane(ctx, binding.Row, binding.PaneID, pane.hiddenSplit); err != nil {
			d.logf("warning: reopen %s on %s: %v", binding.Name, host, err)
		}
	}
}

// opensSession reports whether argv is `agr open <host> <name> …`.
func opensSession(argv []string, host, name string) bool {
	return len(argv) >= 4 && path.Base(argv[0]) == "agr" && argv[1] == "open" && argv[2] == host && argv[3] == name
}

// restartPane restarts one pane. agterm cannot restart a hidden split ("not
// realized"), so one is shown for the restart and hidden again.
func (d *Daemon) restartPane(ctx context.Context, row, paneID string, hiddenSplit bool) error {
	if !hiddenSplit {
		return d.panes.RestartPane(ctx, row, paneID)
	}
	if err := d.panes.SplitVisibility(ctx, row, true); err != nil {
		return err
	}
	defer func() {
		if err := d.panes.SplitVisibility(ctx, row, false); err != nil {
			d.logf("warning: hide the split of %s again: %v", row, err)
		}
	}()
	var err error
	for range paneRetries {
		if err = d.panes.RestartPane(ctx, row, paneID); err == nil || !strings.Contains(err.Error(), "not realized") {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d.paneRetry):
		}
	}
	return err
}
