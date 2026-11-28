package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/m4rii0/rdtui/internal/realdebrid"
	"github.com/m4rii0/rdtui/pkg/models"
)

type sessionOAuth struct {
	refresh       func(context.Context, string, string, string) (models.DeviceCredentials, error)
	exchange      func(context.Context, string, string, string) (models.DeviceCredentials, error)
	refreshCalls  atomic.Int32
	exchangeCalls atomic.Int32
}

func (o *sessionOAuth) StartDeviceAuth(context.Context, string) (models.DeviceCode, error) {
	return models.DeviceCode{DeviceCode: "device-code"}, nil
}
func (o *sessionOAuth) PollDeviceCredentials(context.Context, string, string) (string, string, error) {
	return "client", "secret", nil
}
func (o *sessionOAuth) ExchangeDeviceToken(ctx context.Context, id, secret, code string) (models.DeviceCredentials, error) {
	o.exchangeCalls.Add(1)
	return o.exchange(ctx, id, secret, code)
}
func (o *sessionOAuth) RefreshToken(ctx context.Context, id, secret, token string) (models.DeviceCredentials, error) {
	o.refreshCalls.Add(1)
	return o.refresh(ctx, id, secret, token)
}

type sessionStore struct {
	mu      sync.Mutex
	creds   *models.DeviceCredentials
	loadErr error
	saveErr error
	saves   int
}

func (s *sessionStore) LoadDeviceCredentials() (*models.DeviceCredentials, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.creds == nil {
		return nil, s.loadErr
	}
	return new(*s.creds), s.loadErr
}
func (s *sessionStore) SaveDeviceCredentials(c models.DeviceCredentials) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saves++
	if s.saveErr != nil {
		return s.saveErr
	}
	s.creds = new(c)
	return nil
}

type sessionPreferences struct {
	token   string
	saveErr error
}

func (p *sessionPreferences) EffectivePrivateToken() string { return p.token }
func (p *sessionPreferences) SavePrivateToken(token string) error {
	if p.saveErr != nil {
		return p.saveErr
	}
	p.token = token
	return nil
}

func deviceCredentials(now time.Time, remaining time.Duration) models.DeviceCredentials {
	return models.DeviceCredentials{ClientID: "client", ClientSecret: "secret", AccessToken: "device", RefreshToken: "refresh", TokenType: "Bearer", CreatedAt: now, ExpiresAt: now.Add(remaining)}
}

func sessionDependencies(t *testing.T, store CredentialStore, oauth OAuthClient) SessionDependencies {
	t.Helper()
	root, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		cleanup, stop := context.WithTimeout(context.Background(), time.Second)
		defer stop()
		select {
		case <-done:
		case <-cleanup.Done():
			t.Error("session workers failed to stop")
		}
	})
	return SessionDependencies{
		Root: root,
		Spawn: func(ctx context.Context, fn func(context.Context)) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			wg.Go(func() { fn(ctx) })
			return nil
		},
		OAuth: oauth, Credentials: store, Preferences: &sessionPreferences{}, Now: time.Now,
		Validate: func(_ context.Context, token string) (models.User, error) { return models.User{Username: token}, nil },
	}
}

func TestRefreshAtOneMinuteBoundary(t *testing.T) {
	for _, tc := range []struct {
		name      string
		remaining time.Duration
		want      string
		refreshes int32
	}{
		{"61 seconds", 61 * time.Second, "device", 0}, {"60 seconds", time.Minute, "rotated", 1}, {"expired", -time.Second, "rotated", 1}, {"missing access", time.Hour, "rotated", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			creds := deviceCredentials(now, tc.remaining)
			if tc.name == "missing access" {
				creds.AccessToken = ""
			}
			store := &sessionStore{creds: &creds}
			oauth := &sessionOAuth{refresh: func(_ context.Context, id, secret, token string) (models.DeviceCredentials, error) {
				if id != "client" || secret != "secret" || token != "refresh" {
					t.Error("incorrect refresh credentials")
				}
				c := deviceCredentials(now, time.Hour)
				c.AccessToken = "rotated"
				return c, nil
			}}
			deps := sessionDependencies(t, store, oauth)
			deps.Now = func() time.Time { return now }
			m := NewManager(deps)
			if _, err := m.Bootstrap(t.Context()); err != nil {
				t.Fatal(err)
			}
			if token, err := m.Token(t.Context()); err != nil || token != tc.want {
				t.Fatalf("Token = %q, %v", token, err)
			}
			if oauth.refreshCalls.Load() != tc.refreshes {
				t.Fatal("wrong refresh boundary")
			}
			if m.Snapshot().Token != "" {
				t.Fatal("snapshot exposed bearer token")
			}
		})
	}
}

