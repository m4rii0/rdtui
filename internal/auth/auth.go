package auth

import (
	"context"
	"errors"
	"os"

	"github.com/m4rii0/rdtui/internal/realdebrid"
	"github.com/m4rii0/rdtui/pkg/models"
)

var ErrNoValidCredentials = errors.New("no valid credentials")

// At startup an environment token takes precedence over a saved private token,
// and either takes precedence over device credentials, even if validation fails.
// Device login changes the live session but doesn't erase either preference.
func (m *Manager) Bootstrap(ctx context.Context) (*models.AuthSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	if m.creds == nil && m.session.Token == "" && m.pending == nil {
		if token := m.deps.Preferences.EffectivePrivateToken(); token != "" {
			generation := m.generation
			m.mu.Unlock()
			return m.authenticateToken(ctx, token, false, generation)
		}
		creds, err := m.deps.Credentials.LoadDeviceCredentials()
		if err != nil {
			m.mu.Unlock()
			if errors.Is(err, os.ErrNotExist) {
				return nil, ErrNoValidCredentials
			}
			return nil, &CredentialLoadError{Err: err}
		}
		if creds == nil || (creds.AccessToken == "" && !canRefresh(*creds)) {
			m.mu.Unlock()
			return nil, ErrNoValidCredentials
		}
		m.replaceLocked()
		m.creds = new(*creds)
		m.session.Method = models.AuthMethodDevice
	}
	m.mu.Unlock()
	return m.deviceSession(ctx, nil)
}

// Overlapping login attempts compete for the same generation. The first
// successful replacement wins, even if an earlier attempt finishes later.
func (m *Manager) AuthenticateWithToken(ctx context.Context, token string, persist bool) (*models.AuthSession, error) {
	m.mu.Lock()
	generation := m.generation
	m.mu.Unlock()
	return m.authenticateToken(ctx, token, persist, generation)
}

func (m *Manager) authenticateToken(ctx context.Context, token string, persist bool, generation uint64) (*models.AuthSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if token == "" {
		return nil, ErrNoValidCredentials
	}
	user, err := m.deps.Validate(ctx, token)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := m.deps.Root.Err(); err != nil {
		return nil, err
	}
	if generation != m.generation {
		return nil, errSessionReplaced
	}
	if persist {
		if err := m.deps.Preferences.SavePrivateToken(token); err != nil {
			return nil, &CredentialPersistenceError{Err: err}
		}
	}
	m.replaceLocked()
	m.session = models.AuthSession{Method: models.AuthMethodToken, Token: token, User: user}
	return new(displaySession(m.session)), nil
}

func (m *Manager) StartDeviceFlow(ctx context.Context) (models.DeviceCode, error) {
	return m.deps.OAuth.StartDeviceAuth(ctx, realdebrid.OpenSourceClientID)
}

func (m *Manager) CompleteDeviceFlow(ctx context.Context, code models.DeviceCode) (*models.AuthSession, error) {
	m.mu.Lock()
	generation := m.generation
	retrySave := m.pending != nil && m.pendingDeviceCode == code.DeviceCode
	m.mu.Unlock()
	if retrySave {
		return m.deviceSession(ctx, &generation)
	}
	id, secret, err := m.deps.OAuth.PollDeviceCredentials(ctx, realdebrid.OpenSourceClientID, code.DeviceCode)
	if err != nil {
		return nil, err
	}
	creds, err := m.deps.OAuth.ExchangeDeviceToken(ctx, id, secret, code.DeviceCode)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	if err := ctx.Err(); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	if err := m.deps.Root.Err(); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	if generation != m.generation {
		m.mu.Unlock()
		return nil, errSessionReplaced
	}
	if err := m.validateRotation(creds); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	// The generation's worker saves these credentials before validation. A
	// failed write leaves the rotation pending for the same device code.
	m.replaceLocked()
	generation = m.generation
	m.session.Method = models.AuthMethodDevice
	m.pending = new(creds)
	m.pendingDeviceCode = code.DeviceCode
	m.mu.Unlock()
	return m.deviceSession(ctx, &generation)
}

func (m *Manager) deviceSession(ctx context.Context, generation *uint64) (*models.AuthSession, error) {
	session, err := m.currentSession(ctx, generation)
	if err != nil {
		return nil, err
	}
	return new(displaySession(session)), nil
}

func (m *Manager) ClearPrivateToken() error { return m.deps.Preferences.SavePrivateToken("") }
