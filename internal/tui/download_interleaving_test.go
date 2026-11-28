package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/m4rii0/rdtui/internal/app"
	"github.com/m4rii0/rdtui/internal/auth"
	"github.com/m4rii0/rdtui/pkg/models"
)

func TestStartingQueueOwnsDownloadUntilFirstSnapshot(t *testing.T) {
	torrent := models.Torrent{ID: "A", Status: "downloaded", Links: []string{"single"}}
	queue := &queueServiceSpy{snapshot: app.QueueSnapshot{
		ID: 7, CurrentIndex: 0, AwaitingOverwrite: true, ExistingPath: "/dir/first",
		Items: []app.QueueItemSnapshot{{Item: app.QueueItem{TorrentID: "queued"}, Status: app.QueueItemAwaitingOverwrite}},
	}}
	m := NewModel(Dependencies{Runtime: newTestRuntime(t), Bulk: queue, PrepareDownload: func(context.Context, models.DownloadTarget) (app.PreparedDownload, error) {
		t.Fatal("starting queue allowed competing standalone preparation")
		return app.PreparedDownload{}, nil
	}})
	m.mode, m.torrents, m.detail = modeBulkConfirm, []models.Torrent{torrent}, &models.TorrentInfo{Torrent: torrent}
	m.bulk = newBulkDownloadState([]models.Torrent{{ID: "queued"}})
	m.bulk.Items = []bulkQueueItem{{TorrentID: "queued", Target: models.DownloadTarget{Link: "first"}}}
	m, start := uxPress(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	m, _ = uxPress(m, tea.KeyPressMsg{Code: tea.KeyEscape})
	m, competing := uxRune(m, 'd')
	if competing != nil || m.mode != modeBulkDownload || !m.bulk.Starting {
		t.Fatal("download shortcut opened a competing admission")
	}
	started, poll := m.Update(start())
	shown, _ := started.Update(poll())
	m = shown.(Model)
	if m.mode != modeOverwrite || m.pendingDownload.Path != "/dir/first" || m.pendingDownload.ResumeMode != modeBulkDownload {
		t.Fatal("queue did not own the displayed decision and its return screen")
	}
	m, answer := uxPress(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	answer()
	m, _ = updateQueue(m, queue.snapshot)
	if m.mode != modeBulkDownload || m.pendingDownload != nil || queue.startCalls != 1 || queue.decisionCalls != 1 || queue.decision != (app.QueueDecision{QueueID: 7, ItemIndex: 0, Overwrite: true}) {
		t.Fatalf("admission/decision mismatch: starts=%d decision=%+v mode=%s", queue.startCalls, queue.decision, m.mode)
	}
}

func TestLaterQueueItemCannotReplaceVisibleOverwrite(t *testing.T) {
	m, queue := observedQueue(t)
	s := queue.snapshot
	s.AwaitingOverwrite, s.ExistingPath = true, "/dir/first"
	m, _ = updateQueue(m, s)
	s.CurrentIndex, s.ExistingPath = 1, "/dir/second"
	m, _ = updateQueue(m, s)
	if m.mode != modeOverwrite || m.pendingDownload.Path != "/dir/first" || m.pendingDownload.Queue.ItemIndex != 0 {
		t.Fatal("next item replaced the visible decision")
	}
	m, stale := uxPress(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if stale != nil || m.mode != modeBulkDownload || queue.decision.QueueID != 0 {
		t.Fatal("answer to first item authorized second item")
	}
	m, _ = updateQueue(m, s)
	if m.pendingDownload.Path != "/dir/second" || m.pendingDownload.Queue.ItemIndex != 1 {
		t.Fatal("new decision was never presented")
	}
	m, answer := uxRune(m, 'y')
	answer()
	if m.mode != modeBulkDownload || queue.decision != (app.QueueDecision{QueueID: 7, ItemIndex: 1, Overwrite: true}) {
		t.Fatal("second answer did not retain its item and navigation")
	}
}

func TestQueueCannotTakeOverStandaloneOverwrite(t *testing.T) {
	m, queue := observedQueue(t)
	m.mode = modeOverwrite
	m.pendingDownload = &pendingDownloadState{TorrentID: "standalone", Path: "/dir/standalone", ResumeMode: modeDetail,
		Request: requestID{m.setup.Generation}}
	s := queue.snapshot
	s.AwaitingOverwrite, s.ExistingPath = true, "/dir/queued"
	m, _ = updateQueue(m, s)
	if m.mode != modeOverwrite || m.pendingDownload.Path != "/dir/standalone" || m.pendingDownload.Queue != nil {
		t.Fatal("incoming queue prompt replaced the standalone destination")
	}
	m, stale := uxRune(m, 'y')
	if stale != nil || queue.decision.QueueID != 0 || m.mode != modeDetail {
		t.Fatal("standalone answer authorized a queue write or lost the return screen")
	}
	m, _ = updateQueue(m, s)
	if m.mode != modeOverwrite || m.pendingDownload.Path != "/dir/queued" || m.pendingDownload.ResumeMode != modeDetail {
		t.Fatal("deferred queue decision lost its destination or return mode")
	}
	m, answer := uxRune(m, 'n')
	answer()
	if m.mode != modeDetail || queue.decision != (app.QueueDecision{QueueID: 7, ItemIndex: 0}) {
		t.Fatal("queue skip lost identity or replaced the return screen")
	}
}

type blockedAdmission struct {
	downloadOnlyFake
	entered chan context.Context
	release chan struct{}
	starts  int
}

func (s *blockedAdmission) StartPrepared(ctx context.Context, p app.PreparedDownload, overwrite bool) (app.DownloadStart, error) {
	s.starts++
	s.entered <- ctx
	select {
	case <-s.release:
	case <-ctx.Done():
		return app.DownloadStart{}, ctx.Err()
	}
	return s.downloadOnlyFake.StartPrepared(ctx, p, overwrite)
}

func TestAdmissionSurvivesOpeningIndependentPicker(t *testing.T) {
	s := &blockedAdmission{downloadOnlyFake: downloadOnlyFake{ref: app.DownloadRef{Generation: 2, GID: "transfer"}},
		entered: make(chan context.Context, 1), release: make(chan struct{})}
	defer close(s.release)
	m := NewModel(Dependencies{Downloads: s, Runtime: newTestRuntime(t), PrepareDownload: func(_ context.Context, target models.DownloadTarget) (app.PreparedDownload, error) {
		return app.PreparedDownload{URL: target.Link, Filename: "chosen", Path: "/dir/chosen"}, nil
	}})
	torrent := models.Torrent{ID: "A", Status: "downloaded", Links: []string{"chosen", "other"}}
	m.mode, m.torrents, m.detail = modeMain, []models.Torrent{torrent}, &models.TorrentInfo{Torrent: torrent}
	m, _ = uxRune(m, 'd')
	m, resolve := uxPress(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	prepared, start := m.Update(resolve())
	m = prepared.(Model)
	done := make(chan tea.Msg, 1)
	go func() { done <- start() }()
	ctx := <-s.entered
	m, duplicate := uxRune(m, 'd')
	if duplicate != nil || !m.admission.InFlight || m.mode != modeMain {
		t.Fatal("allowed a duplicate download during admission")
	}
	m, _ = uxRune(m, 'y')
	if m.mode != modeChooseTarget || m.targets.Action != handoffCopy || ctx.Err() != nil {
		t.Fatal("copy picker canceled standalone admission")
	}
	s.release <- struct{}{}
	msg := <-done
	updated, poll := m.Update(msg)
	m = updated.(Model)
	if m.admission.InFlight || poll == nil || m.mode != modeChooseTarget || m.downloadRef != s.ref || m.downloadTorrentID != "A" {
		t.Fatal("admission reply lost its source, poll, or foreground picker")
	}
	updated, _ = m.Update(poll())
	m = updated.(Model)
	if !m.download.IsComplete() || m.mode != modeChooseTarget || s.starts != 1 || s.overwrite || s.prepared.URL != "chosen" {
		t.Fatal("completion or exact admission request was lost")
	}
	if _, cmd := m.Update(msg); cmd != nil {
		t.Fatal("duplicate admission result started a second observation")
	}
}

func TestAdmissionCompletesDuringReauthentication(t *testing.T) {
	s := &downloadOnlyFake{ref: app.DownloadRef{Generation: 2, GID: "admitted"}}
	m := NewModel(Dependencies{Downloads: s, Runtime: newTestRuntime(t), Torrents: &bulkFileSelectionTestService{}})
	m.mode = modeDetail
	prepared := app.PreparedDownload{URL: "fileA", Filename: "fileA", Path: "/dir/fileA"}
	starting, start := m.Update(resolvedDownloadMsg{prepared: prepared, torrentID: "A"})
	login, _ := starting.Update(torrentsMsg{err: auth.ErrNoValidCredentials})
	held, poll := login.Update(start())
	m = held.(Model)
	if m.mode != modeAuthChoice || poll != nil || m.downloadRef != s.ref || m.downloadTorrentID != "A" {
		t.Fatal("admission displaced login or lost the retained transfer")
	}
	m = applySessionRefresh(t, m, authMsg{session: &models.AuthSession{}})
	if !m.download.IsComplete() || m.downloadRef != s.ref || m.downloadTorrentID != "A" {
		t.Fatal("recovery did not observe the transfer admitted during login")
	}
}

func TestAdmissionFailureDoesNotReplaceReauthenticationFeedback(t *testing.T) {
	s := &downloadOnlyFake{startErr: errors.New("backend unavailable")}
	m := NewModel(Dependencies{Downloads: s, Runtime: newTestRuntime(t), Torrents: &bulkFileSelectionTestService{}})
	m.mode, m.width, m.height = modeDetail, 120, 30
	starting, start := m.Update(resolvedDownloadMsg{torrentID: "A", prepared: app.PreparedDownload{Filename: "A"}})
	login, _ := starting.Update(torrentsMsg{err: auth.ErrNoValidCredentials})
	m = login.(Model)
	m, _ = uxRune(m, 't')
	m, _ = uxRune(m, 'x')
	m, _ = uxPress(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	mode, status, feedback := m.mode, m.status, m.errText
	held, cmd := m.Update(start())
	m = held.(Model)
	if cmd != nil || m.admission.InFlight || m.mode != mode || !m.loading || !m.auth.InFlight || m.status != status || m.errText != feedback || m.input.Value() != "x" {
		t.Fatal("download failure interrupted replacement login")
	}
	updated, _ := m.Update(authMsg{session: &models.AuthSession{User: models.User{Username: "replacement"}}})
	if view := renderView(updated.(Model)); !strings.Contains(view, "Download start failed: backend unavailable") {
		t.Fatalf("download failure lost after login: %s", view)
	}
}

func TestFileSelectionCancelPreservesIndependentOverwrite(t *testing.T) {
	s := &downloadOnlyFake{ref: app.DownloadRef{Generation: 1, GID: "A"}}
	p := app.PreparedDownload{URL: "fileA", Filename: "fileA", Path: "/dir/fileA", Exists: true}
	a := models.Torrent{ID: "A", Status: "downloaded", Links: []string{"fileA"}}
	b := models.Torrent{ID: "B", Status: "waiting_files_selection"}
	services := &bulkFileSelectionTestService{details: map[string]models.TorrentInfo{"B": {Torrent: b, Files: []models.TorrentFile{{ID: 1}}}}}
	m := NewModel(Dependencies{Runtime: newTestRuntime(t), Downloads: s, Torrents: services, PrepareDownload: func(context.Context, models.DownloadTarget) (app.PreparedDownload, error) {
		return p, nil
	}})
	m.mode, m.torrents, m.detail = modeMain, []models.Torrent{a, b}, &models.TorrentInfo{Torrent: a}
	m, prepare := uxRune(m, 'd')
	m, detail := uxRune(m, 'j')
	gotDetail, _ := m.Update(detail())
	m, _ = uxRune(gotDetail.(Model), 's')
	held, _ := m.Update(prepare())
	m = held.(Model)
	if m.mode != modeSelectFiles || m.pendingDownload == nil {
		t.Fatal("file selector did not retain input while preparation finished")
	}
	m, _ = uxPress(m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.mode != modeOverwrite || m.pendingDownload.Path != p.Path || m.pendingDownload.ResumeMode != modeMain {
		t.Fatal("canceling B's selector discarded A's preparation")
	}
	m, start := uxRune(m, 'y')
	started, _ := m.Update(start())
	if started.(Model).downloadTorrentID != "A" || s.prepared != p || !s.overwrite || len(services.selected) != 0 {
		t.Fatal("confirmation mutated B or did not start exactly the displayed download")
	}
}

func TestCopyCompletionPreservesQuitAnswer(t *testing.T) {
	for _, answer := range []rune{'n', 'y'} {
		t.Run(string(answer), func(t *testing.T) {
			m := NewModel(Dependencies{Runtime: newTestRuntime(t), Batches: testBatches(&batchCopyTestService{available: true})})
			torrent := models.Torrent{ID: "A", Status: "downloaded", Links: []string{"good"}}
			m.mode, m.torrents, m.detail = modeMain, []models.Torrent{torrent}, &models.TorrentInfo{Torrent: torrent}
			m, copyLink := uxRune(m, 'y')
			m, _ = uxRune(m, 'q')
			updated, _ := m.Update(copyLink())
			m = updated.(Model)
			if m.mode != modeQuitConfirm || !strings.Contains(renderView(m), "Quit") {
				t.Fatal("copy result stole quit confirmation")
			}
			m, cmd := uxRune(m, answer)
			if answer == 'y' {
				if cmd == nil || m.runtime.Context().Err() == nil {
					t.Fatal("y did not confirm quit")
				}
			} else if cmd != nil || m.mode != modeShowURL || m.showURL != "url" || m.runtime.Context().Err() != nil {
				t.Fatal("canceling quit did not return to completed copy")
			}
		})
	}
}

func TestAdmissionCannotReplaceCopyDialogSavedUnderQuit(t *testing.T) {
	s := &downloadOnlyFake{ref: app.DownloadRef{Generation: 1, GID: "admitted"}}
	m := NewModel(Dependencies{Downloads: s, Runtime: newTestRuntime(t), Batches: testBatches(&batchCopyTestService{})})
	torrent := models.Torrent{ID: "A", Status: "downloaded", Links: []string{"good"}}
	m.mode, m.torrents, m.detail = modeMain, []models.Torrent{torrent}, &models.TorrentInfo{Torrent: torrent}
	starting, start := m.Update(resolvedDownloadMsg{torrentID: "A", prepared: app.PreparedDownload{Filename: "A"}})
	m, copyLink := uxRune(starting.(Model), 'y')
	m, _ = uxRune(m, 'q')
	copied, _ := m.Update(copyLink())
	updated, poll := copied.Update(start())
	m = updated.(Model)
	if m.mode != modeQuitConfirm || m.downloadRef != s.ref || poll == nil {
		t.Fatal("admission displaced quit or stopped observing the download")
	}
	m, _ = uxRune(m, 'n')
	if m.mode != modeShowURL || !strings.Contains(renderView(m), "Direct URL") || m.showURL != "url" {
		t.Fatal("canceling quit lost the uncopied URL dialog")
	}
}
