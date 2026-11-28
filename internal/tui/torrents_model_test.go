package tui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/m4rii0/rdtui/internal/app"
	"github.com/m4rii0/rdtui/internal/realdebrid"
	"github.com/m4rii0/rdtui/pkg/models"
)

func TestSortTorrentsAddedNewestFirst(t *testing.T) {
	torrents := []models.Torrent{
		{ID: "old", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		{ID: "new", Added: time.Date(2026, 4, 3, 0, 0, 0, 0, time.UTC)},
		{ID: "mid", Added: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)},
	}

	sortTorrents(torrents, colAdded, false)

	got := []string{torrents[0].ID, torrents[1].ID, torrents[2].ID}
	want := []string{"new", "mid", "old"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("sorted ids = %v, want %v", got, want)
		}
	}
}

func TestSortTorrentsPreservesTieBreakers(t *testing.T) {
	older := time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC)
	newer := older.Add(24 * time.Hour)
	input := []models.Torrent{
		{ID: "older", Filename: "a", Bytes: 10, Added: older},
		{ID: "tie-first", Filename: "b", Bytes: 10, Added: newer},
		{ID: "newer-z", Filename: "z", Bytes: 10, Added: newer},
		{ID: "tie-second", Filename: "b", Bytes: 10, Added: newer},
		{ID: "newer-a", Filename: "a", Bytes: 10, Added: newer},
		{ID: "large", Bytes: 20},
	}
	for _, tt := range []struct {
		name      string
		ascending bool
		want      []string
	}{
		{"ascending", true, []string{"newer-a", "tie-first", "tie-second", "newer-z", "older", "large"}},
		{"descending", false, []string{"large", "newer-a", "tie-first", "tie-second", "newer-z", "older"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			torrents := slices.Clone(input)
			sortTorrents(torrents, colSize, tt.ascending)
			for i, want := range tt.want {
				if torrents[i].ID != want {
					t.Errorf("sorted[%d].ID = %q, want %q", i, torrents[i].ID, want)
				}
			}
		})
	}
}

func TestApplyFilterCopiesUnfilteredTorrents(t *testing.T) {
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	m.sortColumn = colName
	m.sortAscending = true
	m.torrents = []models.Torrent{{ID: "b", Filename: "b"}, {ID: "a", Filename: "a"}}
	m.applyFilter()
	if m.filteredTorrents[0].ID != "a" || m.torrents[0].ID != "b" {
		t.Fatal("filtering should sort the copy without reordering the source")
	}
	m.filteredTorrents[0].Filename = "changed"
	if m.torrents[1].Filename != "a" {
		t.Fatal("filtered torrents share storage with the source")
	}
	m.torrents = nil
	m.applyFilter()
	if m.filteredTorrents != nil {
		t.Fatal("filtering nil torrents should preserve nil")
	}
}

func TestSortByColumnPreservesSelection(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{
			{ID: "a", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC), Bytes: 10},
			{ID: "b", Added: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC), Bytes: 30},
			{ID: "c", Added: time.Date(2026, 4, 3, 0, 0, 0, 0, time.UTC), Bytes: 20},
		},
		selectedIdx: 1,
	}

	m.sortByColumn(colSize)

	if got := m.selectedTorrentID(); got != "b" {
		t.Fatalf("selected torrent = %q, want b", got)
	}
	if m.sortColumn != colSize {
		t.Fatalf("sortColumn = %d, want %d", m.sortColumn, colSize)
	}
	if m.selectedIdx != 0 {
		t.Fatalf("selectedIdx = %d, want 0 after sorting by size desc", m.selectedIdx)
	}
}

func TestSortTogglesDirection(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{
			{ID: "old", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
			{ID: "new", Added: time.Date(2026, 4, 3, 0, 0, 0, 0, time.UTC)},
		},
		selectedIdx: 0,
	}

	m.sortByColumn(colAdded)
	if !m.sortAscending {
		t.Fatal("expected ascending after first toggle on same column")
	}
	if m.torrents[0].ID != "old" {
		t.Fatalf("expected old first in ascending, got %s", m.torrents[0].ID)
	}

	m.sortByColumn(colAdded)
	if m.sortAscending {
		t.Fatal("expected descending after second toggle")
	}
	if m.torrents[0].ID != "new" {
		t.Fatalf("expected new first in descending, got %s", m.torrents[0].ID)
	}
}

func TestSortDifferentColumnResetsDirection(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		sortColumn:    colAdded,
		sortAscending: true,
		torrents: []models.Torrent{
			{ID: "a", Bytes: 10},
			{ID: "b", Bytes: 30},
		},
		selectedIdx: 0,
	}

	m.sortByColumn(colSize)

	if m.sortColumn != colSize {
		t.Fatalf("sortColumn = %d, want colSize", m.sortColumn)
	}
	if m.sortAscending {
		t.Fatal("expected descending (default) when switching columns")
	}
}

func TestDefaultSortState(t *testing.T) {
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	if m.sortColumn != colAdded {
		t.Fatalf("default sortColumn = %d, want colAdded", m.sortColumn)
	}
	if m.sortAscending {
		t.Fatal("default sortAscending should be false")
	}
}

func TestSelectedTorrentIDSurvivesRefresh(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{
			{ID: "a", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
			{ID: "b", Added: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)},
		},
		selectedIdx: 1,
	}

	originalID := m.selectedTorrentID()
	if originalID != "b" {
		t.Fatalf("initial selection = %q, want b", originalID)
	}

	newTorrents := []models.Torrent{
		{ID: "c", Added: time.Date(2026, 4, 3, 0, 0, 0, 0, time.UTC)},
		{ID: "a", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		{ID: "b", Added: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)},
	}
	m.torrents = slices.Clone(newTorrents)
	sortTorrents(m.torrents, m.sortColumn, m.sortAscending)
	m.selectedIdx = selectedIndexForID(m.torrents, originalID)

	if m.selectedTorrentID() != "b" {
		t.Fatalf("after refresh: selected = %q, want b", m.selectedTorrentID())
	}
}

func TestAddTorrentFocusesNewTorrentAfterRefresh(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeURLInput,
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{
			{ID: "old", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		},
		selectedIdx: 0,
	}

	updated, cmd := m.Update(addTorrentMsg{result: models.AddTorrentResult{ID: "new"}, label: "remote torrent URL"})
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("expected refresh command after adding torrent")
	}
	if m.pendingFocusID != "new" {
		t.Fatalf("pendingFocusID = %q, want new", m.pendingFocusID)
	}

	updated, cmd = m.Update(torrentsMsg{torrents: []models.Torrent{
		{ID: "old", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		{ID: "new", Added: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)},
	}})
	m = updated.(Model)
	if got := m.selectedTorrentID(); got != "new" {
		t.Fatalf("selected torrent = %q, want new", got)
	}
	if m.pendingFocusID != "" {
		t.Fatalf("pendingFocusID = %q, want cleared", m.pendingFocusID)
	}
	if cmd == nil {
		t.Fatal("expected detail command for focused torrent")
	}
}

func TestImportFocusesNewTorrentAfterRefresh(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeFileBrowser,
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{
			{ID: "old", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		},
		selectedIdx: 0,
	}

	updated, cmd := m.Update(importMsg{result: app.BatchResult{Items: []app.ItemOutcome{{Source: "movie.torrent", TorrentCreatedID: "new", Kind: app.OutcomeSuccess}, {Source: "bad.torrent", Kind: app.OutcomeFailed, Err: errors.New("denied")}}}})
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("expected refresh command after importing torrent")
	}
	if m.pendingFocusID != "new" {
		t.Fatalf("pendingFocusID = %q, want new", m.pendingFocusID)
	}
	if !strings.Contains(m.status, "1 failed") || !strings.Contains(m.errText, "bad.torrent") {
		t.Fatalf("status=%q err=%q", m.status, m.errText)
	}

	updated, _ = m.Update(torrentsMsg{torrents: []models.Torrent{
		{ID: "old", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		{ID: "new", Added: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)},
	}})
	m = updated.(Model)
	if got := m.selectedTorrentID(); got != "new" {
		t.Fatalf("selected torrent = %q, want new", got)
	}
	if m.pendingFocusID != "" {
		t.Fatalf("pendingFocusID = %q, want cleared", m.pendingFocusID)
	}
}

