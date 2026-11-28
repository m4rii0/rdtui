package auth

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/m4rii0/rdtui/internal/realdebrid"
	"github.com/m4rii0/rdtui/pkg/models"
)

type OAuthClient interface {
	StartDeviceAuth(context.Context, string) (models.DeviceCode, error)
	PollDeviceCredentials(context.Context, string, string) (string, string, error)
	ExchangeDeviceToken(context.Context, string, string, string) (models.DeviceCredentials, error)
	RefreshToken(context.Context, string, string, string) (models.DeviceCredentials, error)
}

type CredentialStore interface {
	LoadDeviceCredentials() (*models.DeviceCredentials, error)
	SaveDeviceCredentials(models.DeviceCredentials) error
}

type TokenPreferences interface {
	EffectivePrivateToken() string
	SavePrivateToken(string) error
}

type SessionDependencies struct {
	Root        context.Context
	Spawn       func(context.Context, func(context.Context)) error
	OAuth       OAuthClient
	Validate    func(context.Context, string) (models.User, error)
	Credentials CredentialStore
	Preferences TokenPreferences
	Now         func() time.Time
}

type CredentialPersistenceError struct{ Err error }

func (e *CredentialPersistenceError) Error() string {
	return fmt.Sprintf("credentials have not been saved; reauthentication may be needed after exit: %v", e.Err)
}
func (e *CredentialPersistenceError) Unwrap() error { return e.Err }

type CredentialLoadError struct{ Err error }

func (e *CredentialLoadError) Error() string {
	return fmt.Sprintf("load device credentials: %v", e.Err)
}
func (e *CredentialLoadError) Unwrap() error { return e.Err }

var errSessionReplaced = errors.New("session replaced")

type refreshCall struct {
	done chan struct{}
	err  error
}

// Manager owns credentials, not just a token copied into a request client.
// mu also serializes durable commits with generation replacement. OAuth and
// validation run outside it; their results must still belong to this generation.
type Manager struct {
	mu                sync.Mutex
	deps              SessionDependencies
	generation        uint64
	session           models.AuthSession
	creds             *models.DeviceCredentials
	pending           *models.DeviceCredentials
	pendingDeviceCode string
	refresh           *refreshCall
}

func NewManager(deps SessionDependencies) *Manager {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	return &Manager{deps: deps, session: models.AuthSession{Method: models.AuthMethodNone}}
}

// Snapshot is display-only: callers must obtain bearer tokens through Token.
func (m *Manager) Snapshot() models.AuthSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	return displaySession(m.session)
}

func displaySession(session models.AuthSession) models.AuthSession {
	session.Token = ""
	return session
}

// RejectToken attributes a confirmed rejection to the token actually sent.
func (m *Manager) RejectToken(token string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if token == "" || m.session.Token != token {
		return false
	}
	m.replaceLocked()
	return true
}

func (m *Manager) replaceLocked() {
	m.generation++
	m.session = models.AuthSession{Method: models.AuthMethodNone}
	m.creds, m.pending, m.refresh = nil, nil, nil
	m.pendingDeviceCode = ""
}

// A freshly issued or validated token can serve this caller until actual
// expiry. Later callers request a minute of remaining validity.
func (m *Manager) needsRefresh(creds models.DeviceCredentials, fresh bool) bool {
	deadline := m.deps.Now()
	if !fresh {
		deadline = deadline.Add(time.Minute)
	}
	return creds.AccessToken == "" || !creds.ExpiresAt.After(deadline)
}

func canRefresh(creds models.DeviceCredentials) bool {
	return creds.ClientID != "" && creds.ClientSecret != "" && creds.RefreshToken != ""
}

// The refresh window is a policy for subsequent requests. Even an access
// token with seconds of validity left can carry the only usable refresh token.
func (m *Manager) validateRotation(creds models.DeviceCredentials) error {
	if !canRefresh(creds) || creds.AccessToken == "" || !creds.ExpiresAt.After(m.deps.Now()) {
		return fmt.Errorf("%w: incomplete or expired device credentials", realdebrid.ErrInvalidOAuthResponse)
	}
	return nil
}

// Token coalesces work per generation, but each caller owns only its wait.
// Spawn registers the shared worker with the application runtime, never with a
// caller's context. Even if all waiters leave, the root and timeout bound it.
func (m *Manager) Token(ctx context.Context) (string, error) {
	session, err := m.currentSession(ctx, nil)
	return session.Token, err
}