func TestConcurrentRefreshCoalesced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		c := deviceCredentials(now, time.Hour)
		release := make(chan struct{})
		o := &sessionOAuth{refresh: func(ctx context.Context, _, _, _ string) (models.DeviceCredentials, error) {
			select {
			case <-release:
				c := deviceCredentials(now, time.Hour)
				c.AccessToken = "rotated"
				return c, nil
			case <-ctx.Done():
				return models.DeviceCredentials{}, ctx.Err()
			}
		}}
		d := sessionDependencies(t, &sessionStore{creds: &c}, o)
		d.Now = func() time.Time { return now }
		m := NewManager(d)
		if _, err := m.Bootstrap(t.Context()); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Hour)
		results := make(chan error, 20)
		for range 20 {
			go func() {
				token, err := m.Token(t.Context())
				if err == nil && token != "rotated" {
					err = fmt.Errorf("wrong token %q", token)
				}
				results <- err
			}()
		}
		synctest.Wait()
		if o.refreshCalls.Load() != 1 {
			t.Fatal("duplicate refresh")
		}
		close(release)
		for range 20 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestShortLivedRotationIsSavedAndUsedOncePerRequest(t *testing.T) {
	for _, start := range []string{"refresh", "exchange"} {
		t.Run(start, func(t *testing.T) {
			now := time.Unix(1800000000, 0)
			old := deviceCredentials(now, -time.Second)
			store := &sessionStore{creds: &old}
			short := deviceCredentials(now, 45*time.Second)
			short.AccessToken, short.RefreshToken = "short", "rotated"
			var seen []string
			oauth := &sessionOAuth{
				exchange: func(context.Context, string, string, string) (models.DeviceCredentials, error) { return short, nil },
				refresh: func(_ context.Context, _, _, refresh string) (models.DeviceCredentials, error) {
					seen = append(seen, refresh)
					switch refresh {
					case old.RefreshToken:
						return short, nil
					case short.RefreshToken:
						next := deviceCredentials(now, 45*time.Second)
						next.AccessToken, next.RefreshToken = "next", "next-refresh"
						return next, nil
					default:
						return models.DeviceCredentials{}, errors.New("extra refresh in the same request")
					}
				},
			}
			deps := sessionDependencies(t, store, oauth)
			deps.Now = func() time.Time { return now }
			m := NewManager(deps)
			var session *models.AuthSession
			var err error
			if start == "exchange" {
				session, err = m.CompleteDeviceFlow(t.Context(), models.DeviceCode{DeviceCode: "code"})
			} else {
				session, err = m.Bootstrap(t.Context())
			}
			if err != nil || session.User.Username != "short" || *store.creds != short {
				t.Fatalf("initial rotation not saved and returned: %v", err)
			}
			token, err := m.Token(t.Context())
			if err != nil || token != "next" || store.creds.RefreshToken != "next-refresh" {
				t.Fatalf("later request failed to use rotated refresh credential: %v", err)
			}
			want := []string{"rotated"}
			if start == "refresh" {
				want = []string{"refresh", "rotated"}
			}
			if !slices.Equal(seen, want) {
				t.Fatal("unexpected refresh sequence")
			}
		})
	}
}

func TestRotationExpiringDuringValidationEndsCallerWithoutDroppingRefreshToken(t *testing.T) {
	now := time.Unix(1800000000, 0)
	expired := deviceCredentials(now, -time.Minute)
	store := &sessionStore{creds: &expired}
	oauth := &sessionOAuth{refresh: func(_ context.Context, _, _, token string) (models.DeviceCredentials, error) {
		if token != expired.RefreshToken {
			return models.DeviceCredentials{}, errors.New("unexpected second refresh")
		}
		short := deviceCredentials(now, 45*time.Second)
		short.RefreshToken = "rotated"
		return short, nil
	}}
	deps := sessionDependencies(t, store, oauth)
	deps.Now = func() time.Time { return now }
	deps.Validate = func(context.Context, string) (models.User, error) {
		now = now.Add(45 * time.Second)
		return models.User{Username: "validated"}, nil
	}
	_, err := NewManager(deps).Bootstrap(t.Context())
	if err == nil || errors.Is(err, ErrNoValidCredentials) || oauth.refreshCalls.Load() != 1 || store.creds.RefreshToken != "rotated" {
		t.Fatalf("expired rotation: error=%v, refresh calls=%d", err, oauth.refreshCalls.Load())
	}
}

func TestRotationExpiredBeforeCommitPersistsNewRefreshToken(t *testing.T) {
	now := time.Unix(1800000000, 0)
	old := deviceCredentials(now, -time.Second)
	store := &sessionStore{creds: &old}
	var refreshTokens, validated []string
	oauth := &sessionOAuth{refresh: func(_ context.Context, _, _, token string) (models.DeviceCredentials, error) {
		refreshTokens = append(refreshTokens, token)
		switch token {
		case old.RefreshToken:
			short := deviceCredentials(now, time.Second)
			short.AccessToken, short.RefreshToken = "expired-rotation", "rotated-refresh"
			now = short.ExpiresAt
			return short, nil
		case "rotated-refresh":
			next := deviceCredentials(now, time.Hour)
			next.AccessToken, next.RefreshToken = "fresh", "final-refresh"
			return next, nil
		default:
			return models.DeviceCredentials{}, errors.New("unexpected refresh credential")
		}
	}}
	deps := sessionDependencies(t, store, oauth)
	deps.Now = func() time.Time { return now }
	deps.Validate = func(_ context.Context, token string) (models.User, error) {
		validated = append(validated, token)
		return models.User{Username: token}, nil
	}
	manager := NewManager(deps)
	if _, err := manager.Bootstrap(t.Context()); !errors.Is(err, errDeviceAccessExpired) {
		t.Fatalf("already-expired access token: %v", err)
	}
	stored, err := store.LoadDeviceCredentials()
	if err != nil || stored == nil || stored.RefreshToken != "rotated-refresh" || len(validated) != 0 {
		t.Fatalf("rotation was not saved without validating expired access: %v", err)
	}
	if token, err := manager.Token(t.Context()); err != nil || token != "fresh" {
		t.Fatalf("refresh recovery: %q, %v", token, err)
	}
	if !slices.Equal(refreshTokens, []string{"refresh", "rotated-refresh"}) || !slices.Equal(validated, []string{"fresh"}) {
		t.Fatalf("incorrect refresh/validation sequence: %v, %v", refreshTokens, validated)
	}
}