func TestPendingFocusWaitsUntilTorrentAppears(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{
			{ID: "old", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		},
		selectedIdx:    0,
		pendingFocusID: "new",
	}

	updated, _ := m.Update(torrentsMsg{torrents: []models.Torrent{
		{ID: "old", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
	}})
	m = updated.(Model)
	if got := m.selectedTorrentID(); got != "old" {
		t.Fatalf("selected torrent = %q, want old", got)
	}
	if m.pendingFocusID != "new" {
		t.Fatalf("pendingFocusID = %q, want new", m.pendingFocusID)
	}
}

func TestStatusRankOrdering(t *testing.T) {
	ranks := map[string]int{
		"downloading":             0,
		"queued":                  1,
		"downloaded":              3,
		"error":                   5,
		"unknown_status":          4,
		"waiting_files_selection": 2,
		"magnet_conversion":       2,
	}
	for status, want := range ranks {
		got := torrentStatusRank(status)
		if got != want {
			t.Errorf("torrentStatusRank(%q) = %d, want %d", status, got, want)
		}
	}
}

func TestCanSelectFilesIncludesMagnetConversion(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:        modeMain,
		torrents:    []models.Torrent{{ID: "a", Status: "magnet_conversion"}},
		selectedIdx: 0,
	}
	if !m.canSelectFilesFromSelection() {
		t.Fatal("expected magnet_conversion to allow file selection from list")
	}

	m.detail = &models.TorrentInfo{ID: "a", Status: "magnet_conversion"}
	if !m.canSelectFilesFromDetail() {
		t.Fatal("expected magnet_conversion to allow file selection from detail")
	}
}

func TestCompareByColumn(t *testing.T) {
	a := models.Torrent{ID: "a", Filename: "alpha", Bytes: 100, Progress: 50, Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)}
	b := models.Torrent{ID: "b", Filename: "beta", Bytes: 200, Progress: 75, Added: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)}

	if cmp := compareByColumn(a, b, colAdded); cmp >= 0 {
		t.Fatal("a before b by added, expected cmp < 0")
	}
	if cmp := compareByColumn(a, b, colSize); cmp >= 0 {
		t.Fatal("a smaller than b, expected cmp < 0")
	}
	if cmp := compareByColumn(a, b, colProgress); cmp >= 0 {
		t.Fatal("a less progress than b, expected cmp < 0")
	}
	if cmp := compareByColumn(a, b, colName); cmp >= 0 {
		t.Fatal("alpha < beta, expected cmp < 0")
	}
}

func TestEnterOpensDetailView(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeMain,
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{
			{ID: "a", Filename: "test", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		},
		selectedIdx: 0,
	}

	updated, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(Model)
	if m.mode != modeDetail {
		t.Fatalf("mode = %q, want modeDetail after Enter", m.mode)
	}
	if cmd == nil {
		t.Fatal("expected a detail fetch command when entering detail view without cached detail")
	}
}

func TestEnterWithCachedDetail(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeMain,
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{
			{ID: "a", Filename: "test", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		},
		selectedIdx: 0,
		detail:      &models.TorrentInfo{ID: "a"},
	}

	updated, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(Model)
	if m.mode != modeDetail {
		t.Fatalf("mode = %q, want modeDetail after Enter", m.mode)
	}
	if cmd != nil {
		t.Fatal("expected no command when detail is already cached")
	}
}

func TestEscapeReturnsToList(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:       modeDetail,
		returnMode: modeMain,
		sortColumn: colAdded,
		torrents: []models.Torrent{
			{ID: "a", Filename: "test", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		},
		selectedIdx: 0,
	}

	updated, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = updated.(Model)
	if m.mode != modeMain {
		t.Fatalf("mode = %q, want modeMain after ESC", m.mode)
	}
}

func TestShiftLetterSortShortcuts(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeMain,
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{
			{ID: "a", Bytes: 10, Status: "downloaded", Progress: 50, Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC), Filename: "a"},
			{ID: "b", Bytes: 30, Status: "error", Progress: 75, Added: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC), Filename: "b"},
		},
		selectedIdx: 0,
	}

	tests := []struct {
		key  string
		want int
	}{
		{"S", colStatus},
		{"P", colProgress},
		{"Z", colSize},
		{"D", colAdded},
		{"N", colName},
	}
	for _, tt := range tests {
		r := []rune(tt.key)[0]
		updated, _ := m.Update(tea.KeyPressMsg{Code: r, Text: tt.key})
		m = updated.(Model)
		if m.sortColumn != tt.want {
			t.Fatalf("after %s: sortColumn = %d, want %d", tt.key, m.sortColumn, tt.want)
		}
	}
}

func TestDeleteFromMainView(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeMain,
		returnMode:    modeMain,
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{
			{ID: "a", Filename: "test", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		},
		selectedIdx: 0,
		detail:      &models.TorrentInfo{ID: "a", Filename: "test"},
	}

	updated, _ := m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	m = updated.(Model)
	if m.mode != modeDelete {
		t.Fatalf("mode = %q, want modeDelete after x", m.mode)
	}
	if len(m.deleteIDs) != 1 || m.deleteIDs[0] != "a" {
		t.Fatalf("deleteIDs = %v, want [a]", m.deleteIDs)
	}
}

func TestDownloadFromMainViewStartsDirectlyForSingleTarget(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:       modeMain,
		returnMode: modeMain,
		torrents: []models.Torrent{
			{ID: "a", Filename: "movie", Status: "downloaded", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		},
		selectedIdx: 0,
		detail: &models.TorrentInfo{
			ID: "a", Filename: "movie", Status: "downloaded", Links: []string{"https://example.com/link"},
			Files: []models.TorrentFile{{ID: 1, Path: "/movie.mkv", Selected: true}},
		},
	}

	updated, cmd := m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	m = updated.(Model)
	if m.mode != modeMain {
		t.Fatalf("mode = %q, want modeMain (single target skips picker)", m.mode)
	}
	if cmd == nil {
		t.Fatal("expected resolve command when single target is available")
	}
	if !m.loading {
		t.Fatal("expected loading to be true while resolving direct download")
	}
}

func TestDownloadFromDetailViewStartsDirectlyForSingleTarget(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:       modeDetail,
		returnMode: modeDetail,
		detail: &models.TorrentInfo{
			ID: "a", Filename: "movie", Status: "downloaded", Links: []string{"https://example.com/link"},
			Files: []models.TorrentFile{{ID: 1, Path: "/movie.mkv", Selected: true}},
		},
	}

	updated, cmd := m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	m = updated.(Model)
	if m.mode != modeDetail {
		t.Fatalf("mode = %q, want modeDetail (single target skips picker)", m.mode)
	}
	if cmd == nil {
		t.Fatal("expected resolve command when single target is available")
	}
	if !m.loading {
		t.Fatal("expected loading to be true while resolving direct download")
	}
}

func TestResolvedDownloadPromptsWhenFileExists(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "movie.mkv")
	if err := os.WriteFile(path, []byte("old-data"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	m := Model{runtime: newTestRuntime(t), mode: modeChooseTarget, returnMode: modeDetail}

	prepared, err := app.PrepareDownload(t.Context(), models.DownloadTarget{}, dir, func(context.Context, models.DownloadTarget) (models.UnrestrictedLink, error) {
		return models.UnrestrictedLink{Download: "https://example.com/file", Filename: "movie.mkv", Filesize: 100}, nil
	}, testFileSize)
	if err != nil {
		t.Fatal(err)
	}
	updated, cmd := m.Update(resolvedDownloadMsg{prepared: prepared})
	m = updated.(Model)
	if cmd != nil {
		t.Fatal("expected no start command before overwrite confirmation")
	}
	if m.mode != modeOverwrite {
		t.Fatalf("mode = %q, want modeOverwrite", m.mode)
	}
	if m.pendingDownload == nil {
		t.Fatal("expected pending download state")
	}
	if m.pendingDownload.ExistingBytes != 8 {
		t.Fatalf("ExistingBytes = %d, want 8", m.pendingDownload.ExistingBytes)
	}
	if m.pendingDownload.RemoteBytes != 100 {
		t.Fatalf("RemoteBytes = %d, want 100", m.pendingDownload.RemoteBytes)
	}
}

func TestResolvedDownloadStartsImmediatelyWhenFileMissing(t *testing.T) {
	dir := t.TempDir()
	m := Model{runtime: newTestRuntime(t), mode: modeChooseTarget, returnMode: modeDetail}

	prepared, err := app.PrepareDownload(t.Context(), models.DownloadTarget{}, dir, func(context.Context, models.DownloadTarget) (models.UnrestrictedLink, error) {
		return models.UnrestrictedLink{Download: "https://example.com/file", Filename: "movie.mkv", Filesize: 100}, nil
	}, testFileSize)
	if err != nil {
		t.Fatal(err)
	}
	updated, cmd := m.Update(resolvedDownloadMsg{prepared: prepared})
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("expected start command when file missing")
	}
	if m.pendingDownload != nil {
		t.Fatal("pending download should be cleared")
	}
	if !m.loading {
		t.Fatal("expected loading while starting download")
	}
}

