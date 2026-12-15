package manager

// Game link: lets the in-game "Switchyard Link" mod see available updates and
// queue them. Railroader loads every mod at startup and keeps its DLLs open, so
// queued updates are installed only after the game has closed.
//
// The mod sends a heartbeat every few seconds while the game runs and an exit
// notice when the game quits. Switchyard installs the queue once it has the
// exit notice (or the heartbeats stop), retrying while files are still locked.

import (
	"context"
	"fmt"
	"sort"
	"switchyard/internal/forge"
	"sync"
	"time"
)

const (
	gameHeartbeatTimeout = 45 * time.Second // no heartbeat this long = game gone (crash, kill)
	gameExitSettle       = 4 * time.Second  // let the process finish exiting
	updateRetryDelay     = 5 * time.Second
	updateRetries        = 12 // ~1 minute of retries for files Windows still has locked
	steamRunURL          = "steam://rungameid/1683150"
)

// GameUpdate is one available update as shown in game.
type GameUpdate struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Identifier       string `json:"identifier,omitempty"`
	InstalledVersion string `json:"installedVersion"`
	LatestVersion    string `json:"latestVersion"`
	Notes            string `json:"notes,omitempty"`
	PublishedAt      string `json:"publishedAt,omitempty"`
	IsDLL            bool   `json:"isDll"`
	BreaksPins       bool   `json:"breaksPins"`
	Queued           bool   `json:"queued"`
}

// GameStatus is the in-game view of Switchyard.
type GameStatus struct {
	Updates      []GameUpdate `json:"updates"`
	Queued       []string     `json:"queued"`
	QueuedWatch  []string     `json:"queuedWatch"`
	Relaunch     bool         `json:"relaunch"`
	LastResult   string       `json:"lastResult,omitempty"`
	LastResultAt string       `json:"lastResultAt,omitempty"`
}

type gameLink struct {
	mu            sync.Mutex
	lastBeat      time.Time
	exitRequested bool
	applying      bool
	startedAt     time.Time
	lastResult    string
	lastResultAt  time.Time
	openURL       func(string) error
	notify        func(title, body string) error
}

// StartGameLink starts the background watcher that installs queued updates
// once Railroader has closed. openURL is used to relaunch the game via Steam.
func (m *Manager) StartGameLink(ctx context.Context, openURL func(string) error, notify func(title, body string) error) {
	m.game.mu.Lock()
	m.game.startedAt = time.Now()
	m.game.openURL = openURL
	m.game.notify = notify
	m.game.mu.Unlock()

	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if m.gameClosedWithQueue() {
					m.applyQueuedUpdates(ctx)
				}
			}
		}
	}()
}

// gameClosedWithQueue reports whether there is a queue and the game is gone.
func (m *Manager) gameClosedWithQueue() bool {
	queued, _ := m.store.PendingUpdates()
	queuedWatch := m.store.PendingWatchZips()
	if len(queued) == 0 && len(queuedWatch) == 0 {
		return false
	}
	g := &m.game
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.applying {
		return false
	}
	now := time.Now()
	switch {
	case g.exitRequested:
		return now.Sub(g.lastBeat) >= gameExitSettle
	case !g.lastBeat.IsZero():
		return now.Sub(g.lastBeat) >= gameHeartbeatTimeout
	default:
		// A queue left from an earlier session and no game seen since Switchyard started.
		return now.Sub(g.startedAt) >= gameHeartbeatTimeout
	}
}

// GameHeartbeat records that the game is running.
func (m *Manager) GameHeartbeat() {
	m.game.mu.Lock()
	m.game.lastBeat = time.Now()
	m.game.exitRequested = false
	m.game.mu.Unlock()
}

// IsGameRunning reports whether Switchyard Link sent a recent heartbeat and has not signaled exit.
func (m *Manager) IsGameRunning() bool {
	m.game.mu.Lock()
	defer m.game.mu.Unlock()
	if m.game.exitRequested || m.game.lastBeat.IsZero() {
		return false
	}
	return time.Since(m.game.lastBeat) < gameHeartbeatTimeout
}

// OpenUI opens a Switchyard web UI URL in the user's default browser.
func (m *Manager) OpenUI(targetURL string) error {
	m.game.mu.Lock()
	open := m.game.openURL
	m.game.mu.Unlock()
	if open == nil {
		return fmt.Errorf("browser opener not available")
	}
	return open(targetURL)
}

// GameExiting records that the game is quitting now. relaunch, when given,
// replaces the earlier choice of whether to start the game again afterwards.
func (m *Manager) GameExiting(relaunch *bool) {
	q, _ := m.store.PendingUpdates()
	qw := m.store.PendingWatchZips()
	if relaunch != nil {
		if len(q) > 0 {
			_ = m.store.SetPendingUpdates(q, *relaunch)
		} else if len(qw) > 0 {
			_ = m.store.SetPendingWatchZips(qw, *relaunch)
		}
	}
	m.game.mu.Lock()
	m.game.lastBeat = time.Now()
	m.game.exitRequested = true
	m.game.mu.Unlock()
	if total := len(q) + len(qw); total > 0 {
		m.logEvent("info", "", fmt.Sprintf("Railroader is closing; installing %d queued mod(s) in a moment.", total))
	}
}

