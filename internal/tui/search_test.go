package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/m4rii0/rdtui/pkg/models"
)

func TestTorrentMatchString(t *testing.T) {
	torrent := models.Torrent{
		Filename: "Big Buck Bunny",
		Status:   "downloaded",
		Progress: 100,
		Bytes:    1024 * 1024 * 500,
		Added:    time.Date(2026, 4, 15, 10, 30, 0, 0, time.UTC),
	}
	got := torrentMatchString(torrent)
	for _, substr := range []string{"DONE", "100", "Big Buck Bunny", "500.0 MB", "15/04/2026"} {
		if !contains(got, substr) {
			t.Errorf("torrentMatchString missing %q in %q", substr, got)
		}
	}
}

func TestFormatAddedTimeUsesLocalTimezone(t *testing.T) {
	loc := time.FixedZone("TEST", 2*60*60)
	original := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = original })

	got := formatAddedTime(time.Date(2026, 5, 5, 21, 23, 0, 0, time.UTC))
	if got != "05/05/2026 23:23" {
		t.Fatalf("formatAddedTime() = %q, want local time", got)
	}
}

func TestTorrentMatchStringStatuses(t *testing.T) {
	tests := []struct {
		status string
		label  string
	}{
		{"downloaded", "DONE"},
		{"downloading", "DL"},
		{"queued", "QD"},
		{"error", "ERR"},
		{"dead", "DEAD"},
		{"waiting_files_selection", "WAIT"},
	}
	for _, tt := range tests {
		torrent := models.Torrent{Status: tt.status, Added: time.Now()}
		got := torrentMatchString(torrent)
		if !contains(got, tt.label) {
			t.Errorf("status %q: expected label %q in %q", tt.status, tt.label, got)
		}
	}
}

func TestFilterTorrentsFuzzy(t *testing.T) {
	torrents := []models.Torrent{
		{ID: "1", Filename: "Big Buck Bunny", Status: "downloaded", Progress: 100, Bytes: 1024, Added: time.Now()},
		{ID: "2", Filename: "Sintel Movie", Status: "downloading", Progress: 50, Bytes: 2048, Added: time.Now()},
		{ID: "3", Filename: "Elephant Dream", Status: "error", Progress: 0, Bytes: 4096, Added: time.Now()},
	}

	for query, want := range map[string][]string{
		"bunny": {"1"}, "DONE": {"1"}, "movie": {"2"}, "xyz": {}, "": {"1", "2", "3"},
	} {
		m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
		m.mode, m.torrents = modeMain, torrents
		m, _ = uxRune(m, '/')
		for _, r := range query {
			m, _ = uxRune(m, r)
		}
		got := idsOf(m.visibleTorrents())
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("visible IDs for %q = %v, want %v", query, got, want)
		}
	}
}