func TestOverwriteCancelReturnsToPreviousMode(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:       modeOverwrite,
		returnMode: modeDetail,
		pendingDownload: &pendingDownloadState{
			Filename: "movie.mkv",
		},
	}

	updated, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = updated.(Model)
	if m.mode != modeDetail {
		t.Fatalf("mode = %q, want modeDetail", m.mode)
	}
	if m.pendingDownload != nil {
		t.Fatal("pending download should be cleared")
	}
}

func TestTerminalDownloadRefreshDoesNotSetLoading(t *testing.T) {
	for _, status := range []models.ManagedDownloadStatus{models.ManagedDownloadStatusComplete, models.ManagedDownloadStatusError} {
		t.Run(string(status), func(t *testing.T) {
			m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
			m.mode = modeDownload
			m.download = &models.ManagedDownload{GID: "done", Status: status}
			updated, cmd := m.handleShortcutAction(actionRefresh)
			if updated.(Model).loading || cmd != nil {
				t.Fatal("terminal refresh left loading without work")
			}
		})
	}
}

func TestDownloadPathMsgUpdatesStatus(t *testing.T) {
	m := Model{runtime: newTestRuntime(t), mode: modeDownload, download: &models.ManagedDownload{Status: models.ManagedDownloadStatusComplete}}

	updated, _ := m.Update(downloadPathMsg{action: "reveal"})
	m = updated.(Model)
	if m.status != "Opened download directory" {
		t.Fatalf("status = %q", m.status)
	}
}

func TestCompletedDownloadCanDeleteTorrent(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:              modeDownload,
		returnMode:        modeDetail,
		download:          &models.ManagedDownload{Status: models.ManagedDownloadStatusComplete},
		downloadTorrentID: "torrent-1",
		downloadRef:       app.DownloadRef{Generation: 1, GID: "completed"},
	}

	updated, _ := m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	m = updated.(Model)
	if m.mode != modeDelete {
		t.Fatalf("mode = %q, want modeDelete", m.mode)
	}
	if m.returnMode != modeDownload {
		t.Fatalf("returnMode = %q, want modeDownload", m.returnMode)
	}
	if len(m.deleteIDs) != 1 || m.deleteIDs[0] != "torrent-1" {
		t.Fatalf("deleteIDs = %v", m.deleteIDs)
	}
}

func TestPickerDoesNotRetargetAfterListRefresh(t *testing.T) {
	for _, action := range []shortcutAction{actionOpenSelectFiles, actionCopyURL, actionStartDownload} {
		t.Run(string(action), func(t *testing.T) {
			service := &bulkFileSelectionTestService{}
			m := NewModel(Dependencies{Runtime: newTestRuntime(t), Torrents: service})
			m.width, m.height = 39, 4
			status := "downloaded"
			if action == actionOpenSelectFiles {
				status = "waiting_files_selection"
			}
			info := models.TorrentInfo{
				Torrent: models.Torrent{ID: "A", Status: status, Links: []string{"first", "second"}},
				Files: []models.TorrentFile{
					{ID: 10, Path: "one", Selected: true},
					{ID: 20, Path: "two", Selected: true},
				},
			}
			m.mode, m.detail, m.torrents = modeDetail, &info, []models.Torrent{info.Torrent}
			opened, _ := m.handleShortcutAction(action)
			m = opened.(Model)
			if m.mode != modeSelectFiles && m.mode != modeChooseTarget {
				t.Fatalf("expected picker, got %s", m.mode)
			}
			for _, beneathQuit := range []bool{false, true} {
				picker := m
				if beneathQuit {
					picker.mode, picker.quitReturnMode = modeQuitConfirm, m.mode
				}
				empty, _ := picker.Update(torrentsMsg{})
				picker = empty.(Model)
				if picker.detail != nil {
					t.Fatal("refresh did not remove detail")
				}
				// Neither a later list containing the same source nor a replacement
				// detail result may revive a picker invalidated by the empty list.
				b := models.Torrent{ID: "B", Status: status}
				refreshed, _ := picker.Update(torrentsMsg{torrents: []models.Torrent{b}})
				picker = refreshed.(Model)
				replaced, _ := picker.Update(detailMsg{request: requestID{picker.detailRequest.Generation}, id: "B", info: models.TorrentInfo{Torrent: b}})
				restored, _ := replaced.Update(torrentsMsg{torrents: []models.Torrent{b, info.Torrent}})
				picker = restored.(Model)
				if beneathQuit {
					if picker.mode != modeQuitConfirm || !strings.Contains(ansi.Strip(renderView(picker)), "Quit") {
						t.Fatal("missing source displaced quit confirmation")
					}
					picker, _ = uxRune(picker, 'n')
				}
				view := ansi.Strip(renderView(picker))
				if !strings.Contains(view, "Source torrent is no longer available") || !strings.Contains(view, "esc dismiss") || strings.Contains(view, "confirm") {
					t.Fatalf("invalid compact picker still looks actionable: %q", view)
				}
				picker, cmd := uxPress(picker, tea.KeyPressMsg{Code: tea.KeyEnter})
				if cmd != nil || picker.mode != m.mode || len(service.selected) != 0 {
					t.Fatal("invalid picker can still send a request")
				}
				picker, cmd = uxPress(picker, tea.KeyPressMsg{Code: tea.KeyEscape})
				if cmd != nil || picker.mode != modeDetail {
					t.Fatal("invalid picker cannot be dismissed")
				}
			}
		})
	}
}

