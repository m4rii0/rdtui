package tui

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestFilepathBase(t *testing.T) {
	for _, tt := range []struct{ path, want string }{
		{"", ""},
		{"file.torrent", "file.torrent"},
		{"/dir/file.torrent", "file.torrent"},
		{`C:\dir\file.torrent`, "file.torrent"},
		{`C:\dir/sub\file.torrent`, "file.torrent"},
		{"/dir/", ""},
		{`C:\dir\`, ""},
		{"/", ""},
	} {
		t.Run(tt.path, func(t *testing.T) {
			if got := filepathBase(tt.path); got != tt.want {
				t.Errorf("filepathBase(%q) = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
}

func TestBrowserSortsDirectoriesBeforeTorrentFiles(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"z-dir", "A-dir"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"a.torrent", "B.torrent", "ignored.txt", ".hidden.torrent"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b := newFileBrowser(dir)
	msg := b.readDirCmd()().(browserReadDirMsg)
	if msg.err != nil {
		t.Fatal(msg.err)
	}
	b.handleReadDir(msg)
	want := []string{"..", "A-dir", "z-dir", "a.torrent", "B.torrent"}
	var names []string
	for _, entry := range b.Entries {
		names = append(names, entry.Name)
	}
	if !slices.Equal(names, want) {
		t.Errorf("directory entries = %v, want %v", names, want)
	}
	if cmd := b.startEditing(); cmd != nil {
		t.Fatal("editing requested a second read of the listed directory")
	}
	names = nil
	for _, entry := range b.editCompletions {
		names = append(names, entry.Name)
	}
	if !slices.Equal(names, want[1:]) {
		t.Errorf("completions = %v, want %v", names, want[1:])
	}
}

func TestBrowserCompletesDirectorySymlinkFromListedSnapshot(t *testing.T) {
	dir := t.TempDir()
	target := t.TempDir()
	link := filepath.Join(dir, "Linked")
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("directory symlink unavailable: %v", err)
		}
		t.Fatal(err)
	}
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	m.mode, m.browser = modeFileBrowser, newFileBrowser(dir)
	read := m.browser.readDirCmd()
	updated, _ := m.Update(read())
	m = updated.(Model)
	if entries := m.browser.Entries; len(entries) != 2 || entries[1].Path != link || !entries[1].IsDir {
		t.Fatalf("symlink missing from directory list: %+v", entries)
	}
	m, _ = uxRune(m, '/')
	m, _ = uxRune(m, 'l')
	if entries := m.browser.editCompletions; len(entries) != 1 || entries[0].Path != link || !entries[0].IsDir {
		t.Fatalf("symlink missing from prefix matches: %+v", entries)
	}
	m, read = uxPress(m, tea.KeyPressMsg{Code: tea.KeyTab})
	if read == nil || len(m.browser.editCompletions) != 0 {
		t.Fatal("completing a directory did not request its entries asynchronously")
	}
	if err := os.WriteFile(filepath.Join(target, "late.torrent"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	updated, _ = m.Update(read())
	if entries := updated.(Model).browser.editCompletions; len(entries) != 1 || entries[0].Name != "late.torrent" {
		t.Fatalf("completion used entries from before the read command: %+v", entries)
	}
}

func TestBrowserOlderReadCannotHideNewEntries(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".hidden.torrent"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	m.mode, m.browser = modeFileBrowser, newFileBrowser(dir)
	older := m.browser.readDirCmd()()
	m, newer := uxRune(m, 'H')
	updated, _ := m.Update(newer())
	updated, _ = updated.(Model).Update(older)
	m, _ = uxRune(updated.(Model), '/')
	if entries := m.browser.Entries; len(entries) != 2 || entries[1].Name != ".hidden.torrent" {
		t.Fatalf("older result replaced the latest list: %+v", entries)
	}
	if entries := m.browser.editCompletions; len(entries) != 1 || entries[0].Name != ".hidden.torrent" {
		t.Fatalf("older result replaced the latest completions: %+v", entries)
	}
}

func TestBrowserRereadIgnoresOlderResultWithSameOptions(t *testing.T) {
	dir := t.TempDir()
	b := newFileBrowser(dir)
	old := b.readDirCmd()().(browserReadDirMsg)
	if err := os.WriteFile(filepath.Join(dir, "new.torrent"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	b.handleReadDir(b.readDirCmd()().(browserReadDirMsg))
	b.handleReadDir(old)
	if len(b.Entries) != 2 || b.Entries[1].Name != "new.torrent" {
		t.Fatalf("stale result superseded a reread: %+v", b.Entries)
	}
}

func TestBrowserCtrlAOnlyTogglesVisibleFiles(t *testing.T) {
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	m.mode = modeFileBrowser
	other := filepath.Join("A", "one.torrent")
	visible := filepath.Join("B", "two.torrent")
	subdir := filepath.Join("B", "subdir")
	m.browser = fileBrowserState{
		CurrentDir: "B",
		Entries:    []browserEntry{{Path: subdir, IsDir: true}, {Path: visible}},
		Selected:   map[string]struct{}{other: {}},
	}
	ctrlA := tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl}
	m, _ = uxPress(m, ctrlA)
	if got := browserImportablePaths(m.browser); !slices.Equal(got, []string{other, visible}) {
		t.Fatalf("selected for import after Ctrl+A = %v, want both files", got)
	}
	if _, selected := m.browser.Selected[subdir]; selected {
		t.Fatal("Ctrl+A selected a directory")
	}
	m, _ = uxPress(m, ctrlA)
	if got := browserImportablePaths(m.browser); !slices.Equal(got, []string{other}) {
		t.Fatalf("selected for import after a second Ctrl+A = %v, want only %s", got, other)
	}
}

func TestBrowserCtrlAIgnoresPreviousDirectoryWhileLoadingAndOnError(t *testing.T) {
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	m.mode = modeFileBrowser
	dir := t.TempDir()
	nextDir := filepath.Join(dir, "missing")
	previous := filepath.Join(dir, "previous.torrent")
	other := filepath.Join(dir, "elsewhere", "selected.torrent")
	m.browser = fileBrowserState{
		CurrentDir: dir,
		Entries:    []browserEntry{{Path: nextDir, IsDir: true}, {Path: previous}},
		Selected:   map[string]struct{}{other: {}},
	}
	m, read := uxPress(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if read == nil {
		t.Fatal("opening the next directory did not start a read")
	}
	ctrlA := tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl}
	m, _ = uxPress(m, ctrlA)
	if got := browserImportablePaths(m.browser); !slices.Equal(got, []string{other}) {
		t.Fatalf("Ctrl+A during directory load changed the import selection: %v", got)
	}
	msg := read().(browserReadDirMsg)
	if msg.err == nil {
		t.Fatal("reading the missing directory succeeded")
	}
	updated, _ := m.Update(msg)
	m, _ = uxPress(updated.(Model), ctrlA)
	if got := browserImportablePaths(m.browser); !slices.Equal(got, []string{other}) {
		t.Fatalf("Ctrl+A after a directory error changed the import selection: %v", got)
	}
}

func TestBrowserPathConfirmationRetriesFailedRead(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "not-yet-created")
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	m.mode, m.browser = modeFileBrowser, newFileBrowser(dir)
	m, read := uxRune(m, '/')
	failed := read().(browserReadDirMsg)
	if failed.err == nil {
		t.Fatal("fixture unexpectedly read the missing directory")
	}
	updated, _ := m.Update(failed)
	m = updated.(Model)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "found.torrent"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	m, retry := uxPress(m, enter)
	if retry == nil {
		t.Fatal("confirmation reused a completed directory read failure")
	}
	m, duplicate := uxPress(m, enter)
	if duplicate != nil {
		t.Fatal("confirmation restarted an in-flight retry")
	}
	updated, _ = m.Update(retry())
	m, duplicate = uxPress(updated.(Model), enter)
	if duplicate != nil || m.browser.Err != "" || len(m.browser.Entries) != 2 || m.browser.Entries[1].Name != "found.torrent" {
		t.Fatalf("confirmation did not reuse the successful read: error=%q entries=%v", m.browser.Err, m.browser.Entries)
	}
}

func TestBrowserCompletionKeysWaitForDirectoryRead(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "ready.torrent")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	m.mode, m.browser = modeFileBrowser, newFileBrowser(dir)
	m, read := uxRune(m, '/')
	updated, _ := m.Update(tea.PasteMsg{Content: "ready.torrent"})
	m = updated.(Model)
	if m.browser.pathInput.Value() != file || read == nil {
		t.Fatalf("fixture did not start a read for %q", m.browser.pathInput.Value())
	}
	for _, key := range []rune{tea.KeyTab, tea.KeyUp, tea.KeyDown, tea.KeyEnter} {
		var cmd tea.Cmd
		m, cmd = uxPress(m, tea.KeyPressMsg{Code: key})
		if cmd != nil || !m.browser.EditingPath || len(m.browser.Selected) != 0 || m.browser.pathInput.Value() != file {
			t.Fatalf("key %v acted on a pending directory read", key)
		}
	}
	updated, _ = m.Update(read())
	m, _ = uxPress(updated.(Model), tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.browser.EditingPath || !slices.Equal(browserImportablePaths(m.browser), []string{file}) {
		t.Fatalf("ready completion did not select %q", file)
	}
}

func TestBrowserClipboardReplyIsScopedToPathEdit(t *testing.T) {
	dir := t.TempDir()
	m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
	m.mode, m.browser = modeFileBrowser, newFileBrowser(dir)
	m, _ = uxRune(m, '/')
	delayed := browserEditInputMsg{session: m.browser.editSession, msg: tea.PasteMsg{Content: "first-edit.torrent"}}
	m, _ = uxPress(m, tea.KeyPressMsg{Code: tea.KeyEscape})
	m, _ = uxRune(m, '/')
	before := m.browser.pathInput.Value()
	updated, cmd := m.Update(delayed)
	m = updated.(Model)
	if cmd != nil || m.browser.pathInput.Value() != before {
		t.Fatalf("old clipboard result changed the next edit: %q", m.browser.pathInput.Value())
	}
	updated, _ = m.Update(browserEditInputMsg{session: m.browser.editSession, msg: tea.PasteMsg{Content: "current.torrent"}})
	if got := updated.(Model).browser.pathInput.Value(); got != filepath.Join(dir, "current.torrent") {
		t.Fatalf("current clipboard result was not applied: %q", got)
	}
}