func TestIssuedRotationIsSavedEvenIfWorkerDeadlinePassed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		old := deviceCredentials(time.Now(), -time.Second)
		store := &sessionStore{creds: &old}
		oauth := &sessionOAuth{refresh: func(ctx context.Context, _, _, _ string) (models.DeviceCredentials, error) {
			issued := deviceCredentials(time.Now(), time.Second)
			issued.RefreshToken = "issued-refresh"
			<-ctx.Done() // A response issued before a delayed worker resumes.
			return issued, nil
		}}
		deps := sessionDependencies(t, store, oauth)
		deps.Validate = func(context.Context, string) (models.User, error) {
			t.Error("expired access token was validated")
			return models.User{}, nil
		}
		if _, err := NewManager(deps).Bootstrap(t.Context()); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("worker deadline: %v", err)
		}
		stored, err := store.LoadDeviceCredentials()
		if err != nil || stored == nil || stored.RefreshToken != "issued-refresh" {
			t.Fatalf("worker deadline lost the already-issued rotation: %v", err)
		}
	})
}

func TestRefreshWaiterCanCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := deviceCredentials(time.Now(), -time.Second)
		release := make(chan struct{})
		o := &sessionOAuth{refresh: func(ctx context.Context, _, _, _ string) (models.DeviceCredentials, error) {
			select {
			case <-release:
				c := deviceCredentials(time.Now(), time.Hour)
				c.AccessToken = "rotated"
				return c, nil
			case <-ctx.Done():
				return models.DeviceCredentials{}, ctx.Err()
			}
		}}
		m := NewManager(sessionDependencies(t, &sessionStore{creds: &c}, o))
		ctx, cancel := context.WithCancel(t.Context())
		first := make(chan error, 1)
		go func() { _, err := m.Bootstrap(ctx); first <- err }()
		synctest.Wait()
		second := make(chan error, 1)
		go func() { _, err := m.Token(t.Context()); second <- err }()
		synctest.Wait()
		cancel()
		if err := <-first; !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter error %v", err)
		}
		if o.refreshCalls.Load() != 1 {
			t.Fatal("duplicate refresh")
		}
		close(release)
		if err := <-second; err != nil {
			t.Fatal(err)
		}
	})
}

func TestRefreshBoundedByRootAndTimeout(t *testing.T) {
	for _, cause := range []string{"root", "timeout"} {
		t.Run(cause, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := deviceCredentials(time.Now(), -time.Second)
				o := &sessionOAuth{refresh: func(ctx context.Context, _, _, _ string) (models.DeviceCredentials, error) {
					<-ctx.Done()
					return models.DeviceCredentials{}, ctx.Err()
				}}
				d := sessionDependencies(t, &sessionStore{creds: &c}, o)
				root, cancel := context.WithCancel(d.Root)
				defer cancel()
				d.Root = root
				m := NewManager(d)
				result := make(chan error, 1)
				go func() { _, err := m.Bootstrap(t.Context()); result <- err }()
				synctest.Wait()
				want := context.Canceled
				if cause == "root" {
					cancel()
				} else {
					time.Sleep(29 * time.Second)
					select {
					case err := <-result:
						t.Fatalf("refresh ended early: %v", err)
					default:
					}
					time.Sleep(time.Second)
					want = context.DeadlineExceeded
				}
				if err := <-result; !errors.Is(err, want) {
					t.Fatalf("refresh error %v, want %v", err, want)
				}
			})
		})
	}
}

func TestOldRefreshCannotReplaceNewSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := deviceCredentials(time.Now(), -time.Second)
		store := &sessionStore{creds: &c}
		release := make(chan struct{})
		o := &sessionOAuth{refresh: func(context.Context, string, string, string) (models.DeviceCredentials, error) {
			<-release
			c := deviceCredentials(time.Now(), time.Hour)
			c.AccessToken = "stale"
			return c, nil
		}}
		m := NewManager(sessionDependencies(t, store, o))
		done := make(chan struct{})
		go func() { defer close(done); _, _ = m.Bootstrap(t.Context()) }()
		synctest.Wait()
		if _, err := m.AuthenticateWithToken(t.Context(), "new-user", false); err != nil {
			t.Fatal(err)
		}
		close(release)
		<-done
		if m.Snapshot().User.Username != "new-user" {
			t.Fatal("old session overwrote new")
		}
		store.mu.Lock()
		defer store.mu.Unlock()
		if store.saves != 0 {
			t.Fatal("stale refresh saved over new generation")
		}
	})
}