func TestFileSelectionUsesOriginalSourceWhenDetailChanges(t *testing.T) {
	service := &bulkFileSelectionTestService{}
	a := models.TorrentInfo{
		Torrent: models.Torrent{ID: "A", Status: "waiting_files_selection"},
		Files:   []models.TorrentFile{{ID: 10, Selected: true}},
	}
	b := models.TorrentInfo{
		Torrent: models.Torrent{ID: "B", Status: "waiting_files_selection"},
		Files:   []models.TorrentFile{{ID: 20, Selected: true}},
	}
	m := NewModel(Dependencies{Torrents: service, Runtime: newTestRuntime(t)})
	m.mode, m.detail, m.torrents = modeDetail, &a, []models.Torrent{a.Torrent, b.Torrent}
	opened, _ := m.handleSelectFilesAction()
	m = opened.(Model)
	m.pendingFocusID = b.ID
	refreshed, _ := m.Update(torrentsMsg{torrents: m.torrents})
	m = refreshed.(Model)
	refreshed, _ = m.Update(detailMsg{id: b.ID, request: requestID{m.detailRequest.Generation}, info: b})
	m = refreshed.(Model)
	if m.detail.ID != b.ID || m.mode != modeSelectFiles {
		t.Fatal("fixture did not replace detail behind the selector")
	}
	_, submit := uxPress(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	submit()
	if !slices.Equal(service.selected[a.ID], []int{10}) || len(service.selected) != 1 {
		t.Fatalf("submitted selections: %v", service.selected)
	}
}

func TestPickerChecksCapturedSourceOutsideFullSnapshot(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
	}{
		{name: "available"},
		{name: "transient", err: context.DeadlineExceeded},
		{name: "deleted", err: &realdebrid.APIError{StatusCode: http.StatusNotFound}},
		{name: "canceled"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			source := models.Torrent{ID: "captured", Status: "waiting_files_selection"}
			info := models.TorrentInfo{Torrent: source, Files: []models.TorrentFile{{ID: 10, Selected: true}}}
			lookups := 0
			service := &pickerLookupTestService{lookup: func(_ context.Context, id string) (models.TorrentInfo, error) {
				if id != source.ID {
					t.Fatalf("lookup used %q instead of captured source", id)
				}
				lookups++
				if lookups == 1 && tt.err != nil {
					return models.TorrentInfo{}, tt.err
				}
				return info, nil
			}}
			m := NewModel(Dependencies{Torrents: service, Runtime: newTestRuntime(t)})
			m.width, m.height = 120, 30
			m.mode, m.detail, m.torrents = modeDetail, &info, []models.Torrent{source}
			m, _ = uxRune(m, 's')
			if m.mode != modeSelectFiles {
				t.Fatalf("did not open file picker: %s", m.mode)
			}
			snapshot := make([]models.Torrent, app.TorrentSnapshotLimit)
			for i := range snapshot {
				snapshot[i] = models.Torrent{ID: fmt.Sprint(i)}
			}
			updated, _ := m.Update(torrentsMsg{torrents: snapshot})
			m = updated.(Model)
			enter := tea.KeyPressMsg{Code: tea.KeyEnter}
			m, verify := uxPress(m, enter)
			if verify == nil || m.selector.TorrentID != source.ID {
				t.Fatal("full snapshot was treated as conclusive absence")
			}
			if tt.name == "canceled" {
				m, _ = uxPress(m, tea.KeyPressMsg{Code: tea.KeyEscape})
				updated, submit := m.Update(verify())
				if submit != nil || updated.(Model).mode != modeDetail || lookups != 0 || len(service.selected) != 0 {
					t.Fatal("canceled picker performed a lookup or submitted")
				}
				return
			}
			updated, submit := m.Update(verify())
			m = updated.(Model)
			if tt.name == "deleted" {
				if submit != nil || !m.missingPickerSource() || m.selector.TorrentID != source.ID {
					t.Fatal("not-found did not disable the original picker")
				}
				return
			}
			if tt.name == "transient" {
				if submit != nil || m.missingPickerSource() || !strings.Contains(ansi.Strip(renderView(m)), "deadline exceeded") {
					t.Fatal("transient lookup failure disabled the source or hid the cause")
				}
				m, verify = uxPress(m, enter)
				if verify == nil {
					t.Fatal("transient source lookup could not be retried")
				}
				updated, submit = m.Update(verify())
				m = updated.(Model)
			}
			if submit == nil || len(service.selected) != 0 {
				t.Fatal("successful lookup did not return the captured selection command")
			}
			submit()
			if !slices.Equal(service.selected[source.ID], []int{10}) || len(service.selected) != 1 {
				t.Fatalf("submitted selections: %v", service.selected)
			}
		})
	}
}

func TestTargetPickerPreservesChosenLinkDuringSourceCheck(t *testing.T) {
	source := models.Torrent{ID: "captured", Status: "downloaded", Links: []string{"first", "second"}}
	info := models.TorrentInfo{Torrent: source}
	torrents := &pickerLookupTestService{lookup: func(_ context.Context, id string) (models.TorrentInfo, error) {
		if id != source.ID {
			t.Fatalf("looked up %q instead of %q", id, source.ID)
		}
		return info, nil
	}}
	batches := &batchCopyTestService{available: true}
	m := NewModel(Dependencies{Torrents: torrents, Batches: testBatches(batches), Runtime: newTestRuntime(t)})
	m.mode, m.detail, m.torrents = modeDetail, &info, []models.Torrent{source}
	m, _ = uxRune(m, 'y')
	m, _ = uxRune(m, 'j')
	if m.mode != modeChooseTarget || m.targets.Cursor != 1 {
		t.Fatal("fixture did not select the second link")
	}
	snapshot := make([]models.Torrent, app.TorrentSnapshotLimit)
	for i := range snapshot {
		snapshot[i] = models.Torrent{ID: fmt.Sprint(i)}
	}
	updated, _ := m.Update(torrentsMsg{torrents: snapshot})
	m, verify := uxPress(updated.(Model), tea.KeyPressMsg{Code: tea.KeyEnter})
	if verify == nil {
		t.Fatal("target picker did not check the missing source")
	}
	m, _ = uxRune(m, 'k')
	_, copyLink := m.Update(verify())
	if copyLink == nil {
		t.Fatal("verified source did not continue the handoff")
	}
	copyLink()
	if !slices.Equal(batches.links, []string{"second"}) {
		t.Fatalf("resolved %v, want the chosen link", batches.links)
	}
}

type pickerLookupTestService struct {
	bulkFileSelectionTestService
	lookup func(context.Context, string) (models.TorrentInfo, error)
}

func (s *pickerLookupTestService) TorrentInfo(ctx context.Context, id string) (models.TorrentInfo, error) {
	return s.lookup(ctx, id)
}

func TestDeleteCancelReturnsToReturnMode(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:       modeDelete,
		returnMode: modeDetail,
		deleteIDs:  []string{"a"},
	}

	updated, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = updated.(Model)
	if m.mode != modeDetail {
		t.Fatalf("mode = %q, want modeDetail after cancel", m.mode)
	}
}

func TestDeleteSuccessReturnsToMain(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:       modeDelete,
		returnMode: modeDetail,
		deleteIDs:  []string{"a"},
	}

	updated, _ := m.Update(deleteMsg{err: nil})
	m = updated.(Model)
	if m.mode != modeMain {
		t.Fatalf("mode = %q, want modeMain after successful delete", m.mode)
	}
}

func TestModalReturnsToReturnMode(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:       modeSelectFiles,
		returnMode: modeDetail,
		selector:   selectFilesState{Files: []models.TorrentFile{}, Selected: map[int]bool{}},
	}

	updated, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = updated.(Model)
	if m.mode != modeDetail {
		t.Fatalf("mode = %q, want modeDetail after modal cancel", m.mode)
	}
}

func TestBatchModeToggle(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeMain,
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{
			{ID: "a", Filename: "test", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		},
		selectedIdx:   0,
		batchSelected: map[string]bool{},
	}

	updated, _ := m.Update(tea.KeyPressMsg{Code: 'b', Text: "b"})
	m = updated.(Model)
	if !m.batchMode {
		t.Fatal("expected batch mode active after pressing b")
	}

	updated, _ = m.Update(tea.KeyPressMsg{Code: 'b', Text: "b"})
	m = updated.(Model)
	if m.batchMode {
		t.Fatal("expected batch mode inactive after pressing b again")
	}
	if len(m.batchSelected) != 0 {
		t.Fatal("expected batch selection cleared when exiting batch mode")
	}
}

func TestBatchSpaceTogglesMark(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeMain,
		batchMode:     true,
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{
			{ID: "a", Filename: "test", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		},
		selectedIdx:   0,
		batchSelected: map[string]bool{},
	}

	updated, _ := m.Update(tea.KeyPressMsg{Code: ' ', Text: " "})
	m = updated.(Model)
	if !m.batchSelected["a"] {
		t.Fatal("expected torrent 'a' marked after space")
	}

	updated, _ = m.Update(tea.KeyPressMsg{Code: ' ', Text: " "})
	m = updated.(Model)
	if m.batchSelected["a"] {
		t.Fatal("expected torrent 'a' unmarked after second space")
	}
}

func TestBatchDeleteEntersConfirmation(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:       modeMain,
		batchMode:  true,
		sortColumn: colAdded,
		torrents: []models.Torrent{
			{ID: "a", Filename: "test", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
			{ID: "b", Filename: "test2", Added: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)},
		},
		selectedIdx:   0,
		batchSelected: map[string]bool{"a": true, "b": true},
	}

	updated, _ := m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	m = updated.(Model)
	if m.mode != modeDelete {
		t.Fatalf("mode = %q, want modeDelete after x with batch selection", m.mode)
	}
	if len(m.deleteIDs) != 2 {
		t.Fatalf("deleteIDs len = %d, want 2", len(m.deleteIDs))
	}
}