// API callers follow a replacement. An interactive completion can return only
// its own generation's validated user.
func (m *Manager) currentSession(ctx context.Context, expected *uint64) (models.AuthSession, error) {
	var validated *uint64
	for {
		if err := ctx.Err(); err != nil {
			return models.AuthSession{}, err
		}
		if err := m.deps.Root.Err(); err != nil {
			return models.AuthSession{}, err
		}
		m.mu.Lock()
		if expected != nil && *expected != m.generation {
			m.mu.Unlock()
			return models.AuthSession{}, errSessionReplaced
		}
		if m.pending == nil && m.session.Token != "" {
			justValidated := validated != nil && *validated == m.generation
			if m.creds == nil || !m.needsRefresh(*m.creds, justValidated) {
				session := m.session
				m.mu.Unlock()
				return session, nil
			}
			if justValidated {
				m.mu.Unlock()
				return models.AuthSession{}, errors.New("device access token expired during validation")
			}
		}
		if m.creds == nil && m.pending == nil {
			m.mu.Unlock()
			return models.AuthSession{}, ErrNoValidCredentials
		}
		generation := m.generation
		call := m.refresh
		if call == nil {
			call = &refreshCall{done: make(chan struct{})}
			m.refresh = call
			err := m.deps.Spawn(m.deps.Root, func(root context.Context) {
				work, cancel := context.WithTimeout(root, 30*time.Second)
				defer cancel()
				err := m.refreshDevice(work, generation)
				m.mu.Lock()
				call.err = err
				if m.refresh == call {
					m.refresh = nil
				}
				close(call.done)
				m.mu.Unlock()
			})
			if err != nil {
				m.refresh = nil
				call.err = err
				close(call.done)
			}
		}
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return models.AuthSession{}, ctx.Err()
		case <-m.deps.Root.Done():
			return models.AuthSession{}, m.deps.Root.Err()
		case <-call.done:
			if errors.Is(call.err, errSessionReplaced) {
				continue
			}
			if call.err != nil {
				return models.AuthSession{}, call.err
			}
			validated = &generation
		}
	}
}

// savePendingLocked never discards a rotated refresh token on a failed write.
func (m *Manager) savePendingLocked() error {
	if m.pending == nil {
		return nil
	}
	if err := m.deps.Credentials.SaveDeviceCredentials(*m.pending); err != nil {
		return &CredentialPersistenceError{Err: err}
	}
	m.creds, m.pending = m.pending, nil
	m.pendingDeviceCode = ""
	return nil
}

func (m *Manager) refreshDevice(ctx context.Context, generation uint64) error {
	m.mu.Lock()
	if m.generation != generation {
		m.mu.Unlock()
		return errSessionReplaced
	}
	if err := ctx.Err(); err != nil {
		m.mu.Unlock()
		return err
	}
	newlyIssued := m.pending != nil
	if err := m.savePendingLocked(); err != nil {
		m.mu.Unlock()
		return err
	}
	creds := *m.creds
	m.mu.Unlock()
	// A pending exchange (or retried save) already supplied this request's
	// rotation. Refresh it again only if it actually expired while waiting.
	if m.needsRefresh(creds, newlyIssued) {
		if !canRefresh(creds) {
			return ErrNoValidCredentials
		}
		refreshed, err := m.deps.OAuth.RefreshToken(ctx, creds.ClientID, creds.ClientSecret, creds.RefreshToken)
		if err != nil {
			return m.deviceFailure(generation, fmt.Errorf("refresh device token: %w", err))
		}
		m.mu.Lock()
		if m.generation != generation {
			m.mu.Unlock()
			return errSessionReplaced
		}
		if err := m.validateRotation(refreshed); err != nil {
			m.mu.Unlock()
			return err
		}
		m.pending = new(refreshed)
		m.session.Token = ""
		if err := ctx.Err(); err != nil {
			m.mu.Unlock()
			return err
		}
		err = m.savePendingLocked()
		m.mu.Unlock()
		if err != nil {
			return err
		}
		creds = refreshed
	}
	user, err := m.deps.Validate(ctx, creds.AccessToken)
	if err != nil {
		return m.deviceFailure(generation, err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.generation != generation {
		return errSessionReplaced
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m.session = models.AuthSession{Method: models.AuthMethodDevice, Token: creds.AccessToken, User: user}
	return nil
}

// OAuth and validation bypass the authenticated client's rejection handler.
// Attribute their failures before changing state, just as with request tokens.
func (m *Manager) deviceFailure(generation uint64, err error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.generation != generation {
		return errSessionReplaced
	}
	if apiErr, ok := errors.AsType[*realdebrid.APIError](err); ok && apiErr.StatusCode == 401 {
		m.replaceLocked()
		return errors.Join(ErrNoValidCredentials, err)
	}
	return err
}