func TestOldRefreshCannotSaveOverNewDeviceSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := deviceCredentials(time.Now(), -time.Second)
		store := &sessionStore{creds: &c}
		release := make(chan struct{})
		o := &sessionOAuth{
			refresh: func(context.Context, string, string, string) (models.DeviceCredentials, error) {
				<-release
				c := deviceCredentials(time.Now(), time.Hour)
				c.AccessToken = "stale"
				return c, nil
			},
			exchange: func(context.Context, string, string, string) (models.DeviceCredentials, error) {
				c := deviceCredentials(time.Now(), time.Hour)
				c.AccessToken = "new-device"
				c.RefreshToken = "new-refresh"
				return c, nil
			},
		}
		m := NewManager(sessionDependencies(t, store, o))
		done := make(chan struct{})
		go func() { defer close(done); _, _ = m.Bootstrap(t.Context()) }()
		synctest.Wait()
		if _, err := m.CompleteDeviceFlow(t.Context(), models.DeviceCode{DeviceCode: "new-code"}); err != nil {
			t.Fatal(err)
		}
		close(release)
		<-done
		if m.Snapshot().User.Username != "new-device" {
			t.Fatal("old session overwrote new device user")
		}
		stored, err := store.LoadDeviceCredentials()
		if err != nil || stored.AccessToken != "new-device" || stored.RefreshToken != "new-refresh" {
			t.Fatalf("old refresh overwrote durable device credentials: %+v %v", stored, err)
		}
	})
}

func TestPendingRotatedCredentialsRetrySave(t *testing.T) {
	for _, expired := range []bool{false, true} {
		t.Run(fmt.Sprint(expired), func(t *testing.T) {
			now := time.Now()
			c := deviceCredentials(now, -time.Second)
			diskErr := errors.New("disk full")
			store := &sessionStore{creds: &c, saveErr: diskErr}
			o := &sessionOAuth{refresh: func(_ context.Context, _, _, token string) (models.DeviceCredentials, error) {
				c := deviceCredentials(now, time.Hour)
				c.AccessToken = "rotated"
				c.RefreshToken = "rotated-refresh"
				if token == "rotated-refresh" {
					c.AccessToken = "renewed"
				} else if token != "refresh" {
					t.Error("lost refresh credential")
				}
				return c, nil
			}}
			d := sessionDependencies(t, store, o)
			d.Now = func() time.Time { return now }
			var validations atomic.Int32
			d.Validate = func(_ context.Context, token string) (models.User, error) {
				validations.Add(1)
				return models.User{Username: token}, nil
			}
			m := NewManager(d)
			_, err := m.Bootstrap(t.Context())
			if _, ok := errors.AsType[*CredentialPersistenceError](err); !ok || !errors.Is(err, diskErr) {
				t.Fatalf("persistence error = %v", err)
			}
			if token, err := m.Token(t.Context()); token != "" || !errors.Is(err, diskErr) {
				t.Fatalf("pending token exposed: %q, %v", token, err)
			}
			if validations.Load() != 0 {
				t.Fatal("pending credentials reached validation API")
			}
			if o.refreshCalls.Load() != 1 {
				t.Fatal("refreshed again before saving rotated credentials")
			}
			store.mu.Lock()
			store.saveErr = nil
			store.mu.Unlock()
			want := "rotated"
			calls := int32(1)
			if expired {
				now = now.Add(2 * time.Hour)
				want = "renewed"
				calls = 2
			}
			if token, err := m.Token(t.Context()); err != nil || token != want {
				t.Fatalf("recovery = %q, %v", token, err)
			}
			if o.refreshCalls.Load() != calls {
				t.Fatal("rotated token lost")
			}
		})
	}
}

func TestInteractiveDeviceCredentialsPendingSave(t *testing.T) {
	store := &sessionStore{saveErr: os.ErrPermission}
	var validations atomic.Int32
	o := &sessionOAuth{exchange: func(_ context.Context, id, secret, code string) (models.DeviceCredentials, error) {
		if id != "client" || secret != "secret" || code != "device-code" {
			t.Error("wrong device exchange")
		}
		return deviceCredentials(time.Now(), time.Hour), nil
	}}
	d := sessionDependencies(t, store, o)
	d.Validate = func(context.Context, string) (models.User, error) {
		validations.Add(1)
		return models.User{Username: "device-user"}, nil
	}
	m := NewManager(d)
	code, err := m.StartDeviceFlow(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.CompleteDeviceFlow(t.Context(), code); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("completion error %v", err)
	}
	if _, err := m.CompleteDeviceFlow(t.Context(), code); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("pending completion retry error %v", err)
	}
	if validations.Load() != 1 {
		t.Fatal("save retry repeated validation")
	}
	if o.exchangeCalls.Load() != 1 {
		t.Fatal("pending completion repeated the OAuth exchange")
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); _, _ = w.Write([]byte(`{"id":1}`)) }))
	defer server.Close()
	client := realdebrid.NewClient("", server.URL, server.URL, realdebrid.WithTokenSource(m.Token))
	if _, err := client.User(t.Context()); !errors.Is(err, ErrNoValidCredentials) {
		t.Fatalf("API error %v", err)
	}
	if requests.Load() != 0 {
		t.Fatal("pending token reached API")
	}
	store.mu.Lock()
	store.saveErr = nil
	store.mu.Unlock()
	if _, err := m.CompleteDeviceFlow(t.Context(), code); err != nil {
		t.Fatalf("completion save recovery: %v", err)
	}
	if token, err := m.Token(t.Context()); err != nil || token != "device" {
		t.Fatalf("recovery %q %v", token, err)
	}
	if o.exchangeCalls.Load() != 1 || o.refreshCalls.Load() != 0 {
		t.Fatal("retried OAuth instead of save")
	}
	if validations.Load() != 1 {
		t.Fatal("recovery repeated validation")
	}
}