func TestSlashEntersSearchMode(t *testing.T) {
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	m.mode = modeMain
	m.torrents = []models.Torrent{
		{ID: "a", Filename: "test", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
	}
	m.selectedIdx = 0

	updated, _ := m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	m = updated.(Model)
	if m.mode != modeSearch {
		t.Fatalf("mode = %q, want modeSearch after /", m.mode)
	}
	vis := m.visibleTorrents()
	if len(vis) != 1 {
		t.Fatalf("visible count = %d, want 1 (all results shown on search entry)", len(vis))
	}
}

func TestSlashPreservesQueryWhenFilterApplied(t *testing.T) {
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	m.mode = modeMain
	m.torrents = []models.Torrent{
		{ID: "a", Filename: "test", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
	}
	m.selectedIdx = 0
	m.filterApplied = true
	m.searchInput.SetValue("test")

	updated, _ := m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	m = updated.(Model)
	if m.mode != modeSearch {
		t.Fatalf("mode = %q, want modeSearch", m.mode)
	}
	if m.searchInput.Value() != "test" {
		t.Fatalf("searchInput value = %q, want 'test' (preserved)", m.searchInput.Value())
	}
}

func TestEscapeClearsFilter(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeSearch,
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{
			{ID: "a", Filename: "test", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		},
		filteredTorrents: []models.Torrent{
			{ID: "a", Filename: "test", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		},
		selectedIdx:   0,
		batchSelected: map[string]bool{},
	}
	m.searchInput.SetValue("test")

	updated, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = updated.(Model)
	if m.mode != modeMain {
		t.Fatalf("mode = %q, want modeMain after Esc", m.mode)
	}
	if m.filterApplied {
		t.Fatal("filterApplied should be false after Esc")
	}
	if m.searchInput.Value() != "" {
		t.Fatalf("searchInput value = %q, want empty after Esc", m.searchInput.Value())
	}
	if m.selectedIdx != 0 {
		t.Fatalf("selectedIdx = %d, want 0 after Esc", m.selectedIdx)
	}
}

func TestEnterKeepsFilter(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeSearch,
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{
			{ID: "a", Filename: "alpha test", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
			{ID: "b", Filename: "beta file", Added: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)},
		},
		filteredTorrents: []models.Torrent{
			{ID: "a", Filename: "alpha test", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		},
		selectedIdx:   0,
		batchSelected: map[string]bool{},
	}
	m.searchInput.SetValue("alpha")

	updated, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(Model)
	if m.mode != modeMain {
		t.Fatalf("mode = %q, want modeMain after Enter", m.mode)
	}
	if !m.filterApplied {
		t.Fatal("filterApplied should be true after Enter with query")
	}
	if m.searchInput.Value() != "alpha" {
		t.Fatalf("searchInput value = %q, want 'alpha'", m.searchInput.Value())
	}
	vis := m.visibleTorrents()
	if len(vis) != 1 || vis[0].ID != "a" {
		t.Fatalf("visible = %v, want [{a}]", vis)
	}
}

func TestEnterWithEmptyQueryClearsFilter(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeSearch,
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{
			{ID: "a", Filename: "test", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		},
		selectedIdx:   0,
		batchSelected: map[string]bool{},
	}
	m.searchInput.Reset()

	updated, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = updated.(Model)
	if m.mode != modeMain {
		t.Fatalf("mode = %q, want modeMain", m.mode)
	}
	if m.filterApplied {
		t.Fatal("filterApplied should be false with empty query")
	}
}

func TestSelectedIdxClampedAfterFilter(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeSearch,
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{
			{ID: "a", Filename: "alpha", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
			{ID: "b", Filename: "beta", Added: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)},
			{ID: "c", Filename: "gamma", Added: time.Date(2026, 4, 3, 0, 0, 0, 0, time.UTC)},
		},
		selectedIdx:   2,
		batchSelected: map[string]bool{},
	}
	m.searchInput.Reset()
	m.applyFilter()

	m.searchInput.SetValue("alpha")
	m.applyFilter()

	vis := m.visibleTorrents()
	if len(vis) != 1 {
		t.Fatalf("visible count = %d, want 1", len(vis))
	}
	if m.selectedIdx != 0 {
		t.Fatalf("selectedIdx = %d, want 0 (clamped)", m.selectedIdx)
	}
}

func TestFilteredResultsRespectSortOrder(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeSearch,
		sortColumn:    colName,
		sortAscending: true,
		torrents: []models.Torrent{
			{ID: "c", Filename: "charlie", Bytes: 30, Added: time.Date(2026, 4, 3, 0, 0, 0, 0, time.UTC)},
			{ID: "a", Filename: "alpha", Bytes: 10, Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
			{ID: "b", Filename: "bravo", Bytes: 20, Added: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)},
		},
		selectedIdx:   0,
		batchSelected: map[string]bool{},
	}
	m.searchInput.Reset()
	m.applyFilter()

	vis := m.visibleTorrents()
	if len(vis) != 3 {
		t.Fatalf("visible count = %d, want 3", len(vis))
	}
	if vis[0].ID != "a" || vis[1].ID != "b" || vis[2].ID != "c" {
		t.Fatalf("order = %v, want [a b c] (name ascending)", idsOf(vis))
	}
}

func TestVisibleTorrentsReturnsFullListWhenNoFilter(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:     modeMain,
		torrents: []models.Torrent{{ID: "a"}, {ID: "b"}},
	}
	vis := m.visibleTorrents()
	if len(vis) != 2 {
		t.Fatalf("visible count = %d, want 2", len(vis))
	}
}

func TestVisibleTorrentsReturnsFilteredList(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:             modeMain,
		filterApplied:    true,
		torrents:         []models.Torrent{{ID: "a"}, {ID: "b"}, {ID: "c"}},
		filteredTorrents: []models.Torrent{{ID: "a"}},
	}
	vis := m.visibleTorrents()
	if len(vis) != 1 || vis[0].ID != "a" {
		t.Fatalf("visible = %v, want [{a}]", vis)
	}
}