// GameStatus lists available updates (from the last check) and the queue.
func (m *Manager) GameStatus() GameStatus {
	queued, relaunch := m.store.PendingUpdates()
	queuedWatch := m.store.PendingWatchZips()
	isQueued := make(map[string]bool, len(queued))
	for _, id := range queued {
		isQueued[id] = true
	}
	st := GameStatus{Queued: queued, QueuedWatch: queuedWatch, Relaunch: relaunch, Updates: []GameUpdate{}}
	if st.Queued == nil {
		st.Queued = []string{}
	}
	if st.QueuedWatch == nil {
		st.QueuedWatch = []string{}
	}
	for _, v := range m.ListModViews() {
		if !v.HasUpdate {
			continue
		}
		st.Updates = append(st.Updates, GameUpdate{
			ID: v.ID, Name: v.DisplayName, Identifier: v.Identifier,
			InstalledVersion: v.InstalledVersion, LatestVersion: v.LatestVersion,
			Notes: v.LatestNotes, PublishedAt: v.LatestPublishedAt, IsDLL: v.IsDLL,
			BreaksPins: v.UpdateBreaksDeps, Queued: isQueued[v.ID],
		})
	}
	sort.Slice(st.Updates, func(i, j int) bool { return st.Updates[i].Name < st.Updates[j].Name })
	m.game.mu.Lock()
	st.LastResult = m.game.lastResult
	if !m.game.lastResultAt.IsZero() {
		st.LastResultAt = m.game.lastResultAt.UTC().Format(time.RFC3339)
	}
	m.game.mu.Unlock()
	return st
}

// QueueUpdates sets which updates to install when the game closes. With all
// set, every update currently available (and not blocked by a pin) is queued.
func (m *Manager) QueueUpdates(ids []string, all, relaunch bool) (GameStatus, error) {
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var queue []string
	views := m.ListModViews()
	for _, v := range views {
		if !v.HasUpdate || v.UpdateBreaksDeps {
			continue
		}
		if all || want[v.ID] {
			queue = append(queue, v.ID)
		}
	}
	// New mods queued to install (not installed yet) stay queued, unless this is a cancel.
	if len(ids) > 0 || all {
		old, _ := m.store.PendingUpdates()
		for _, id := range old {
			for _, v := range views {
				if v.ID == id && v.InstalledVersion == "" {
					queue = append(queue, id)
				}
			}
		}
	}
	if err := m.store.SetPendingUpdates(queue, relaunch); err != nil {
		return GameStatus{}, err
	}
	if len(queue) > 0 {
		m.logEvent("info", "", fmt.Sprintf("Queued %d update(s) from in game; they install when Railroader closes.", len(queue)))
	}
	m.notifyChanged("")
	return m.GameStatus(), nil
}

func (m *Manager) applyQueuedUpdates(ctx context.Context) {
	g := &m.game
	g.mu.Lock()
	g.applying = true
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.applying = false
		g.exitRequested = false
		g.lastBeat = time.Time{}
		g.startedAt = time.Now()
		g.mu.Unlock()
	}()

	queued, relaunch := m.store.PendingUpdates()
	queuedWatch := m.store.PendingWatchZips()
	totalQueued := len(queued) + len(queuedWatch)
	m.logEvent("info", "", fmt.Sprintf("Railroader has closed; installing %d queued mod(s).", totalQueued))

	var done, failed []string
	for _, id := range queued {
		var err error
		for attempt := 0; attempt < updateRetries; attempt++ {
			if _, err = m.InstallOrUpdate(ctx, id); err == nil || forge.IsRateLimit(err) {
				break // retries are for files still locked; waiting won't lift the GitHub limit
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(updateRetryDelay):
			}
		}
		name := id
		if mod, ok := m.store.GetMod(id); ok && mod.Name != "" {
			name = mod.Name
		}
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s (%v)", name, err))
		} else {
			done = append(done, name)
		}
	}
	for _, fileName := range queuedWatch {
		var views []*ModView
		var err error
		for attempt := 0; attempt < updateRetries; attempt++ {
			if views, err = m.InstallWatchedZip(ctx, fileName); err == nil {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(updateRetryDelay):
			}
		}
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s (%v)", fileName, err))
		} else if len(views) > 0 {
			for _, v := range views {
				done = append(done, v.DisplayName)
			}
		} else {
			done = append(done, fileName)
		}
	}
	_ = m.store.SetPendingUpdates(nil, false)
	_ = m.store.SetPendingWatchZips(nil, false)

	result := fmt.Sprintf("Installed %d mod(s) after Railroader closed", len(done))
	if len(failed) > 0 {
		result += fmt.Sprintf("; %d failed: %v", len(failed), failed)
	}
	g.mu.Lock()
	g.lastResult = result
	g.lastResultAt = time.Now()
	open := g.openURL
	notify := g.notify
	g.mu.Unlock()
	if notify != nil {
		_ = notify("Switchyard", result+".")
	}
	level := "success"
	if len(failed) > 0 {
		level = "warn"
	}
	m.logEvent(level, "", result+".")
	m.notifyChanged("")

	if relaunch && open != nil {
		if err := open(steamRunURL); err != nil {
			m.logEvent("warn", "", "Could not restart Railroader through Steam: "+err.Error())
		}
	}
}
