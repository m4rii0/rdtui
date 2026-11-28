package tui

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/m4rii0/rdtui/internal/app"
	"github.com/m4rii0/rdtui/internal/auth"
	"github.com/m4rii0/rdtui/internal/debug"
	"github.com/m4rii0/rdtui/pkg/models"
)

type rejectedPrivateToken struct {
	AuthService
	submitted string
}

func (s *rejectedPrivateToken) AuthenticateWithToken(_ context.Context, token string, _ bool) (*models.AuthSession, error) {
	s.submitted = token
	return nil, errors.New("provider rejected " + token)
}

func TestPrivateTokenEntryAndDiagnostics(t *testing.T) {
	const typed, pasted, clipboard = "雪魚", "PASTE-PRIVATE-5921", "CLIPBOARD-PRIVATE-7142"
	if os.Getenv("RDTUI_PRIVATE_INPUT_TEST") == "" {
		// Init owns a process-wide file. Run the interactive sequence in its
		// own process so later tests cannot append to this test's log.
		cache := t.TempDir()
		t.Setenv("HOME", cache)
		t.Setenv("XDG_CACHE_HOME", cache)
		t.Setenv("LocalAppData", cache)
		t.Setenv("RDTUI_DEBUG", "1")
		t.Setenv("RDTUI_PRIVATE_INPUT_TEST", "1")
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestPrivateTokenEntryAndDiagnostics$")
		if runtime.GOOS == "linux" {
			// Atotto selects xclip during package init. Give the existing test
			// child a controlled clipboard without touching the host clipboard.
			t.Setenv("PATH", cache)
			t.Setenv("WAYLAND_DISPLAY", "")
			t.Setenv("RDTUI_TEST_CLIPBOARD", clipboard)
			if err := os.WriteFile(filepath.Join(cache, "xclip"), []byte("#!/bin/sh\nprintf '%s' \"$RDTUI_TEST_CLIPBOARD\"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("token input failed: %v\n%s", err, output)
		}
		dir, err := os.UserCacheDir()
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dir, "rdtui", "debug.log"))
		if err != nil {
			t.Fatal(err)
		}
		log := string(data)
		if len(data) == 0 || strings.ContainsAny(log, typed) || strings.Contains(log, pasted) || strings.Contains(log, clipboard) {
			t.Fatal("expected private input diagnostics without any token characters")
		}
		return
	}
	debug.Init()
	auth := &rejectedPrivateToken{}
	m := NewModel(Dependencies{Auth: auth, Runtime: newTestRuntime(t)})
	m.mode, m.width, m.height = modeAuthChoice, 120, 30
	m, _ = uxRune(m, 't')
	for _, r := range typed {
		m, _ = uxRune(m, r)
		if strings.ContainsAny(ansi.Strip(renderView(m)), typed) {
			t.Fatal("typed token character was visible")
		}
	}
	paste, _ := m.Update(tea.PasteMsg{Content: pasted})
	m = paste.(Model)
	if strings.Contains(ansi.Strip(renderView(m)), pasted) {
		t.Fatal("pasted token was visible")
	}
	wantToken := typed + pasted
	var delayedClipboard tea.Cmd
	if runtime.GOOS == "linux" {
		ctrlV := tea.KeyPressMsg{Code: 'v', Mod: tea.ModCtrl}
		var read tea.Cmd
		m, read = uxPress(m, ctrlV)
		if read == nil {
			t.Fatal("Ctrl+V did not request a clipboard read")
		}
		delivered, _ := m.Update(read())
		m = delivered.(Model)
		wantToken += clipboard
		if strings.Contains(ansi.Strip(renderView(m)), clipboard) {
			t.Fatal("Ctrl+V exposed the clipboard content")
		}
		m, delayedClipboard = uxPress(m, ctrlV)
		if delayedClipboard == nil {
			t.Fatal("second Ctrl+V did not request a clipboard read")
		}
	}
	m, submit := uxPress(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	rejected, _ := m.Update(submit())
	m = rejected.(Model)
	if auth.submitted != wantToken || m.mode != modeTokenInput || m.errText == "" || strings.Contains(ansi.Strip(renderView(m)), pasted) {
		t.Fatal("submission was corrupted or failed to keep input private")
	}
	m, _ = uxPress(m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.input.Value() != "" || m.mode != modeAuthChoice {
		t.Fatal("cancel retained private field")
	}
	loggedIn, _ := m.Update(authMsg{session: &models.AuthSession{User: models.User{Username: "test"}}})
	url, _ := loggedIn.(Model).handleShortcutAction(actionOpenURLInput)
	if delayedClipboard != nil {
		url, _ = url.Update(delayedClipboard())
		if url.(Model).input.Value() != "" {
			t.Fatal("late private clipboard read was delivered to URL input")
		}
	}
	url, _ = url.Update(tea.PasteMsg{Content: "https://example.test/visible"})
	if !strings.Contains(ansi.Strip(renderView(url.(Model))), "https://example.test/visible") {
		t.Fatal("ordinary URL input did not restore normal echo")
	}
}

type authSnapshot models.AuthSession

func (snapshot authSnapshot) Snapshot() models.AuthSession { return models.AuthSession(snapshot) }

func TestSessionRecoveryObservesStandaloneTransfer(t *testing.T) {
	session := &models.AuthSession{Method: models.AuthMethodToken, User: models.User{Username: "replacement"}}
	for _, login := range []tea.Msg{
		bootstrapMsg{session: session}, authMsg{session: session}, devicePollMsg{session: session},
		bootstrapMsg{err: auth.ErrSessionReplaced}, authMsg{err: auth.ErrSessionReplaced}, devicePollMsg{err: auth.ErrSessionReplaced},
	} {
		ref := app.DownloadRef{Generation: 3, GID: "active"}
		transfer := models.ManagedDownload{GID: ref.GID, Filename: "movie", Status: models.ManagedDownloadStatusActive}
		downloads := &downloadOnlyFake{ref: ref, current: app.DownloadSnapshot{Ref: ref, Download: transfer}}
		m := NewModel(Dependencies{Downloads: downloads, Torrents: &bulkFileSelectionTestService{}, Runtime: newTestRuntime(t)})
		m.mode = modeDownload
		m.showTransfer(ref, transfer)
		_ = m.pollDownload()
		rejected, _ := m.Update(torrentsMsg{err: auth.ErrNoValidCredentials})
		m = rejected.(Model)
		if m.mode != modeAuthChoice {
			t.Fatal("rejection did not suspend observation")
		}
		m.authState = authSnapshot(*session)
		m = applySessionRefresh(m, login)
		if view := ansi.Strip(renderView(m)); !strings.Contains(view, "complete · movie") || downloads.prepared != (app.PreparedDownload{}) {
			t.Fatalf("%T did not show the retained transfer as complete without restarting it:\n%s", login, view)
		}
	}
}

func TestSupersededLoginWithoutActiveSessionPromptsAgain(t *testing.T) {
	m := NewModel(Dependencies{
		Runtime: newTestRuntime(t), AuthState: authSnapshot{Method: models.AuthMethodNone},
	})
	m.mode = modeAuthChoice
	m, _ = uxRune(m, 't')
	m.input.SetValue("stale private credential")
	m.session = &models.AuthSession{Method: models.AuthMethodToken}
	m.loading = true
	updated, cmd := m.Update(authMsg{err: auth.ErrSessionReplaced})
	m = updated.(Model)
	if cmd != nil || m.mode != modeAuthChoice || !strings.Contains(renderView(m), "sign in again") {
		t.Fatalf("superseded login did not prompt again: %s", renderView(m))
	}
	m, _ = uxRune(m, 't')
	if m.mode != modeTokenInput || m.input.Value() != "" {
		t.Fatal("replacement token prompt retained the old private credential")
	}
}

func TestAuthErrorsDoNotExposeCredentialDetails(t *testing.T) {
	const echoedSecret = "echoed-credential"
	cause := errors.New(echoedSecret)
	saveErr := &auth.CredentialPersistenceError{Err: cause}
	for _, tc := range []struct {
		mode mode
		msg  tea.Msg
		want string
	}{
		{modeStarting, bootstrapMsg{err: &auth.CredentialLoadError{Err: cause}}, "Could not restore"},
		{modeStarting, bootstrapMsg{err: cause}, "Could not restore"},
		{modeStarting, bootstrapMsg{err: saveErr}, "not been saved"},
		{modeTokenInput, authMsg{err: saveErr}, "Could not save"},
		{modeAuthChoice, deviceStartMsg{err: cause}, "Could not start"},
		{modeDeviceAuth, devicePollMsg{err: cause}, "Device authentication failed"},
		{modeDeviceAuth, devicePollMsg{err: saveErr}, "not been saved"},
	} {
		m := NewModel(Dependencies{Runtime: newTestRuntime(t)})
		m.mode, m.width, m.height = tc.mode, 120, 30
		updated, _ := m.Update(tc.msg)
		if view := renderView(updated.(Model)); !strings.Contains(view, tc.want) || strings.Contains(view, echoedSecret) {
			t.Errorf("%T exposed the credential or hid the failure:\n%s", tc.msg, view)
		}
	}
}

type cancelingService struct {
	AuthService
	entered chan struct{}
	calls   atomic.Int32
}

func (s *cancelingService) Bootstrap(ctx context.Context) (*models.AuthSession, error) {
	s.calls.Add(1)
	close(s.entered)
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestQuitCancelsOutstandingCommand(t *testing.T) {
	runtime := newTestRuntime(t)
	service := &cancelingService{entered: make(chan struct{})}
	m := NewModel(Dependencies{Auth: service, Runtime: runtime})
	queued := bootstrapCmd(t.Context(), runtime, service)
	done := make(chan tea.Msg, 1)
	go func() { done <- bootstrapCmd(t.Context(), runtime, service)() }()
	select {
	case <-service.entered:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	_, quit := m.handleShortcutAction(actionQuit)
	if _, ok := quit().(tea.QuitMsg); !ok {
		t.Fatal("quit command missing")
	}
	select {
	case msg := <-done:
		if !errors.Is(msg.(bootstrapMsg).err, context.Canceled) {
			t.Fatal(msg)
		}
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	late := queued().(operationErrorMsg)
	if !errors.Is(late.err, app.ErrClosed) {
		t.Fatal(late.err)
	}
	if service.calls.Load() != 1 {
		t.Fatal("request admitted after stop")
	}
}

type bootstrapRetryService struct {
	AuthService
	entered chan context.Context
	release chan struct{}
}

func (s *bootstrapRetryService) Bootstrap(ctx context.Context) (*models.AuthSession, error) {
	s.entered <- ctx
	select {
	case <-s.release:
	case <-ctx.Done():
	}
	// Deliberately return a late success even after cancellation: the feature
	// generation, not transport cooperation, must protect the replacement screen.
	return &models.AuthSession{User: models.User{Username: "obsolete"}}, nil
}

func TestBootstrapRetrySupersededByTokenEntry(t *testing.T) {
	r := newTestRuntime(t)
	s := &bootstrapRetryService{entered: make(chan context.Context, 1), release: make(chan struct{})}
	m := NewModel(Dependencies{Runtime: r, Auth: s})
	updated, _ := m.Update(bootstrapMsg{err: &auth.CredentialPersistenceError{Err: os.ErrPermission}})
	m = updated.(Model)
	updated, cmd := m.Update(tea.KeyPressMsg{Code: 'r'})
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("missing bootstrap retry")
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	ctx := <-s.entered
	updated, _ = m.Update(tea.KeyPressMsg{Code: 't'})
	m = updated.(Model)
	if ctx.Err() == nil {
		t.Fatal("replacement authentication did not cancel bootstrap retry")
	}
	close(s.release)
	updated, next := m.Update(<-done)
	m = updated.(Model)
	if m.mode != modeTokenInput || m.session != nil || m.retryBootstrap || next != nil {
		t.Fatal("obsolete bootstrap replaced token entry")
	}
}
