package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/m4rii0/rdtui/internal/app"
	"github.com/m4rii0/rdtui/internal/download"
	"github.com/m4rii0/rdtui/pkg/models"
)

// This fake deliberately has no authentication, configuration, or desktop API.
type downloadOnlyFake struct {
	prepared  app.PreparedDownload
	overwrite bool
	ref       app.DownloadRef
	current   app.DownloadSnapshot
	startErr  error
}

var _ DownloadService = (*downloadOnlyFake)(nil)

func (f *downloadOnlyFake) StartPrepared(_ context.Context, p app.PreparedDownload, overwrite bool) (app.DownloadStart, error) {
	f.prepared, f.overwrite = p, overwrite
	if f.startErr != nil {
		return app.DownloadStart{}, f.startErr
	}
	if f.current.Ref == f.ref && !f.current.Download.IsTerminal() {
		return app.DownloadStart{Snapshot: f.current, Reused: true}, nil
	}
	f.current = app.DownloadSnapshot{Ref: f.ref, Download: models.ManagedDownload{GID: f.ref.GID, Filename: p.Filename, Status: models.ManagedDownloadStatusActive}}
	return app.DownloadStart{Snapshot: f.current}, nil
}
func (f *downloadOnlyFake) Status(_ context.Context, ref app.DownloadRef) (app.DownloadSnapshot, error) {
	if ref != f.ref {
		return app.DownloadSnapshot{}, errors.New("wrong reference")
	}
	f.current.Download.Status = models.ManagedDownloadStatusComplete
	return f.current, nil
}
func (f *downloadOnlyFake) Current() (app.DownloadSnapshot, bool) {
	return f.current, f.current.Ref != (app.DownloadRef{})
}

type deleteRecorder struct {
	bulkFileSelectionTestService
	deleted string
}

func (s *deleteRecorder) DeleteTorrent(_ context.Context, id string) error {
	s.deleted = id
	return nil
}

