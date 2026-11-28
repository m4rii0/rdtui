package auth

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/m4rii0/rdtui/internal/config"
	"github.com/m4rii0/rdtui/internal/realdebrid"
	"github.com/m4rii0/rdtui/pkg/models"
)

func TestBootstrapPrefersConfiguredPrivateToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer config-token":
			_, _ = io.WriteString(w, `{"id":1,"username":"token-user","email":"t@example.com","points":0,"locale":"en","avatar":"","type":"premium","premium":1,"expiration":"2030-01-01T00:00:00Z"}`)
		case "Bearer device-token":
			_, _ = io.WriteString(w, `{"id":2,"username":"device-user","email":"d@example.com","points":0,"locale":"en","avatar":"","type":"premium","premium":1,"expiration":"2030-01-01T00:00:00Z"}`)
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"Bad token"}`)
		}
	}))
	defer server.Close()

	store := config.NewStoreAt(filepath.Join(t.TempDir(), "rdtui"))
	cfg := config.Config{PrivateToken: "config-token", APIBaseURL: server.URL, OAuthBaseURL: server.URL}
	if err := store.SaveConfig(cfg); err != nil {
		t.Fatalf("SaveConfig() error = %v", err)
	}
	if err := store.SaveDeviceCredentials(models.DeviceCredentials{AccessToken: "device-token", ClientID: "cid", ClientSecret: "secret", RefreshToken: "refresh", ExpiresAt: time.Now().Add(1 * time.Hour)}); err != nil {
		t.Fatalf("SaveDeviceCredentials() error = %v", err)
	}

	prefs, err := config.NewRepository(store, config.Overrides{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deps := sessionDependencies(t, store, realdebrid.NewClient("", server.URL, server.URL))
	deps.Preferences = prefs
	deps.Validate = func(ctx context.Context, token string) (models.User, error) {
		return realdebrid.NewClient(token, server.URL, server.URL).User(ctx)
	}
	manager := NewManager(deps)
	session, err := manager.Bootstrap(t.Context())
	if err != nil {
		t.Fatalf("Bootstrap() error = %v", err)
	}
	if session.Method != models.AuthMethodToken {
		t.Fatalf("method = %s, want token", session.Method)
	}
	if session.User.Username != "token-user" {
		t.Fatalf("username = %q, want token-user", session.User.Username)
	}
}

func TestDeviceRecoveryDoesNotChangePrivateTokenPrecedenceOnRestart(t *testing.T) {
	store := config.NewStoreAt(t.TempDir())
	if err := store.SaveConfig(config.Config{PrivateToken: "saved"}); err != nil {
		t.Fatal(err)
	}
	oauth := &sessionOAuth{exchange: func(context.Context, string, string, string) (models.DeviceCredentials, error) {
		return deviceCredentials(time.Now(), time.Hour), nil
	}}
	start := func(override string) *Manager {
		prefs, err := config.NewRepository(store, config.Overrides{PrivateToken: override}, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		deps := sessionDependencies(t, store, oauth)
		deps.Preferences = prefs
		return NewManager(deps)
	}
	current := start("environment")
	first, err := current.Bootstrap(t.Context())
	if err != nil || first.User.Username != "environment" {
		t.Fatalf("startup: %+v, %v", first, err)
	}
	if !current.RejectToken("environment") {
		t.Fatal("expected to reject active session")
	}
	device, err := current.CompleteDeviceFlow(t.Context(), models.DeviceCode{DeviceCode: "code"})
	if err != nil || device.Method != models.AuthMethodDevice || device.Token != "" {
		t.Fatalf("device recovery: %+v, %v", device, err)
	}
	for _, tc := range []struct{ override, want string }{{"environment", "environment"}, {"", "saved"}} {
		session, err := start(tc.override).Bootstrap(t.Context())
		if err != nil || session.User.Username != tc.want || session.Method != models.AuthMethodToken || session.Token != "" {
			t.Fatalf("restart with override %q: %+v, %v", tc.override, session, err)
		}
	}
	if err := current.ClearPrivateToken(); err != nil {
		t.Fatal(err)
	}
	session, err := start("").Bootstrap(t.Context())
	if err != nil || session.Method != models.AuthMethodDevice || session.User.Username != "device" || session.Token != "" {
		t.Fatalf("restart without private tokens: %+v, %v", session, err)
	}
}

func TestInvalidOAuthSuccessNeverOverwritesAuthFile(t *testing.T) {
	for _, stage := range []string{"refresh", "exchange"} {
		for _, body := range []string{
			`{}`,
			`{"access_token":"new","refresh_token":"new-refresh","expires_in":0}`,
			`{"access_token":"abc,def","refresh_token":"new-refresh","expires_in":3600}`,
		} {
			t.Run(stage+"/"+body, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/device/credentials":
						_, _ = io.WriteString(w, `{"client_id":"client","client_secret":"secret"}`)
					case "/token":
						_, _ = io.WriteString(w, body)
					default:
						t.Errorf("unexpected request %s", r.URL.Path)
					}
				}))
				defer server.Close()
				store := config.NewStoreAt(t.TempDir())
				if err := store.SaveDeviceCredentials(deviceCredentials(time.Now(), -time.Minute)); err != nil {
					t.Fatal(err)
				}
				before, err := os.ReadFile(store.AuthPath())
				if err != nil {
					t.Fatal(err)
				}
				m := NewManager(sessionDependencies(t, store, realdebrid.NewClient("", server.URL, server.URL)))
				if stage == "refresh" {
					_, err = m.Bootstrap(t.Context())
				} else {
					if _, err := m.AuthenticateWithToken(t.Context(), "active", false); err != nil {
						t.Fatal(err)
					}
					_, err = m.CompleteDeviceFlow(t.Context(), models.DeviceCode{DeviceCode: "code"})
					if m.Snapshot().User.Username != "active" {
						t.Fatal("invalid exchange displaced active session")
					}
				}
				if !errors.Is(err, realdebrid.ErrInvalidOAuthResponse) || errors.Is(err, ErrNoValidCredentials) {
					t.Fatalf("invalid response misclassified: %v", err)
				}
				after, err := os.ReadFile(store.AuthPath())
				if err != nil || !bytes.Equal(before, after) {
					t.Fatalf("auth.json changed: %v", err)
				}
			})
		}
	}
}