func TestBatchEscapeClearsSelection(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeMain,
		batchMode:     true,
		batchSelected: map[string]bool{"a": true},
	}

	updated, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = updated.(Model)
	if m.batchMode {
		t.Fatal("expected batch mode off after esc")
	}
	if len(m.batchSelected) != 0 {
		t.Fatal("expected batch selection cleared after esc")
	}
}

func TestSelectAllTorrents(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:       modeMain,
		batchMode:  true,
		sortColumn: colAdded,
		torrents: []models.Torrent{
			{ID: "a", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
			{ID: "b", Added: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)},
		},
		batchSelected: map[string]bool{},
	}
	m.selectAllTorrents()
	if len(m.batchSelected) != 2 {
		t.Fatalf("batchSelected len = %d, want 2", len(m.batchSelected))
	}
	if !m.batchSelected["a"] || !m.batchSelected["b"] {
		t.Fatal("expected both torrents selected")
	}
}

func TestBatchSelectedIDsMaintainsOrder(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		sortColumn: colAdded,
		torrents: []models.Torrent{
			{ID: "c", Added: time.Date(2026, 4, 3, 0, 0, 0, 0, time.UTC)},
			{ID: "a", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
			{ID: "b", Added: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)},
		},
		batchSelected: map[string]bool{"b": true, "a": true},
	}
	ids := m.batchSelectedIDs()
	if len(ids) != 2 {
		t.Fatalf("ids len = %d, want 2", len(ids))
	}
	if ids[0] != "a" || ids[1] != "b" {
		t.Fatalf("ids = %v, want [a b] (torrent list order)", ids)
	}
}

func TestMainDownloadFetchesDetailWhenSelectionIsReady(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeMain,
		returnMode:    modeMain,
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{{
			ID:       "a",
			Filename: "movie",
			Status:   "downloaded",
			Added:    time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
		}},
		selectedIdx: 0,
	}

	updated, cmd := m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("expected detail fetch command for ready selection without cached detail")
	}
	if m.pendingAction == nil || m.pendingAction.action != actionStartDownload {
		t.Fatalf("pendingAction = %+v, want start-download", m.pendingAction)
	}
	if m.mode != modeMain {
		t.Fatalf("mode = %q, want modeMain while waiting for detail", m.mode)
	}
}

func TestHelpOverlayTogglesWithoutChangingContext(t *testing.T) {
	m := Model{runtime: newTestRuntime(t), mode: modeMain, torrents: []models.Torrent{{ID: "a", Status: "downloaded"}}, selectedIdx: 0}

	updated, _ := m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	m = updated.(Model)
	if !m.helpVisible {
		t.Fatal("expected help overlay open after ?")
	}
	if m.mode != modeMain {
		t.Fatalf("mode = %q, want modeMain", m.mode)
	}

	updated, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = updated.(Model)
	if m.helpVisible {
		t.Fatal("expected help overlay closed after esc")
	}
	if m.mode != modeMain {
		t.Fatalf("mode = %q, want modeMain after closing help", m.mode)
	}
}

func TestBrowserEditingQuestionMarkStaysInInput(t *testing.T) {
	b := newFileBrowser(".")
	b.startEditing()
	m := Model{runtime: newTestRuntime(t), mode: modeFileBrowser, browser: b}

	updated, _ := m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	m = updated.(Model)
	if m.helpVisible {
		t.Fatal("help overlay should not open while browser path input is focused")
	}
	if !strings.Contains(m.browser.pathInput.Value(), "?") {
		t.Fatalf("path input value = %q, want to contain ?", m.browser.pathInput.Value())
	}
}

func TestDimmedMainDownloadShortcutDoesNotLaunch(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeMain,
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{{
			ID:       "a",
			Filename: "movie",
			Status:   "queued",
			Added:    time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
		}},
		selectedIdx: 0,
	}

	updated, cmd := m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	m = updated.(Model)
	if cmd != nil {
		t.Fatal("expected no command when download action is unavailable")
	}
	if m.mode != modeMain {
		t.Fatalf("mode = %q, want modeMain", m.mode)
	}
	if m.errText != "Selected torrent is not ready to download" {
		t.Fatalf("errText = %q, want inline unavailable-action error", m.errText)
	}
}

func TestBulkDownloadEligibilityRequiresTwoDownloadedSelections(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeMain,
		batchMode:     true,
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{
			{ID: "a", Filename: "ready", Status: "downloaded", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
			{ID: "b", Filename: "queued", Status: "queued", Added: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)},
		},
		batchSelected: map[string]bool{"a": true, "b": true},
	}

	if m.canBulkDownloadSelection() {
		t.Fatal("expected mixed-status selection to be ineligible")
	}
	updated, cmd := m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	m = updated.(Model)
	if cmd != nil {
		t.Fatal("expected no command for ineligible bulk download")
	}
	if m.mode != modeMain {
		t.Fatalf("mode = %q, want modeMain", m.mode)
	}
	if !strings.Contains(m.errText, "Mark at least two downloaded") {
		t.Fatalf("errText = %q, want eligibility error", m.errText)
	}
}

func TestBulkDownloadStartsInVisibleOrder(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeMain,
		batchMode:     true,
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{
			{ID: "b", Filename: "second", Status: "downloaded", Added: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)},
			{ID: "a", Filename: "first", Status: "downloaded", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
			{ID: "c", Filename: "third", Status: "downloaded", Added: time.Date(2026, 4, 3, 0, 0, 0, 0, time.UTC)},
		},
		batchSelected: map[string]bool{"a": true, "b": true},
	}

	updated, cmd := m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	m = updated.(Model)
	if cmd != nil {
		t.Fatal("expected setup to open without async command")
	}
	if m.mode != modeBulkOrder {
		t.Fatalf("mode = %q, want modeBulkOrder", m.mode)
	}
	if len(m.bulk.Plans) != 2 || m.bulk.Plans[0].ID != "b" || m.bulk.Plans[1].ID != "a" {
		t.Fatalf("bulk order = %+v, want visible order [b a]", m.bulk.Plans)
	}
}

func TestBulkFileChoiceRejectsEmptyAndBuildsConfirmation(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode: modeBulkOrder,
		bulk: newBulkDownloadState([]models.Torrent{
			{ID: "a", Filename: "single"},
			{ID: "b", Filename: "multi"},
		}),
	}

	updated, _ := m.Update(bulkDetailsMsg{details: []models.TorrentInfo{
		{ID: "a", Filename: "single", Links: []string{"https://example.com/a"}, Files: []models.TorrentFile{{ID: 1, Path: "a.mkv", Selected: true}}},
		{ID: "b", Filename: "multi", Links: []string{"https://example.com/b1", "https://example.com/b2"}, Files: []models.TorrentFile{{ID: 1, Path: "b1.mkv", Selected: true}, {ID: 2, Path: "b2.mkv", Selected: true}}},
	}})
	m = updated.(Model)
	if m.mode != modeBulkFiles {
		t.Fatalf("mode = %q, want modeBulkFiles", m.mode)
	}

	m, _ = uxPress(m, tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl})
	updated, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(Model)
	if m.mode != modeBulkFiles {
		t.Fatalf("mode = %q, want to stay in modeBulkFiles", m.mode)
	}
	if m.errText != "Select at least one file" {
		t.Fatalf("errText = %q, want empty selection error", m.errText)
	}

	m, _ = uxRune(m, ' ')
	updated, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(Model)
	if m.mode != modeBulkConfirm {
		t.Fatalf("mode = %q, want modeBulkConfirm", m.mode)
	}
	if len(m.bulk.Items) != 2 {
		t.Fatalf("items len = %d, want single target plus selected multi target", len(m.bulk.Items))
	}
}

func TestFileSelectionKeysUseProviderIDs(t *testing.T) {
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	info := models.TorrentInfo{
		Torrent: models.Torrent{ID: "A", Status: "waiting_files_selection"},
		Files:   []models.TorrentFile{{ID: 42}, {ID: 7}},
	}
	m.mode, m.detail, m.torrents = modeDetail, &info, []models.Torrent{info.Torrent}
	m, _ = uxRune(m, 's')
	if m.mode != modeSelectFiles {
		t.Fatalf("s opened %s, want file picker", m.mode)
	}
	m, _ = uxPress(m, tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl})
	if len(m.selector.Selected) != 2 || !m.selector.Selected[42] || !m.selector.Selected[7] {
		t.Fatalf("select all marked %v", m.selector.Selected)
	}
	m, _ = uxRune(m, 'j')
	m, _ = uxRune(m, ' ')
	if len(m.selector.Selected) != 1 || !m.selector.Selected[42] {
		t.Fatalf("toggling the second file left %v", m.selector.Selected)
	}
	m, _ = uxPress(m, tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl})
	if len(m.selector.Selected) != 0 {
		t.Fatalf("clear left %v", m.selector.Selected)
	}
}

