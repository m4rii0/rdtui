package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/m4rii0/rdtui/internal/app"
	"github.com/m4rii0/rdtui/pkg/models"
)

func TestActivityStrip(t *testing.T) {
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	m.mode, m.width, m.height = modeMain, 120, 30
	if !strings.Contains(ansi.Strip(renderView(m)), "No active download") {
		t.Fatal("missing idle strip")
	}
	d := models.ManagedDownload{GID: "one", Filename: "film.mkv", URL: "https://SECRET", Status: models.ManagedDownloadStatusActive, TotalLength: 100, CompletedLength: 63, DownloadSpeed: 1024}
	m.download = new(d)
	m.downloadRef = app.DownloadRef{Generation: 1, GID: "one"}
	for _, mode := range []mode{modeMain, modeSearch, modeDetail, modeDownload, modeBulkDownload} {
		m.mode = mode
		v := ansi.Strip(renderView(m))
		if !strings.Contains(v, "63.0%") || strings.Contains(v, "SECRET") {
			t.Fatalf("activity missing/leaked in %s: %s", mode, v)
		}
		if mode == modeSearch {
			if strings.Contains(v, "a activity") {
				t.Fatal("search advertises an inactive activity shortcut")
			}
		} else if !strings.Contains(v, "a activity") {
			t.Fatalf("missing letter shortcut in %s", mode)
		}
	}
	m.mode = modeMain
	m.bulk = &bulkDownloadState{QueueID: 1, Snapshot: app.QueueSnapshot{ID: 1, CurrentIndex: 0, Items: []app.QueueItemSnapshot{{Item: app.QueueItem{Target: models.DownloadTarget{Label: "new.mkv"}}, Status: app.QueueItemResolving}}}}
	v := ansi.Strip(renderView(m))
	if !strings.Contains(v, "resolving") || strings.Contains(v, "film.mkv") {
		t.Fatalf("queue shows stale transfer: %s", v)
	}
	m.bulk.Snapshot.Items[0].Status = app.QueueItemAwaitingOverwrite
	if !strings.Contains(ansi.Strip(renderView(m)), "overwrite") {
		t.Fatal("missing overwrite state")
	}
	m.bulk.Snapshot.Finished = true
	m.bulk.Snapshot.Download = &app.DownloadSnapshot{Ref: m.downloadRef, Download: d}
	if !strings.Contains(ansi.Strip(renderView(m)), "Queue finished") {
		t.Fatal("terminal queue not shown")
	}
	_, _ = m.admission.begin(m.runtime.Context())
	if view := ansi.Strip(renderView(m)); !strings.Contains(view, "Starting download") || strings.Contains(view, "Queue finished") {
		t.Fatalf("finished queue hid standalone admission: %s", view)
	}
	m.admission.invalidate()
	m.downloadRef.Generation = 2
	m.download.Filename = "newer.mkv"
	if !strings.Contains(ansi.Strip(renderView(m)), "newer.mkv") {
		t.Fatal("new standalone hidden by old queue")
	}
	m.bulk = nil
	for _, status := range []models.ManagedDownloadStatus{models.ManagedDownloadStatusWaiting, models.ManagedDownloadStatusComplete, models.ManagedDownloadStatusError, models.ManagedDownloadStatusRemoved} {
		m.download.Status = status
		if !strings.Contains(ansi.Strip(renderActivity(m, 120)), string(status)) {
			t.Fatalf("missing standalone %s", status)
		}
	}
	m.bulk = &bulkDownloadState{Starting: true}
	if !strings.Contains(ansi.Strip(renderActivity(m, 120)), "Queue starting") {
		t.Fatal("missing starting state")
	}
}