func TestExpiredInteractiveSaveRetryUsesRotatedRefreshToken(t *testing.T) {
	now := time.Unix(1800000000, 0)
	store := &sessionStore{saveErr: os.ErrPermission}
	transient := errors.New("validation unavailable")
	refreshUnavailable := errors.New("refresh unavailable")
	failRefresh := true
	oauth := &sessionOAuth{
		exchange: func(context.Context, string, string, string) (models.DeviceCredentials, error) {
			creds := deviceCredentials(now, time.Second)
			creds.RefreshToken = "exchanged-refresh"
			return creds, nil
		},
		refresh: func(_ context.Context, _, _, token string) (models.DeviceCredentials, error) {
			if token != "exchanged-refresh" {
				return models.DeviceCredentials{}, errors.New("lost refresh credential from the exchange")
			}
			stored, err := store.LoadDeviceCredentials()
			if err != nil || stored == nil || stored.RefreshToken != "exchanged-refresh" {
				t.Error("OAuth consumed the refresh token before a successful save")
			}
			if failRefresh {
				failRefresh = false
				return models.DeviceCredentials{}, refreshUnavailable
			}
			creds := deviceCredentials(now, time.Hour)
			creds.AccessToken, creds.RefreshToken = "renewed", "renewed-refresh"
			return creds, nil
		},
	}
	deps := sessionDependencies(t, store, oauth)
	deps.Now = func() time.Time { return now }
	var validated []string
	deps.Validate = func(_ context.Context, token string) (models.User, error) {
		if token == "active" {
			return models.User{Username: token}, nil
		}
		validated = append(validated, token)
		if token == "renewed" && len(validated) == 2 {
			return models.User{}, transient
		}
		return models.User{Username: token}, nil
	}
	manager := NewManager(deps)
	if _, err := manager.AuthenticateWithToken(t.Context(), "active", false); err != nil {
		t.Fatal(err)
	}
	code := models.DeviceCode{DeviceCode: "device-code"}
	if _, err := manager.CompleteDeviceFlow(t.Context(), code); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("first save: %v", err)
	}
	now = now.Add(time.Second)
	if _, err := manager.CompleteDeviceFlow(t.Context(), code); !errors.Is(err, os.ErrPermission) || oauth.refreshCalls.Load() != 0 {
		t.Fatalf("expired candidate retried OAuth before fixing storage: %v, %d refreshes", err, oauth.refreshCalls.Load())
	}
	store.saveErr = nil
	if _, err := manager.CompleteDeviceFlow(t.Context(), code); !errors.Is(err, refreshUnavailable) {
		t.Fatalf("transient refresh after save: %v", err)
	}
	if _, err := manager.CompleteDeviceFlow(t.Context(), code); !errors.Is(err, transient) {
		t.Fatalf("validation after refresh: %v", err)
	}
	if stored, err := store.LoadDeviceCredentials(); err != nil || stored == nil || stored.RefreshToken != "exchanged-refresh" {
		t.Fatalf("validation failure displaced the last validated candidate: %v", err)
	}
	if token, err := manager.Token(t.Context()); err != nil || token != "active" {
		t.Fatalf("incomplete candidate displaced active login: %q, %v", token, err)
	}
	session, err := manager.CompleteDeviceFlow(t.Context(), code)
	if err != nil || session == nil || session.User.Username != "renewed" {
		t.Fatalf("pending save with renewed access: %+v, %v", session, err)
	}
	stored, err := store.LoadDeviceCredentials()
	if err != nil || stored == nil || stored.AccessToken != "renewed" || stored.RefreshToken != "renewed-refresh" {
		t.Fatalf("saved the wrong rotation: %v", err)
	}
	if oauth.exchangeCalls.Load() != 1 || oauth.refreshCalls.Load() != 2 || !slices.Equal(validated, []string{"device", "renewed", "renewed"}) {
		t.Fatalf("unexpected OAuth/validation sequence: %d exchanges, %d refreshes, %v", oauth.exchangeCalls.Load(), oauth.refreshCalls.Load(), validated)
	}
}

type pausedLoginWaiter struct {
	context.Context
	entered chan struct{}
	resume  chan struct{}
}

func (ctx pausedLoginWaiter) Done() <-chan struct{} {
	close(ctx.entered)
	<-ctx.resume
	return ctx.Context.Done()
}