func TestBulkFinalConfirmationStartsFirstQueuedFile(t *testing.T) {
	queue := &queueServiceSpy{}
	m := Model{runtime: newTestRuntime(t),
		bulkQueue:     queue,
		mode:          modeBulkConfirm,
		batchMode:     true,
		batchSelected: map[string]bool{"a": true, "b": true},
		bulk: newBulkDownloadState([]models.Torrent{
			{ID: "a", Filename: "a"},
			{ID: "b", Filename: "b"},
		}),
	}
	m.bulk.Items = []bulkQueueItem{
		{TorrentID: "a", TorrentName: "a", Target: models.DownloadTarget{Link: "https://example.com/a", Label: "a.mkv"}, Status: bulkFilePending},
		{TorrentID: "b", TorrentName: "b", Target: models.DownloadTarget{Link: "https://example.com/b", Label: "b.mkv"}, Status: bulkFilePending},
	}

	updated, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("expected queue admission command")
	}
	if m.mode != modeBulkDownload || !m.bulk.Starting || m.bulk.Items[0].Status != bulkFilePending {
		t.Fatalf("bulk state = mode %q current %d status %q", m.mode, m.bulk.Current, m.bulk.Items[0].Status)
	}
	if m.batchMode || len(m.batchSelected) != 0 {
		t.Fatal("expected batch selection cleared once bulk queue starts")
	}
	updated, _ = m.Update(cmd())
	m = updated.(Model)
	if m.bulk.QueueID != 7 || queue.startCalls != 1 || len(queue.plan.Items) != 2 || queue.plan.Items[0].TorrentID != "a" || queue.plan.Items[1].TorrentID != "b" {
		t.Fatal("confirmation did not submit the ordered plan once")
	}
}

func TestBulkStatusTransportFailureWaitsForSameDownload(t *testing.T) {
	active := models.ManagedDownload{GID: "gid-1", Filename: "a.mkv", Status: models.ManagedDownloadStatusActive}
	m, s := observedQueue(t)
	m.mode = modeMain
	s.snapshot.Download = &app.DownloadSnapshot{Ref: app.DownloadRef{Generation: 1, GID: "gid-1"}, Download: active}
	m, _ = updateQueue(m, s.snapshot)
	// Observation errors retain the last valid application snapshot.
	for range 2 {
		updated, cmd := m.Update(bulkSnapshotMsg{queueID: 7, request: requestID{m.queuePoll.Generation}, err: errors.New("temporary status transport failure")})
		m = updated.(Model)
		if cmd == nil || m.bulk.Current != 0 || m.bulk.Items[0].Status != bulkFileActive || m.bulk.Items[1].Status != bulkFilePending || *m.download != active {
			t.Fatalf("status error advanced/misattributed queue: current=%d items=%+v download=%+v", m.bulk.Current, m.bulk.Items, m.download)
		}
		updated, cmd = m.Update(bulkTickMsg{7, requestID{m.queuePoll.Generation}})
		m = updated.(Model)
		if cmd == nil || m.mode != modeMain {
			t.Fatal("background queue stopped polling after recoverable status error")
		}
	}
	s.snapshot.CurrentIndex = 1
	s.snapshot.Items[0].Status = app.QueueItemTerminal
	s.snapshot.Items[0].Outcome = &app.ItemOutcome{TorrentID: "a", Kind: app.OutcomeSuccess}
	s.snapshot.Items[1].Status = app.QueueItemActive
	m, cmd := updateQueue(m, s.snapshot)
	if cmd == nil || m.bulk.Current != 1 || m.bulk.Items[0].Status != bulkFileSuccess || m.bulk.Items[1].Status != bulkFileActive {
		t.Fatalf("confirmed completion did not advance the correct item: current=%d items=%+v", m.bulk.Current, m.bulk.Items)
	}
	s.snapshot.Finished = true
	s.snapshot.Items[1].Status = app.QueueItemTerminal
	s.snapshot.Items[1].Outcome = &app.ItemOutcome{TorrentID: "b", Kind: app.OutcomeFailed, Err: errors.New("backend terminated")}
	m, cmd = updateQueue(m, s.snapshot)
	if cmd != nil || !m.bulk.isFinished() || m.bulk.Items[1].Status != bulkFileFailed {
		t.Fatalf("definitive terminal error did not finish the next item: %+v", m.bulk.Items)
	}
}

func TestSingleStatusTransportFailureKeepsPolling(t *testing.T) {
	active := models.ManagedDownload{GID: "gid-1", Filename: "a.mkv", Status: models.ManagedDownloadStatusActive}
	m := Model{runtime: newTestRuntime(t), mode: modeDownload, download: new(active), status: "Downloading"}
	updated, cmd := m.Update(currentDownloadResult(m, active, errors.New("temporary status transport failure")))
	m = updated.(Model)
	if cmd == nil || m.status != "Downloading" || *m.download != active {
		t.Fatalf("transient query failure became download failure: status=%q download=%+v", m.status, m.download)
	}
	_, cmd = m.Update(downloadTickMsg{downloadRequestID{requestID{m.downloadPoll.Generation}, m.downloadRef}})
	if cmd == nil {
		t.Fatal("single transfer stopped polling after recoverable status error")
	}
}

func TestBulkCleanupDefaultsAndManualToggle(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode: modeBulkDownload,
		bulk: newBulkDownloadState([]models.Torrent{
			{ID: "a", Filename: "complete"},
			{ID: "b", Filename: "partial"},
		}),
	}
	m.bulk.Items = []bulkQueueItem{
		{TorrentID: "a", TorrentName: "complete", Status: bulkFileSuccess},
		{TorrentID: "b", TorrentName: "partial", Status: bulkFileSuccess},
		{TorrentID: "b", TorrentName: "partial", Status: bulkFileFailed, Error: "network"},
	}
	m.bulk.Snapshot.Finished = true

	updated, _ := m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	m = updated.(Model)
	if m.mode != modeBulkCleanup {
		t.Fatalf("mode = %q, want modeBulkCleanup", m.mode)
	}
	if !m.bulk.CleanupSelected["a"] {
		t.Fatal("complete torrent should be preselected")
	}
	if m.bulk.CleanupSelected["b"] {
		t.Fatal("partial torrent should not be preselected")
	}
	m.bulk.CleanupCursor = 1
	updated, _ = m.Update(tea.KeyPressMsg{Code: ' ', Text: " "})
	m = updated.(Model)
	if !m.bulk.CleanupSelected["b"] || !m.bulk.hasRiskyCleanupSelection(m.bulk.torrentOutcomes()) {
		t.Fatal("partial torrent should be manually toggleable and risky")
	}
}