func TestDetailViewKeepsActivityWhenContentIsClipped(t *testing.T) {
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	m.mode, m.width, m.height = modeDetail, 120, 16
	m.detail = &models.TorrentInfo{
		Filename: "example.torrent",
		Files:    []models.TorrentFile{{Path: "hidden-by-viewport.mkv"}},
	}

	view := ansi.Strip(renderView(m))
	for _, want := range []string{"Torrent Details", "...", "No active download", "a activity"} {
		if !strings.Contains(view, want) {
			t.Errorf("clipped detail missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "hidden-by-viewport.mkv") {
		t.Fatalf("clipped file was displayed:\n%s", view)
	}
}

func TestActivityNavigation(t *testing.T) {
	for _, base := range []mode{modeMain, modeDetail} {
		m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
		m.mode, m.returnMode = base, modeMain
		m.download = &models.ManagedDownload{Filename: "file", Status: models.ManagedDownloadStatusActive}
		m.searchInput.SetValue("query")
		next, cmd := m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
		m = next.(Model)
		if m.mode != modeDownload || cmd != nil {
			t.Fatal("a must navigate without starting/resolving")
		}
		next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		m = next.(Model)
		if m.mode != base || m.returnMode != modeMain || m.searchInput.Value() != "query" {
			t.Fatalf("return context lost: %s", m.mode)
		}
	}
	for _, base := range []mode{modeDelete, modeSort, modeQuitConfirm} {
		m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
		m.mode = base
		m.download = &models.ManagedDownload{}
		next, cmd := m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
		if next.(Model).mode != base || cmd != nil {
			t.Fatal("a escaped a modal")
		}
	}
}

func TestActivityOpensStandaloneAdmissionBeforeSnapshot(t *testing.T) {
	for _, previousQueue := range []bool{false, true} {
		m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
		m.mode = modeDetail
		if previousQueue {
			m.bulk = &bulkDownloadState{QueueID: 1, Snapshot: app.QueueSnapshot{ID: 1, Finished: true}}
		}
		_, _ = m.admission.begin(m.runtime.Context())
		m, cmd := uxRune(m, 'a')
		if m.mode != modeDownload || cmd != nil {
			t.Fatalf("activity during admission (previous queue %t) opened %s", previousQueue, m.mode)
		}
		if view := ansi.Strip(renderView(m)); !strings.Contains(view, "Starting download") {
			t.Fatalf("admission is not visible: %s", view)
		}
		m, _ = uxPress(m, tea.KeyPressMsg{Code: tea.KeyEscape})
		if m.mode != modeDetail {
			t.Fatalf("escape from admission returned to %s instead of detail", m.mode)
		}
	}
}

func TestActivityReportsQueueStopAlongsideCompletedItems(t *testing.T) {
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	m.mode, m.width, m.height = modeMain, 100, 20
	m.bulk = &bulkDownloadState{QueueID: 1}
	snapshot := app.QueueSnapshot{ID: 1, CurrentIndex: 0, Finished: true, StopErr: errors.New("download backend terminated"),
		Items: []app.QueueItemSnapshot{{Outcome: &app.ItemOutcome{Kind: app.OutcomeSuccess}}}}
	updated, _ := m.Update(bulkSnapshotMsg{queueID: 1, request: requestID{m.queuePoll.Generation}, snapshot: snapshot})
	m = updated.(Model)
	for _, mode := range []mode{modeMain, modeBulkDownload} {
		m.mode = mode
		view := ansi.Strip(renderView(m))
		for _, want := range []string{"Queue stopped", "1 complete", "download backend terminated"} {
			if !strings.Contains(view, want) {
				t.Fatalf("%s does not report %q: %s", mode, want, view)
			}
		}
	}
}

func TestActivityInterruptionYieldsToConfirmationUntilItExpires(t *testing.T) {
	for _, screen := range []mode{modeMain, modeDetail} {
		m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
		m.mode, m.width, m.height = screen, 100, 24
		m.detail = &models.TorrentInfo{Filename: "example.torrent"}
		m.bulk = &bulkDownloadState{QueueID: 1, Snapshot: app.QueueSnapshot{
			ID: 1, Finished: true, StopErr: errors.New("download backend terminated"),
		}}
		m.returnMode = screen
		updated, _ := m.Update(selectFilesMsg{})
		m = updated.(Model)
		view := ansi.Strip(renderView(m))
		if !strings.Contains(view, "Updated torrent file selection") || strings.Contains(view, "download backend terminated") {
			t.Fatalf("%s: interruption hid newer confirmation:\n%s", screen, view)
		}
		updated, _ = m.Update(m.flash.id)
		if view := ansi.Strip(renderView(updated.(Model))); !strings.Contains(view, "download backend terminated") {
			t.Fatalf("%s: interruption did not return after timeout:\n%s", screen, view)
		}
	}
}

func TestActivityFooterPriority(t *testing.T) {
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	m.mode = modeMain
	footer := ansi.Strip(activityFooter(m, 36))
	if strings.Count(footer, "a activity") != 1 || !strings.Contains(footer, "? help") || !strings.Contains(footer, "move") {
		t.Fatalf("essential hints crowded out: %q", footer)
	}
}

func TestActivityShortcutPreservesTextInput(t *testing.T) {
	for _, base := range []mode{modeSearch, modeTokenInput, modeMagnetInput, modeURLInput} {
		m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
		m.mode = base
		m.download = &models.ManagedDownload{Filename: "file", Status: models.ManagedDownloadStatusActive}
		if base == modeSearch {
			m.searchInput.Focus()
		} else {
			m.input.Focus()
		}
		m, _ = uxRune(m, 'a')
		if m.mode != base {
			t.Fatalf("activity shortcut intercepted input in %s", base)
		}
		text := m.input.Value()
		if base == modeSearch {
			text = m.searchInput.Value()
		}
		if text != "a" {
			t.Fatalf("%s input=%q, want a", base, text)
		}
	}
}

func TestActivityShortcutRespectsHelp(t *testing.T) {
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	m.mode = modeMain
	m.download = &models.ManagedDownload{Status: models.ManagedDownloadStatusActive}
	m.helpVisible = true
	m, cmd := uxRune(m, 'a')
	if m.mode != modeMain || !m.helpVisible || cmd != nil {
		t.Fatal("activity escaped help overlay")
	}
}

func TestActivityBackgroundObservation(t *testing.T) {
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	m.mode = modeMain
	m.download = &models.ManagedDownload{GID: "one", Filename: "file", Status: models.ManagedDownloadStatusActive}
	m.downloadRef = app.DownloadRef{Generation: 1, GID: "one"}
	m.schedule = func(_ time.Duration, msg tea.Msg) tea.Cmd { return func() tea.Msg { return msg } }
	next, cmd := m.Update(downloadTickMsg{downloadRequestID{requestID{m.downloadPoll.Generation}, m.downloadRef}})
	m = next.(Model)
	if cmd == nil || !m.downloadPoll.InFlight {
		t.Fatal("background polling stopped outside download screen")
	}
	_, duplicate := m.Update(downloadTickMsg{downloadRequestID{requestID{m.downloadPoll.Generation}, m.downloadRef}})
	if duplicate != nil {
		t.Fatal("overlapping background poll")
	}
	// Do not execute external I/O: deliver the boundary result deterministically.
	next, _ = m.Update(currentDownloadResult(m, *m.download, errors.New("temporary")))
	m = next.(Model)
	if m.download.Filename != "file" {
		t.Fatal("transient error discarded snapshot")
	}
	if !strings.Contains(ansi.Strip(renderActivity(m, 120)), "retrying") {
		t.Fatal("stale snapshot indistinguishable from current progress")
	}
	d := *m.download
	d.TotalLength = 100
	d.CompletedLength = 42
	next, _ = m.Update(currentDownloadResult(m, d, nil))
	m = next.(Model)
	if m.download.CompletedLength != 42 {
		t.Fatal("background progress not updated")
	}
}