func TestCommittedDeviceLoginReturnsOwnSnapshotAfterReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		oauth := &sessionOAuth{exchange: func(context.Context, string, string, string) (models.DeviceCredentials, error) {
			return deviceCredentials(time.Now(), time.Hour), nil
		}}
		m := NewManager(sessionDependencies(t, &sessionStore{}, oauth))
		caller := pausedLoginWaiter{t.Context(), make(chan struct{}), make(chan struct{})}
		resume := sync.OnceFunc(func() { close(caller.resume) })
		defer resume()
		done := make(chan struct{})
		go func() {
			defer close(done)
			session, err := m.CompleteDeviceFlow(caller, models.DeviceCode{DeviceCode: "code"})
			if err != nil || session == nil || session.Method != models.AuthMethodDevice || session.User.Username != "device" || session.Token != "" {
				t.Errorf("committed login lost its own display snapshot: %+v, %v", session, err)
			}
		}()
		<-caller.entered
		synctest.Wait()
		if snapshot := m.Snapshot(); snapshot.Method != models.AuthMethodDevice {
			t.Fatalf("device login did not commit before replacement: %+v", snapshot)
		}
		if _, err := m.AuthenticateWithToken(t.Context(), "replacement", false); err != nil {
			t.Fatal(err)
		}
		resume()
		<-done
	})
}

func TestAcceptedDeviceExchangeOutlivesCanceledWaiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &sessionStore{}
		oauth := &sessionOAuth{exchange: func(context.Context, string, string, string) (models.DeviceCredentials, error) {
			return deviceCredentials(time.Now(), time.Hour), nil
		}}
		deps := sessionDependencies(t, store, oauth)
		caller, cancel := context.WithCancel(t.Context())
		defer cancel()
		// Cancel at the first access-token freshness check after exchange.
		deps.Now = func() time.Time {
			cancel()
			return time.Now()
		}
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		deps.Validate = func(work context.Context, token string) (models.User, error) {
			<-release
			return models.User{Username: token}, work.Err()
		}
		manager := NewManager(deps)
		session, err := manager.CompleteDeviceFlow(caller, models.DeviceCode{DeviceCode: "code"})
		if session != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter: %+v, %v", session, err)
		}
		if stored, err := store.LoadDeviceCredentials(); err != nil || stored != nil {
			t.Fatalf("device login persisted before validation: %v", err)
		}
		unblock()
		synctest.Wait()
		stored, err := store.LoadDeviceCredentials()
		if err != nil || stored == nil || stored.AccessToken != "device" {
			t.Fatalf("accepted exchange was not persisted by root-owned work: %v", err)
		}
		if token, err := manager.Token(t.Context()); err != nil || token != "device" {
			t.Fatalf("persisted session not active: %q, %v", token, err)
		}
	})
}

func TestInteractiveDeviceCanceledCompletionCannotCommit(t *testing.T) {
	for _, cause := range []string{"caller replaced by new session", "root shutdown"} {
		t.Run(cause, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store := &sessionStore{}
				entered := make(chan struct{})
				release := make(chan struct{})
				oauth := &sessionOAuth{exchange: func(context.Context, string, string, string) (models.DeviceCredentials, error) {
					close(entered)
					<-release // Model a successful OAuth result arriving after cancellation.
					return deviceCredentials(time.Now(), time.Hour), nil
				}}
				deps := sessionDependencies(t, store, oauth)
				root, shutdown := context.WithCancel(deps.Root)
				defer shutdown()
				deps.Root = root
				m := NewManager(deps)
				if _, err := m.AuthenticateWithToken(t.Context(), "existing-user", false); err != nil {
					t.Fatal(err)
				}
				caller, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() {
					_, err := m.CompleteDeviceFlow(caller, models.DeviceCode{DeviceCode: "canceled-code"})
					done <- err
				}()
				<-entered
				wantUser := "existing-user"
				if cause == "root shutdown" {
					shutdown()
				} else {
					cancel()
					if _, err := m.AuthenticateWithToken(t.Context(), "new-user", false); err != nil {
						t.Fatal(err)
					}
					wantUser = "new-user"
				}
				close(release)
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Errorf("completion error = %v, want cancellation", err)
				}
				if snapshot := m.Snapshot(); snapshot.Method != models.AuthMethodToken || snapshot.User.Username != wantUser {
					t.Errorf("canceled completion overwrote active session: %+v", snapshot)
				}
				store.mu.Lock()
				defer store.mu.Unlock()
				if store.saves != 0 || store.creds != nil {
					t.Errorf("canceled completion persisted credentials: %d saves", store.saves)
				}
			})
		})
	}
}