func TestBulkDownloadEscapeReturnsToMainWhileQueueRuns(t *testing.T) {
	m, s := observedQueue(t)
	updated, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = updated.(Model)
	if cmd != nil {
		t.Fatal("expected no command when leaving active bulk view")
	}
	if m.mode != modeMain {
		t.Fatalf("mode = %q, want modeMain", m.mode)
	}
	if m.status != "Bulk download continues in background" {
		t.Fatalf("status = %q, want background status", m.status)
	}

	updated, cmd = m.Update(bulkTickMsg{7, requestID{m.queuePoll.Generation}})
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("expected background bulk download polling after leaving view")
	}
	if m.mode != modeMain {
		t.Fatalf("mode = %q, want to stay in modeMain while polling", m.mode)
	}

	s.snapshot.CurrentIndex = 1
	s.snapshot.Items[0].Status = app.QueueItemTerminal
	s.snapshot.Items[0].Outcome = &app.ItemOutcome{TorrentID: "a", Kind: app.OutcomeSuccess}
	s.snapshot.Items[1].Status = app.QueueItemActive
	m, cmd = updateQueue(m, s.snapshot)
	if cmd == nil {
		t.Fatal("expected background observation to continue")
	}
	if m.mode != modeMain {
		t.Fatalf("mode = %q, want background queue to preserve modeMain", m.mode)
	}
	if m.bulk.Items[0].Status != bulkFileSuccess || m.bulk.Current != 1 || m.bulk.Items[1].Status != bulkFileActive {
		t.Fatalf("bulk state = current %d items %+v", m.bulk.Current, m.bulk.Items)
	}

	s.snapshot.Finished = true
	s.snapshot.Items[1].Status = app.QueueItemTerminal
	s.snapshot.Items[1].Outcome = &app.ItemOutcome{TorrentID: "b", Kind: app.OutcomeSuccess}
	m, cmd = updateQueue(m, s.snapshot)
	if cmd != nil {
		t.Fatal("expected no command after background queue finishes")
	}
	if m.mode != modeMain {
		t.Fatalf("mode = %q, want finished background queue to preserve modeMain", m.mode)
	}
	if !m.bulk.isFinished() || m.bulk.Items[1].Status != bulkFileSuccess {
		t.Fatalf("bulk state after background completion = current %d items %+v", m.bulk.Current, m.bulk.Items)
	}
}

func TestBulkSelectFilesStartsWithEligibleAndSkippedSelections(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeMain,
		batchMode:     true,
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{
			{ID: "a", Filename: "waiting", Status: "waiting_files_selection", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
			{ID: "b", Filename: "ready", Status: "downloaded", Added: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)},
			{ID: "c", Filename: "queued", Status: "queued", Added: time.Date(2026, 4, 3, 0, 0, 0, 0, time.UTC)},
		},
		batchSelected: map[string]bool{"a": true, "b": true, "c": true},
	}

	if !m.canBulkSelectFilesSelection() {
		t.Fatal("expected at least one eligible marked torrent")
	}
	updated, cmd := m.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("expected command to load eligible torrent details")
	}
	if m.mode != modeBulkSelectFiles || m.bulkSelect == nil {
		t.Fatalf("mode = %q bulkSelect nil=%v, want bulk file-selection setup", m.mode, m.bulkSelect == nil)
	}
	if len(m.bulkSelect.Plans) != 1 || m.bulkSelect.Plans[0].ID != "a" {
		t.Fatalf("plans = %+v, want only eligible torrent a", m.bulkSelect.Plans)
	}
	if len(m.bulkSelect.Outcomes) != 2 || m.bulkSelect.Outcomes[0].Status != bulkFileSelectionSkipped || m.bulkSelect.Outcomes[1].Status != bulkFileSelectionSkipped {
		t.Fatalf("outcomes = %+v, want two skipped torrents", m.bulkSelect.Outcomes)
	}
}

func TestBulkSelectFilesRejectsSelectionWithNoEligibleTorrents(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeMain,
		batchMode:     true,
		torrents:      []models.Torrent{{ID: "a", Filename: "ready", Status: "downloaded"}},
		batchSelected: map[string]bool{"a": true},
	}

	updated, cmd := m.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	m = updated.(Model)
	if cmd != nil {
		t.Fatal("expected no command when no marked torrent needs file selection")
	}
	if m.mode != modeMain || m.errText != "Mark at least one torrent that needs file selection" {
		t.Fatalf("mode=%q errText=%q", m.mode, m.errText)
	}
}

func TestBulkSelectFilesUsesFilteredVisibleOrder(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeMain,
		batchMode:     true,
		filterApplied: true,
		torrents: []models.Torrent{
			{ID: "a", Filename: "alpha", Status: "waiting_files_selection"},
			{ID: "b", Filename: "hidden", Status: "waiting_files_selection"},
			{ID: "c", Filename: "charlie", Status: "magnet_conversion"},
		},
		filteredTorrents: []models.Torrent{
			{ID: "c", Filename: "charlie", Status: "magnet_conversion"},
			{ID: "a", Filename: "alpha", Status: "waiting_files_selection"},
		},
		batchSelected: map[string]bool{"a": true, "b": true, "c": true},
	}

	updated, _ := m.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	m = updated.(Model)
	if len(m.bulkSelect.Plans) != 2 || m.bulkSelect.Plans[0].ID != "c" || m.bulkSelect.Plans[1].ID != "a" {
		t.Fatalf("plans = %+v, want filtered visible order [c a]", m.bulkSelect.Plans)
	}
}

func TestBulkSelectFilesDetailsDefaultAndEmptySelectionValidation(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:       modeBulkSelectFiles,
		batchMode:  true,
		bulkSelect: newBulkFileSelectionState([]models.Torrent{{ID: "a", Filename: "alpha"}}, nil),
	}

	updated, _ := m.Update(bulkFileSelectionDetailsMsg{details: []models.TorrentInfo{{
		ID: "a", Filename: "alpha",
		Files: []models.TorrentFile{
			{ID: 1, Path: "small.mkv", Bytes: 100},
			{ID: 2, Path: "large.mkv", Bytes: 200},
		},
	}}})
	m = updated.(Model)
	if m.mode != modeBulkSelectFiles {
		t.Fatalf("mode = %q, want modeBulkSelectFiles", m.mode)
	}
	if !m.bulkSelect.Plans[0].Selected[2] || m.bulkSelect.Plans[0].Selected[1] {
		t.Fatalf("selected = %+v, want only largest file preselected", m.bulkSelect.Plans[0].Selected)
	}

	m, _ = uxPress(m, tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl})
	updated, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(Model)
	if cmd != nil {
		t.Fatal("expected no submit command for empty file selection")
	}
	if m.mode != modeBulkSelectFiles || m.errText != "Select at least one file" {
		t.Fatalf("mode=%q errText=%q", m.mode, m.errText)
	}
}

func TestBulkSelectFilesCancelKeepsBatchSelection(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeBulkSelectFiles,
		batchMode:     true,
		batchSelected: map[string]bool{"a": true},
		bulkSelect:    newBulkFileSelectionState([]models.Torrent{{ID: "a", Filename: "alpha"}}, nil),
	}

	updated, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = updated.(Model)
	if cmd != nil {
		t.Fatal("expected no command when cancelling bulk file selection setup")
	}
	if m.mode != modeMain || !m.batchMode || !m.batchSelected["a"] || m.bulkSelect != nil {
		t.Fatalf("mode=%q batchMode=%v selected=%+v bulkSelect=%+v", m.mode, m.batchMode, m.batchSelected, m.bulkSelect)
	}
}

func TestBulkSelectFilesSubmitsSequentiallyAndReportsPartialFailure(t *testing.T) {
	service := &bulkFileSelectionTestService{
		selectErr: map[string]error{"b": errors.New("denied")},
		selected:  map[string][]int{},
	}
	m := Model{runtime: newTestRuntime(t),
		mode:          modeBulkSelectFiles,
		batches:       testBatches(service),
		batchMode:     true,
		batchSelected: map[string]bool{"a": true, "b": true, "c": true},
		bulkSelect: &bulkFileSelectionState{
			Prompt: 1,
			Plans: []bulkFileSelectionPlan{
				{ID: "a", Name: "alpha", Files: []models.TorrentFile{{ID: 1, Path: "a.mkv"}}, Selected: map[int]bool{1: true}},
				{ID: "b", Name: "beta", Files: []models.TorrentFile{{ID: 2, Path: "b.mkv"}}, Selected: map[int]bool{2: true}},
			},
			Outcomes: []bulkFileSelectionOutcome{{ID: "c", Name: "complete", Status: bulkFileSelectionSkipped}},
		},
	}

	updated, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("expected bulk SelectFiles command")
	}
	updated, cmd = m.Update(cmd())
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("expected refresh/flash batch command after bulk selection result")
	}
	if len(service.selected["a"]) != 1 || service.selected["a"][0] != 1 || len(service.selected["b"]) != 1 || service.selected["b"][0] != 2 {
		t.Fatalf("selected submissions = %+v", service.selected)
	}
	if m.mode != modeMain || m.batchMode || len(m.batchSelected) != 0 || m.bulkSelect != nil {
		t.Fatalf("mode=%q batchMode=%v selected=%+v bulkSelect=%+v", m.mode, m.batchMode, m.batchSelected, m.bulkSelect)
	}
	if !strings.Contains(m.flash.message, "1 updated, 1 failed, 1 skipped") {
		t.Fatalf("flash = %q, want result counts", m.flash.message)
	}
	if !strings.Contains(m.errText, "beta: denied") {
		t.Fatalf("errText = %q, want failed torrent detail", m.errText)
	}
}