func contains(s, sub string) bool {
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestHighlightCharsNoIndices(t *testing.T) {
	got := highlightChars("hello", nil)
	if got != "hello" {
		t.Fatalf("got %q, want %q", got, "hello")
	}
}

func TestHighlightCharsWithIndices(t *testing.T) {
	got := highlightChars("hello", []int{0, 1})
	if want := matchHighlightSGR + "he" + ansi.ResetStyle + "llo"; got != want {
		t.Fatalf("highlight = %q, want %q", got, want)
	}
}

func TestFieldMatchIndices(t *testing.T) {
	torrent := models.Torrent{
		Filename: "Big Buck Bunny",
		Status:   "downloaded",
		Progress: 100,
		Bytes:    1024,
		Added:    time.Date(2026, 4, 15, 10, 30, 0, 0, time.UTC),
	}
	matchStr := torrentMatchString(torrent)
	filenameOffset := strings.Index(matchStr, "Big Buck Bunny")

	indices := []int{filenameOffset + 0, filenameOffset + 1, filenameOffset + 4}
	fm := fieldMatchIndices(torrent, indices)

	if len(fm[colName]) != 3 {
		t.Fatalf("name matches = %v, want 3 indices", fm[colName])
	}
	if fm[colName][0] != 0 || fm[colName][1] != 1 || fm[colName][2] != 4 {
		t.Fatalf("name local indices = %v, want [0 1 4]", fm[colName])
	}
	if len(fm[colStatus]) != 0 {
		t.Fatalf("status matches = %v, want none", fm[colStatus])
	}
}

func TestFilterTorrentsWithMatches(t *testing.T) {
	torrents := []models.Torrent{
		{ID: "1", Filename: "Big Buck Bunny", Status: "downloaded", Added: time.Now()},
		{ID: "2", Filename: "Sintel Movie", Status: "downloading", Added: time.Now()},
	}
	results := filterTorrentsWithMatches(torrents, "bunny")
	if len(results) != 1 {
		t.Fatalf("results = %d, want 1", len(results))
	}
	if results[0].torrent.ID != "1" {
		t.Fatalf("torrent ID = %q, want 1", results[0].torrent.ID)
	}
	if len(results[0].indices) == 0 {
		t.Fatal("expected non-empty match indices")
	}
}

func TestFilterTorrentsTerms(t *testing.T) {
	added := func(day, hour, minute int) time.Time {
		return time.Date(2026, 12, day, hour, minute, 0, 0, time.Local)
	}
	torrents := []models.Torrent{
		{ID: "fedora", Filename: "Fedora.Workstation.42.x86_64.iso", Status: "downloading", Progress: 67.3, Added: added(26, 7, 52)},
		{ID: "manjaro", Filename: "Manjaro.KDE.25.0.1-250316.Linux612.iso", Status: "downloaded", Progress: 100, Added: added(24, 15, 16)},
		{ID: "debian-old", Filename: "Debian.12.9.0.amd64.DVD-2.iso", Status: "downloaded", Progress: 100, Added: added(22, 1, 31)},
		{ID: "debian-new", Filename: "Debian.12.9.0.amd64.DVD-1.iso", Status: "downloaded", Progress: 100, Added: added(26, 12, 22)},
		{ID: "movie", Filename: "Película.1080p.mkv", Status: "downloaded", Progress: 100, Added: added(10, 8, 0)},
	}

	tests := []struct {
		query string
		want  []string
	}{
		{"26/12", []string{"fedora", "debian-new"}},
		{"26/12/2026", []string{"fedora", "debian-new"}},
		{"15:16", []string{"manjaro"}},
		{"1080", []string{"movie"}},
		{"27/12", nil},
		{"dbian", []string{"debian-old", "debian-new"}},
		{"debian 26/12", []string{"debian-new"}},
		{"26/12 debian", []string{"debian-new"}},
		{"manjaro 26/12", nil},
		{" 26/12 ", []string{"fedora", "debian-new"}},
		{" ", []string{"fedora", "manjaro", "debian-old", "debian-new", "movie"}},
	}
	for _, tt := range tests {
		var got []string
		for _, r := range filterTorrentsWithMatches(torrents, tt.query) {
			got = append(got, r.torrent.ID)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("filter %q = %v, want %v", tt.query, got, tt.want)
		}
	}
}

func TestFilterTermsHighlightTheirOwnFields(t *testing.T) {
	torrent := models.Torrent{
		Filename: "Película 26 ñu.mkv",
		Status:   "downloaded",
		Added:    time.Date(2026, 12, 26, 7, 52, 0, 0, time.Local),
	}
	// The date term comes first, so the merged indices must be reordered.
	results := filterTorrentsWithMatches([]models.Torrent{torrent}, "26/12 ñu")
	if len(results) != 1 {
		t.Fatalf("results = %d, want 1", len(results))
	}
	fm := fieldMatchIndices(torrent, results[0].indices)
	if want := []int{0, 1, 2, 3, 4}; !slices.Equal(fm[colAdded], want) {
		t.Errorf("date indices = %v, want %v", fm[colAdded], want)
	}
	nameStart := strings.Index(torrent.Filename, "ñu")
	if want := []int{nameStart, nameStart + len("ñ")}; !slices.Equal(fm[colName], want) {
		t.Errorf("name indices = %v, want %v", fm[colName], want)
	}
}

func TestSelectedSearchMatchDoesNotLeakANSICodes(t *testing.T) {
	torrent := models.Torrent{
		ID:       "1",
		Filename: "Big Buck Bunny",
		Status:   "downloaded",
		Added:    time.Date(2026, 4, 15, 10, 30, 0, 0, time.UTC),
	}
	matchStr := torrentMatchString(torrent)
	filenameOffset := strings.Index(matchStr, torrent.Filename)
	if filenameOffset < 0 {
		t.Fatalf("match string %q missing filename", matchStr)
	}

	row := renderTableRow(torrent, tableColumns(100, false), []int{filenameOffset}, true)
	plain := ansi.Strip(row)
	if strings.Contains(plain, "38;5;") || strings.Contains(plain, "48;5;") {
		t.Fatalf("rendered row leaked ANSI parameters: %q", plain)
	}
	if !strings.Contains(plain, torrent.Filename) {
		t.Fatalf("rendered row = %q, want filename %q", plain, torrent.Filename)
	}
}

func TestApplyFilterPopulatesMatchMap(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeSearch,
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{
			{ID: "a", Filename: "alpha test", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
			{ID: "b", Filename: "beta file", Added: time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)},
		},
		selectedIdx: 0,
	}
	m.searchInput = NewModel(Dependencies{Runtime: newTestRuntime(t)}).searchInput
	m.searchInput.SetValue("alpha")
	m.applyFilter()

	if m.filterMatches == nil {
		t.Fatal("filterMatches should not be nil with active query")
	}
	if len(m.filterMatches["a"]) == 0 {
		t.Fatal("torrent 'a' should have match indices")
	}
	if _, ok := m.filterMatches["b"]; ok {
		t.Fatal("torrent 'b' should not be in filterMatches (not matched)")
	}
}