func TestOverlappingLoginCannotPersistOrReturnAnotherSession(t *testing.T) {
	for _, first := range []string{"private token", "rejected private token", "device exchange", "rejected device exchange", "device validation"} {
		t.Run(first, func(t *testing.T) {
			entered, resume := make(chan struct{}), make(chan struct{})
			store := &sessionStore{}
			oauth := &sessionOAuth{exchange: func(context.Context, string, string, string) (models.DeviceCredentials, error) {
				if first == "device exchange" || first == "rejected device exchange" {
					close(entered)
					<-resume
					if first == "rejected device exchange" {
						return models.DeviceCredentials{}, errors.New("exchange rejected")
					}
				}
				return deviceCredentials(time.Now(), time.Hour), nil
			}}
			prefs := &sessionPreferences{}
			deps := sessionDependencies(t, store, oauth)
			deps.Preferences = prefs
			deps.Validate = func(_ context.Context, token string) (models.User, error) {
				if token == "older" || (token == "device" && first == "device validation") {
					close(entered)
					<-resume
					if first == "rejected private token" {
						return models.User{}, errors.New("token rejected")
					}
				}
				return models.User{Username: token}, nil
			}
			m := NewManager(deps)
			done := make(chan error, 1)
			go func() {
				var session *models.AuthSession
				var err error
				if first == "private token" || first == "rejected private token" {
					session, err = m.AuthenticateWithToken(t.Context(), "older", true)
				} else {
					session, err = m.CompleteDeviceFlow(t.Context(), models.DeviceCode{DeviceCode: "code"})
				}
				if session != nil {
					t.Errorf("superseded login returned %+v", session)
				}
				done <- err
			}()
			<-entered
			winner, err := m.AuthenticateWithToken(t.Context(), "newer", true)
			close(resume)
			if err != nil || winner == nil || winner.User.Username != "newer" || winner.Token != "" {
				t.Fatalf("winning login: %+v, %v", winner, err)
			}
			if err := <-done; !errors.Is(err, ErrSessionReplaced) {
				t.Fatalf("superseded login: %v", err)
			}
			if m.Snapshot() != *winner || prefs.token != "newer" {
				t.Fatal("superseded login changed active session or saved private token")
			}
			if store.saves != 0 {
				t.Fatalf("unexpected device saves: %d", store.saves)
			}
		})
	}
}

func TestFailedDeviceLoginDoesNotSupersedeConcurrentTokenLogin(t *testing.T) {
	for _, failure := range []string{"validation", "save"} {
		t.Run(failure, func(t *testing.T) {
			current := deviceCredentials(time.Now(), time.Hour)
			current.AccessToken, current.RefreshToken = "current-device", "current-refresh"
			store := &sessionStore{creds: &current}
			var cause error = &realdebrid.APIError{StatusCode: http.StatusUnauthorized, Code: 8}
			if failure == "save" {
				cause = os.ErrPermission
				store.saveErr = cause
			}
			oauth := &sessionOAuth{exchange: func(context.Context, string, string, string) (models.DeviceCredentials, error) {
				return deviceCredentials(time.Now(), time.Hour), nil
			}}
			prefs := &sessionPreferences{}
			deps := sessionDependencies(t, store, oauth)
			deps.Preferences = prefs
			entered, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			deps.Validate = func(_ context.Context, token string) (models.User, error) {
				switch token {
				case "private":
					close(entered)
					<-release
				case "device":
					if failure == "validation" {
						return models.User{}, cause
					}
				}
				return models.User{Username: token}, nil
			}
			m := NewManager(deps)
			if _, err := m.Bootstrap(t.Context()); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := m.AuthenticateWithToken(t.Context(), "private", true)
				done <- err
			}()
			<-entered
			session, err := m.CompleteDeviceFlow(t.Context(), models.DeviceCode{DeviceCode: "code"})
			if session != nil || !errors.Is(err, cause) {
				t.Fatalf("failed device login: %+v, %v", session, err)
			}
			if token, err := m.Token(t.Context()); err != nil || token != current.AccessToken {
				t.Fatalf("failed device login displaced active auth: %q, %v", token, err)
			}
			stored, err := store.LoadDeviceCredentials()
			if err != nil || stored == nil || *stored != current {
				t.Fatalf("failed device login changed durable credentials: %v", err)
			}
			unblock()
			if err := <-done; err != nil {
				t.Fatalf("failed device login superseded valid token login: %v", err)
			}
			if token, err := m.Token(t.Context()); err != nil || token != "private" || prefs.token != token {
				t.Fatalf("winning token login not active and durable: %q, %v", token, err)
			}
		})
	}
}

func TestMissingCredentialsDifferFromCorruptOrUnreadable(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		missing bool
	}{
		{"missing", os.ErrNotExist, true}, {"empty", nil, true}, {"corrupt", errors.New("malformed JSON"), false}, {"unreadable", os.ErrPermission, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager(sessionDependencies(t, &sessionStore{loadErr: tc.err}, &sessionOAuth{}))
			_, err := m.Bootstrap(t.Context())
			if tc.missing {
				if !errors.Is(err, ErrNoValidCredentials) {
					t.Fatalf("missing error %v", err)
				}
				return
			}
			if _, ok := errors.AsType[*CredentialLoadError](err); !ok || !errors.Is(err, tc.err) || errors.Is(err, ErrNoValidCredentials) {
				t.Fatalf("load cause lost: %v", err)
			}
		})
	}
}

func TestPrivateTokenPrecedenceAndNoRefresh(t *testing.T) {
	p := &sessionPreferences{token: "explicit"}
	o := &sessionOAuth{}
	d := sessionDependencies(t, &sessionStore{loadErr: os.ErrPermission}, o)
	d.Preferences = p
	m := NewManager(d)
	if _, err := m.Bootstrap(t.Context()); err != nil {
		t.Fatal(err)
	}
	if token, err := m.Token(t.Context()); token != "explicit" || err != nil {
		t.Fatalf("token %q %v", token, err)
	}
	if _, err := m.AuthenticateWithToken(t.Context(), "saved", true); err != nil {
		t.Fatal(err)
	}
	if p.token != "saved" || o.refreshCalls.Load() != 0 {
		t.Fatal("private token not persisted or was refreshed")
	}
	p.saveErr = os.ErrPermission
	if _, err := m.AuthenticateWithToken(t.Context(), "unsaved", true); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("save error %v", err)
	}
	if token, _ := m.Token(t.Context()); token != "saved" {
		t.Fatal("failed save published token")
	}
	validationErr := errors.New("explicit private token rejected")
	d.Validate = func(context.Context, string) (models.User, error) { return models.User{}, validationErr }
	invalid := NewManager(d)
	if _, err := invalid.Bootstrap(t.Context()); !errors.Is(err, validationErr) {
		t.Fatalf("invalid explicit token fell back to device credentials: %v", err)
	}
}