// Counting torrents as URLs or following list order rather than confirmed IDs
// must not misreport a partially resolved torrent.
func TestBatchCopyRendersExactUnits(t *testing.T) {
	for _, available := range []bool{true, false} {
		t.Run(fmt.Sprint(available), func(t *testing.T) {
			service := &batchCopyTestService{available: available}
			runtime := newTestRuntime(t)
			ids := []string{"b", "a"}
			torrents := []models.Torrent{{ID: "a", Status: "downloaded", Links: []string{"bad"}}, {ID: "b", Status: "downloaded", Links: []string{"one", "two", "bad"}}}
			cmd := batchOpCmd(t.Context(), runtime, testBatches(service), batchOpCopy, ids, torrents)
			ids[0] = "changed"
			torrents[1].Links[0] = "changed"
			result := cmd().(batchResultMsg)
			if len(result.items) != 4 || result.items[2].TargetIndex != 2 || result.items[3].TargetIndex != 0 {
				t.Fatal(result.items)
			}
			if !slices.Equal(service.links, []string{"one", "two", "bad", "bad"}) || service.copied != "url\nurl" {
				t.Fatalf("links=%v copied=%q", service.links, service.copied)
			}
			m := Model{mode: modeMain}
			updated, _ := m.Update(result)
			m = updated.(Model)
			want := "Copied 2 URL(s)"
			if !available {
				want = "Resolved 2 URL(s), copied 0"
			}
			if !strings.Contains(m.flash.message, want) || !strings.Contains(m.flash.message, "1 partial torrent(s)") || !strings.Contains(m.flash.message, "1 failed torrent(s)") {
				t.Fatalf("flash=%q err=%q", m.flash.message, m.errText)
			}
			if !available && !strings.Contains(m.errText, "clipboard not available") {
				t.Fatal(m.errText)
			}
		})
	}
}

type batchCopyTestService struct {
	testBatchAPI
	app.Desktop
	available bool
	links     []string
	copied    string
}

func (s *batchCopyTestService) ResolveDirectURL(_ context.Context, target models.DownloadTarget) (models.UnrestrictedLink, error) {
	s.links = append(s.links, target.Link)
	if target.Link == "bad" {
		return models.UnrestrictedLink{}, errors.New("bad link")
	}
	return models.UnrestrictedLink{Download: "url"}, nil
}
func (s *batchCopyTestService) CopyURL(_ context.Context, url string) (bool, error) {
	s.copied = url
	return s.available, nil
}

func TestImportCommandPreservesPartialResultsAndInput(t *testing.T) {
	service := &batchImportTestService{}
	runtime := newTestRuntime(t)
	paths := []string{"bad.torrent", "good.torrent", "good.torrent"}
	cmd := importCmd(t.Context(), runtime, testBatches(service), paths)
	paths[1] = "changed"
	msg := cmd().(importMsg)
	if !slices.Equal(service.paths, []string{"bad.torrent", "good.torrent", "good.torrent"}) || len(msg.result.Items) != 3 || msg.result.Items[0].Kind != app.OutcomeFailed || msg.result.Items[2].TorrentCreatedID != "new" {
		t.Fatalf("paths=%v result=%+v", service.paths, msg.result)
	}
	m := Model{runtime: runtime}
	updated, _ := m.Update(msg)
	m = updated.(Model)
	if m.pendingFocusID != "new" || !strings.Contains(m.status, "Imported 2 torrent file(s), 1 failed") || !strings.Contains(m.errText, "bad.torrent") {
		t.Fatalf("focus=%q status=%q err=%q", m.pendingFocusID, m.status, m.errText)
	}
}

func TestImportShowsUnknownRemoteOutcomeWithoutCancellation(t *testing.T) {
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	m.mode = modeFileBrowser
	updated, _ := m.Update(importMsg{result: app.BatchResult{Items: []app.ItemOutcome{
		{Source: "timed-out.torrent", Kind: app.OutcomeFailed, Err: context.DeadlineExceeded, RemoteOutcomeUnknown: true},
		{Source: "added.torrent", Kind: app.OutcomeSuccess, TorrentCreatedID: "added"},
	}}})
	m = updated.(Model)
	if m.pendingFocusID != "added" || m.status != "Imported 1 torrent file(s), 1 failed" ||
		!strings.Contains(m.errText, "timed-out.torrent: context deadline exceeded") || !strings.Contains(m.errText, "Remote outcome unknown; not replayed") {
		t.Fatalf("import result: focus=%q status=%q error=%q", m.pendingFocusID, m.status, m.errText)
	}
}

type batchImportTestService struct {
	testBatchAPI
	app.Desktop
	paths []string
}

func (s *batchImportTestService) ImportTorrentFiles(_ context.Context, paths []string) []models.ImportResult {
	s.paths = append(s.paths, paths...)
	var results []models.ImportResult
	for _, path := range paths {
		result := models.ImportResult{Source: path, TorrentID: "new"}
		if path == "bad.torrent" {
			result.Err = errors.New("denied")
			result.TorrentID = ""
		}
		results = append(results, result)
	}
	return results
}

func TestBatchCancellationRendersCompletedUnits(t *testing.T) {
	batch := app.BatchResult{Items: []app.ItemOutcome{{TorrentID: "a", Kind: app.OutcomeSuccess}, {TorrentID: "b", Kind: app.OutcomeCanceled, Err: context.Canceled, RemoteOutcomeUnknown: true}, {TorrentID: "c", Kind: app.OutcomeCanceled, Err: context.Canceled}}, Err: context.Canceled}
	m := Model{runtime: newTestRuntime(t)}
	updated, _ := m.Update(batchMessage(batchOpDelete, batch))
	m = updated.(Model)
	if !strings.Contains(m.flash.message, "Deleted 1/3 torrent(s), 2 canceled") || !strings.Contains(m.errText, "Remote outcome unknown") {
		t.Fatalf("flash=%q err=%q", m.flash.message, m.errText)
	}
}

type bulkFileSelectionTestService struct {
	details   map[string]models.TorrentInfo
	detailErr map[string]error
	selectErr map[string]error
	selected  map[string][]int
}

func (s *bulkFileSelectionTestService) ListTorrents(context.Context) ([]models.Torrent, error) {
	return nil, nil
}

func (s *bulkFileSelectionTestService) TorrentInfo(_ context.Context, id string) (models.TorrentInfo, error) {
	if err := s.detailErr[id]; err != nil {
		return models.TorrentInfo{}, err
	}
	return s.details[id], nil
}

func (s *bulkFileSelectionTestService) AddMagnet(context.Context, string) (models.AddTorrentResult, error) {
	return models.AddTorrentResult{}, nil
}

func (s *bulkFileSelectionTestService) AddTorrentURL(context.Context, string) (models.AddTorrentResult, error) {
	return models.AddTorrentResult{}, nil
}

func (s *bulkFileSelectionTestService) ImportTorrentFiles(context.Context, []string) []models.ImportResult {
	return nil
}

func (s *bulkFileSelectionTestService) SelectFiles(_ context.Context, torrentID string, ids []int) error {
	if s.selected == nil {
		s.selected = map[string][]int{}
	}
	s.selected[torrentID] = slices.Clone(ids)
	return s.selectErr[torrentID]
}

func (s *bulkFileSelectionTestService) DeleteTorrent(context.Context, string) error { return nil }

func (s *bulkFileSelectionTestService) ResolveDirectURL(context.Context, models.DownloadTarget) (models.UnrestrictedLink, error) {
	return models.UnrestrictedLink{}, nil
}

func (s *bulkFileSelectionTestService) CopyURL(context.Context, string) (bool, error) {
	return false, nil
}

func (s *bulkFileSelectionTestService) OpenFile(string) error { return nil }

func (s *bulkFileSelectionTestService) RevealInDirectory(string) error { return nil }