func TestApplyFilterClearsMatchMapOnEmptyQuery(t *testing.T) {
	m := Model{runtime: newTestRuntime(t),
		mode:          modeSearch,
		sortColumn:    colAdded,
		sortAscending: false,
		torrents: []models.Torrent{
			{ID: "a", Filename: "alpha test", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		},
		selectedIdx: 0,
	}
	m.searchInput = NewModel(Dependencies{Runtime: newTestRuntime(t)}).searchInput
	m.searchInput.Reset()
	m.applyFilter()

	if m.filterMatches != nil {
		t.Fatal("filterMatches should be nil with empty query")
	}
}

func TestSearchTypingJKDoesNotNavigate(t *testing.T) {
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	m.mode = modeMain
	m.torrents = []models.Torrent{{ID: "a", Filename: "alpha", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)}}
	m.selectedIdx = 0

	updated, _ := m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	m = updated.(Model)

	if m.searchInput.Value() != "jk" {
		t.Fatalf("searchInput value = %q, want jk", m.searchInput.Value())
	}
	if m.selectedIdx != 0 {
		t.Fatalf("selectedIdx = %d, want 0", m.selectedIdx)
	}
}

func TestSearchQuestionMarkStaysInInput(t *testing.T) {
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	m.mode = modeMain
	m.torrents = []models.Torrent{{ID: "a", Filename: "alpha", Added: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)}}

	updated, _ := m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	m = updated.(Model)

	if m.helpVisible {
		t.Fatal("help overlay should not open while search input is focused")
	}
	if m.searchInput.Value() != "?" {
		t.Fatalf("searchInput value = %q, want ?", m.searchInput.Value())
	}
}

func idsOf(torrents []models.Torrent) []string {
	ids := make([]string, len(torrents))
	for i, t := range torrents {
		ids[i] = t.ID
	}
	return ids
}