func TestRejectOldTokenPreservesNewSession(t *testing.T) {
	m := NewManager(sessionDependencies(t, &sessionStore{}, &sessionOAuth{}))
	if _, err := m.AuthenticateWithToken(t.Context(), "old", false); err != nil {
		t.Fatal(err)
	}
	if _, err := m.AuthenticateWithToken(t.Context(), "new", false); err != nil {
		t.Fatal(err)
	}
	if m.RejectToken("old") || m.RejectToken("") {
		t.Fatal("old rejection invalidated new session")
	}
	if token, err := m.Token(t.Context()); token != "new" || err != nil {
		t.Fatalf("new token %q %v", token, err)
	}
	if !m.RejectToken("new") {
		t.Fatal("active token not rejected")
	}
	if token, err := m.Token(t.Context()); token != "" || !errors.Is(err, ErrNoValidCredentials) {
		t.Fatalf("rejected token available: %q %v", token, err)
	}
}

func TestRefreshCredentialRejection(t *testing.T) {
	for _, stage := range []string{"refresh", "validation"} {
		for _, cause := range []error{
			&realdebrid.APIError{StatusCode: 401, Code: 8, Message: "bad token"},
			&realdebrid.APIError{StatusCode: 429, Code: 34, Message: "rate limited"},
			errors.New("transport failed"),
		} {
			t.Run(stage+"/"+cause.Error(), func(t *testing.T) {
				now := time.Now()
				creds := deviceCredentials(now, time.Hour)
				oauth := &sessionOAuth{refresh: func(context.Context, string, string, string) (models.DeviceCredentials, error) {
					if stage == "refresh" {
						return models.DeviceCredentials{}, cause
					}
					rotated := deviceCredentials(now, time.Hour)
					rotated.AccessToken = "rotated"
					rotated.RefreshToken = "rotated-refresh"
					return rotated, nil
				}}
				store := &sessionStore{creds: &creds}
				deps := sessionDependencies(t, store, oauth)
				deps.Now = func() time.Time { return now }
				deps.Validate = func(_ context.Context, token string) (models.User, error) {
					if token == "rotated" {
						return models.User{}, cause
					}
					return models.User{Username: "device"}, nil
				}
				manager := NewManager(deps)
				if _, err := manager.Bootstrap(t.Context()); err != nil {
					t.Fatal(err)
				}
				now = now.Add(time.Hour)
				_, err := manager.Token(t.Context())
				apiErr, structured := errors.AsType[*realdebrid.APIError](cause)
				rejected := structured && apiErr.StatusCode == 401
				if !errors.Is(err, cause) || errors.Is(err, ErrNoValidCredentials) != rejected {
					t.Fatalf("classification/cause lost: %v", err)
				}
				if stage == "validation" {
					stored, err := store.LoadDeviceCredentials()
					if err != nil || stored == nil || stored.RefreshToken != "rotated-refresh" {
						t.Fatalf("validation failure lost durable refresh rotation: %v", err)
					}
				}
				if (manager.Snapshot().Method == models.AuthMethodNone) != rejected {
					t.Fatalf("incorrect auth state: %+v", manager.Snapshot())
				}
			})
		}
	}
}

func TestOldRefreshRejectionPreservesReplacement(t *testing.T) {
	for _, stage := range []string{"refresh", "validation"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				creds := deviceCredentials(time.Now(), -time.Second)
				entered, release := make(chan struct{}), make(chan struct{})
				reject := func() error {
					close(entered)
					<-release
					return &realdebrid.APIError{StatusCode: 401, Code: 8}
				}
				oauth := &sessionOAuth{refresh: func(context.Context, string, string, string) (models.DeviceCredentials, error) {
					if stage == "refresh" {
						return models.DeviceCredentials{}, reject()
					}
					return deviceCredentials(time.Now(), time.Hour), nil
				}}
				deps := sessionDependencies(t, &sessionStore{creds: &creds}, oauth)
				deps.Validate = func(_ context.Context, token string) (models.User, error) {
					if token == "device" {
						return models.User{}, reject()
					}
					return models.User{Username: token}, nil
				}
				manager := NewManager(deps)
				done := make(chan error, 1)
				go func() { _, err := manager.Bootstrap(t.Context()); done <- err }()
				<-entered
				if _, err := manager.AuthenticateWithToken(t.Context(), "replacement", false); err != nil {
					t.Fatal(err)
				}
				close(release)
				if err := <-done; err != nil {
					t.Fatalf("old rejection escaped replacement: %v", err)
				}
				if token, err := manager.Token(t.Context()); err != nil || token != "replacement" {
					t.Fatalf("replacement invalidated: %q %v", token, err)
				}
			})
		})
	}
}