func TestReopenedTransferDeletesItsAdmittedSource(t *testing.T) {
	downloads := &downloadOnlyFake{ref: app.DownloadRef{Generation: 1, GID: "active"}}
	torrents := &deleteRecorder{}
	m := NewModel(Dependencies{Downloads: downloads, Torrents: torrents, Runtime: newTestRuntime(t),
		PrepareDownload: func(_ context.Context, target models.DownloadTarget) (app.PreparedDownload, error) {
			return app.PreparedDownload{URL: target.Link, Filename: target.Link, Path: "/chosen/" + target.Link}, nil
		}})
	for _, source := range []string{"A", "B"} {
		m.mode = modeDetail
		m.detail = &models.TorrentInfo{
			Torrent: models.Torrent{ID: source, Status: "downloaded", Links: []string{source}},
		}
		next, resolve := uxRune(m, 'd')
		prepared, start := next.Update(resolve())
		started, poll := prepared.Update(start())
		m = started.(Model)
		if m.mode != modeDownload || downloads.overwrite || downloads.prepared.Path != "/chosen/"+source || m.download.Filename != "A" {
			t.Fatal("download request did not reopen the admitted transfer")
		}
		if source == "B" {
			completed, _ := m.Update(poll())
			m = completed.(Model)
		}
	}
	m, _ = uxRune(m, 'x')
	if m.mode != modeDelete {
		t.Fatal("missing delete confirmation for known transfer")
	}
	_, cmd := uxPress(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	cmd()
	if torrents.deleted != "A" {
		t.Fatalf("deleted torrent %q, want A", torrents.deleted)
	}
}

func TestEarlierDeleteReplyRetainsNewTransferSource(t *testing.T) {
	first := app.DownloadRef{Generation: 1, GID: "old"}
	second := app.DownloadRef{Generation: 2, GID: "new"}
	downloads := &downloadOnlyFake{ref: second}
	torrents := &deleteRecorder{}
	m := NewModel(Dependencies{Downloads: downloads, Torrents: torrents, Runtime: newTestRuntime(t)})
	m.mode = modeMain
	m.showTransfer(first, models.ManagedDownload{GID: first.GID, Status: models.ManagedDownloadStatusComplete})
	m.downloadTorrentID = "A"
	m, _ = uxRune(m, 'a')
	m, _ = uxRune(m, 'x')
	m, deleteA := uxPress(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if deleteA == nil {
		t.Fatal("missing delete command for A")
	}
	reply := deleteA()
	// Leave the delete dialog before the reply is delivered. Activity targets
	// the new admission once B starts, not the now-hidden transfer A.
	m, _ = uxPress(m, tea.KeyPressMsg{Code: tea.KeyEscape})
	m, _ = uxPress(m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.mode != modeMain {
		t.Fatalf("could not return to the list while A's delete reply was pending: %v", m.mode)
	}
	starting, start := m.Update(resolvedDownloadMsg{torrentID: "B", prepared: app.PreparedDownload{Filename: "new"}})
	started, poll := starting.Update(start())
	completed, _ := started.Update(poll())
	updated, _ := completed.Update(reply)
	m = updated.(Model)
	if torrents.deleted != "A" || m.downloadRef != second || m.downloadTorrentID != "B" {
		t.Fatalf("A's delete reply changed B: deleted=%q ref=%+v source=%q", torrents.deleted, m.downloadRef, m.downloadTorrentID)
	}
	m, _ = uxRune(m, 'a')
	m, _ = uxRune(m, 'x')
	if m.mode != modeDelete || len(m.deleteIDs) != 1 || m.deleteIDs[0] != "B" {
		t.Fatal("B no longer offers deletion of its own source")
	}
}

func TestUnknownReusedReferenceInvalidatesDelete(t *testing.T) {
	torrents := &deleteRecorder{}
	m := NewModel(Dependencies{Torrents: torrents, Runtime: newTestRuntime(t)})
	m.mode = modeDetail
	ref := app.DownloadRef{Generation: 1, GID: "same"}
	complete := models.ManagedDownloadStart{Download: models.ManagedDownload{GID: ref.GID, Status: models.ManagedDownloadStatusComplete}}
	admitted, _ := m.Update(managedDownloadMsg{ref: ref, torrentID: "A", result: complete})
	m, _ = uxRune(admitted.(Model), 'x')
	if m.mode != modeDelete {
		t.Fatal("missing original delete confirmation")
	}
	ref.Generation++
	complete.Reused = true
	m.showTransfer(ref, complete.Download)
	m, cmd := uxPress(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd != nil || torrents.deleted != "" {
		t.Fatal("expired confirmation can still delete")
	}
	reopened, _ := m.Update(managedDownloadMsg{ref: ref, torrentID: "B", result: complete})
	m, cmd = uxRune(reopened.(Model), 'x')
	if m.mode == modeDelete || cmd != nil || m.canDeleteManagedDownloadTorrent() {
		t.Fatal("unknown transfer inherited a torrent source")
	}
}

func TestStandaloneOverwriteWaitsForDialogAnswer(t *testing.T) {
	for _, dialog := range []mode{modeSort, modeQuitConfirm} {
		t.Run(string(dialog), func(t *testing.T) {
			testStandaloneOverwriteAfterDialog(t, dialog)
		})
	}
}

func testStandaloneOverwriteAfterDialog(t *testing.T, dialog mode) {
	t.Helper()
	downloads := &downloadOnlyFake{ref: app.DownloadRef{Generation: 1, GID: "download"}}
	p := app.PreparedDownload{URL: "resolved", Path: "/chosen/movie", Filename: "movie", Exists: true}
	m := NewModel(Dependencies{Runtime: newTestRuntime(t), Downloads: downloads,
		PrepareDownload: func(context.Context, models.DownloadTarget) (app.PreparedDownload, error) { return p, nil }})
	m.torrents = []models.Torrent{{ID: "A", Status: "downloaded"}}
	m.detail = &models.TorrentInfo{
		Torrent: models.Torrent{ID: "A", Status: "downloaded", Links: []string{"link"}},
	}
	m.mode = modeMain
	m, prepare := uxRune(m, 'd')
	if dialog == modeSort {
		m, _ = uxRune(m, 'o')
		m, _ = uxRune(m, 'k')
	} else {
		m, _ = uxRune(m, 'q')
	}
	want := sortChoices[m.sortCursor].column
	updated, cmd := m.Update(prepare())
	m = updated.(Model)
	if cmd != nil || m.mode != dialog {
		t.Fatal("preparation displaced dialog")
	}
	m, cmd = uxPress(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if dialog == modeSort && m.sortColumn != want {
		t.Fatal("Enter did not apply sort")
	}
	if m.mode != modeOverwrite || cmd != nil || downloads.prepared != (app.PreparedDownload{}) {
		t.Fatal("dialog answer did not reveal a separate overwrite prompt")
	}
	_, cmd = uxPress(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	cmd()
	if !downloads.overwrite || downloads.prepared != p {
		t.Fatal("overwrite confirmation did not submit displayed destination")
	}
}

// Missing download routing, bypassing preparation, or requiring a broad service
// breaks this complete prepare -> confirm -> start -> observe UI interaction.
func TestDownloadFeatureNeedsOnlyDownloadDependencies(t *testing.T) {
	f := &downloadOnlyFake{ref: app.DownloadRef{Generation: 1, GID: "download"}}
	m := NewModel(Dependencies{Downloads: f, Runtime: newTestRuntime(t), PrepareDownload: func(ctx context.Context, target models.DownloadTarget) (app.PreparedDownload, error) {
		if ctx.Err() != nil || target.Link != "link" {
			t.Fatal("wrong preparation input")
		}
		return app.PreparedDownload{URL: "resolved", Filename: "safe.mkv", Path: "/chosen/safe.mkv", Exists: true, ExistingBytes: 8, RemoteBytes: 100}, nil
	}})
	m.mode, m.returnMode = modeDetail, modeDetail
	cmd := m.resolveDownload("source", models.DownloadTarget{Link: "link"})
	updated, cmd := m.Update(cmd())
	m = updated.(Model)
	if cmd != nil || m.mode != modeOverwrite || m.pendingDownload.Path != "/chosen/safe.mkv" || m.pendingDownload.ExistingBytes != 8 || m.pendingDownload.RemoteBytes != 100 {
		t.Fatalf("preparation not presented: %+v", m.pendingDownload)
	}
	updated, cmd = m.handlePopupConfirm()
	m = updated.(Model)
	updated, cmd = m.Update(cmd())
	m = updated.(Model)
	if !f.overwrite || f.prepared.URL != "resolved" || f.prepared.Path != "/chosen/safe.mkv" || m.mode != modeDownload || !strings.Contains(renderView(m), "safe.mkv") || cmd == nil {
		t.Fatal("download was not started/presented")
	}
	updated, cmd = m.Update(cmd())
	m = updated.(Model)
	if !m.download.IsComplete() || cmd != nil || m.status != "Download complete" {
		t.Fatal("terminal observation was not routed")
	}
}

func TestManagedDownloadMsgEntersDownloadMode(t *testing.T) {
	m := Model{runtime: newTestRuntime(t), mode: modeDetail, returnMode: modeDetail}

	updated, cmd := m.Update(managedDownloadMsg{result: models.ManagedDownloadStart{Download: models.ManagedDownload{GID: "gid-1", Filename: "movie.mkv", Status: models.ManagedDownloadStatusActive}}})
	m = updated.(Model)
	if m.mode != modeDownload {
		t.Fatalf("mode = %q, want modeDownload", m.mode)
	}
	if m.download == nil || m.download.Filename != "movie.mkv" {
		t.Fatalf("download = %+v", m.download)
	}
	if cmd == nil {
		t.Fatal("expected polling command after entering download mode")
	}
}

func TestManagedDownloadStatusMsgMarksCompletion(t *testing.T) {
	m := Model{runtime: newTestRuntime(t), mode: modeDownload, download: &models.ManagedDownload{GID: "gid-1", Filename: "movie.mkv", Status: models.ManagedDownloadStatusActive}}

	updated, _ := m.Update(currentDownloadResult(m, models.ManagedDownload{GID: "gid-1", Filename: "movie.mkv", Status: models.ManagedDownloadStatusComplete}, nil))
	m = updated.(Model)
	if m.download == nil || !m.download.IsComplete() {
		t.Fatalf("download = %+v", m.download)
	}
	if m.status != "Download complete" {
		t.Fatalf("status = %q", m.status)
	}
}

func TestPublishedDownloadStaysCompleteWhenBackendIsLost(t *testing.T) {
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	m.mode, m.width, m.height = modeDownload, 100, 20
	m.showTransfer(app.DownloadRef{Generation: 1, GID: "file"}, models.ManagedDownload{
		Filename: "file.zip", Status: models.ManagedDownloadStatusActive,
	})
	complete := *m.download
	complete.Status = models.ManagedDownloadStatusComplete
	updated, poll := m.Update(currentDownloadResult(m, complete, download.ErrBackendLost))
	m = updated.(Model)
	view := renderView(m)
	if poll != nil || !m.download.IsComplete() || m.status != "Download complete" ||
		!strings.Contains(view, "download backend terminated") || strings.Contains(view, "Managed download failed") {
		t.Fatalf("completion and backend outage were not reported independently: %s", view)
	}
}

func TestNewDownloadReturnsToScreenItOpenedFrom(t *testing.T) {
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	m.mode, m.returnMode = modeDetail, modeDetail
	_, request := m.admission.begin(m.runtime.Context())
	m, _ = uxPress(m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.mode != modeMain {
		t.Fatalf("fixture did not leave detail: %s", m.mode)
	}
	next, _ := m.Update(featureResultMsg{feature: admissionFeature, request: request, msg: managedDownloadMsg{
		ref: app.DownloadRef{Generation: 1, GID: "file"},
		result: models.ManagedDownloadStart{Download: models.ManagedDownload{
			Filename: "file.zip", Status: models.ManagedDownloadStatusComplete,
		}},
	}})
	m = next.(Model)
	if m.mode != modeDownload {
		t.Fatalf("admitted transfer did not open: %s", m.mode)
	}
	m, _ = uxPress(m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.mode != modeMain {
		t.Fatalf("escape returned to %s, want the list", m.mode)
	}
}

func TestHandoffKeepsResolvedURLWhenClipboardUnavailable(t *testing.T) {
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	msg := handoffCmd(t.Context(), m.runtime, testBatches(&batchCopyTestService{}), models.DownloadTarget{Link: "good"})().(handoffMsg)
	updated, _ := m.Update(msg)
	m = updated.(Model)
	if m.mode != modeShowURL || m.showURL != "url" || !strings.Contains(m.errText, "clipboard not available") {
		t.Fatalf("mode=%s url=%q err=%q", m.mode, m.showURL, m.errText)
	}
}
