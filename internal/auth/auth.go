package auth

import (
	"context"
	"errors"
	"os"
	"time"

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
	session, err := m.currentSession(ctx)
	if err != nil {
		return nil, err
	}
	return new(displaySession(session)), nil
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

// An exchanged device code is a contender, not an active session. Its
// validated candidate remains available for a save retry with the same code.
type deviceLogin struct {
	creds     models.DeviceCredentials
	user      models.User
	validated bool
	call      *deviceLoginCall
}

type deviceLoginCall struct {
	done    chan struct{}
	session models.AuthSession
	err     error
}

func (m *Manager) CompleteDeviceFlow(ctx context.Context, code models.DeviceCode) (*models.AuthSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := m.deps.Root.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	generation := m.generation
	if login := m.deviceLogins[code.DeviceCode]; login != nil {
		call := m.startDeviceLoginLocked(generation, code.DeviceCode, login)
		m.mu.Unlock()
		return m.waitDeviceLogin(ctx, generation, call)
	}
	m.mu.Unlock()

	id, secret, err := m.deps.OAuth.PollDeviceCredentials(ctx, realdebrid.OpenSourceClientID, code.DeviceCode)
	if err != nil {
		return nil, err
	}
	creds, err := m.deps.OAuth.ExchangeDeviceToken(ctx, id, secret, code.DeviceCode)
	if err != nil {
		return nil, err
	}
	if err := validateRotation(creds); err != nil {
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
	login := m.deviceLogins[code.DeviceCode]
	if login == nil {
		login = &deviceLogin{creds: creds}
		if m.deviceLogins == nil {
			m.deviceLogins = make(map[string]*deviceLogin)
		}
		m.deviceLogins[code.DeviceCode] = login
	}
	// Register as part of accepting the exchange, before waiting on the
	// caller. The root owns validation and the durable commit from here.
	call := m.startDeviceLoginLocked(generation, code.DeviceCode, login)
	m.mu.Unlock()
	return m.waitDeviceLogin(ctx, generation, call)
}

func (m *Manager) startDeviceLoginLocked(generation uint64, code string, login *deviceLogin) *deviceLoginCall {
	if login.call != nil {
		return login.call
	}
	call := &deviceLoginCall{done: make(chan struct{})}
	err := m.deps.Spawn(m.deps.Root, func(root context.Context) {
		work, cancel := context.WithTimeout(root, 30*time.Second)
		defer cancel()
		err := m.validateDeviceLogin(work, login)
		m.mu.Lock()
		defer m.mu.Unlock()
		login.call = nil
		switch {
		case generation != m.generation:
			call.err = errSessionReplaced
		case deviceRejected(err):
			delete(m.deviceLogins, code)
			call.err = errors.Join(ErrNoValidCredentials, err)
		case err != nil:
			call.err = err
		default:
			call.session, call.err = m.commitDeviceLoginLocked(work, login)
		}
		close(call.done)
	})
	if err != nil {
		call.err = err
		close(call.done)
	} else {
		login.call = call
	}
	return call
}

func (m *Manager) validateDeviceLogin(ctx context.Context, login *deviceLogin) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.needsRefresh(login.creds, true) {
		creds, err := m.rotateDevice(ctx, login.creds)
		if err != nil {
			return err
		}
		login.creds = creds
		login.validated = false
		if m.needsRefresh(creds, true) {
			return errDeviceAccessExpired
		}
	}
	if !login.validated {
		user, err := m.deps.Validate(ctx, login.creds.AccessToken)
		if err != nil {
			return err
		}
		login.user, login.validated = user, true
	}
	return nil
}

func (m *Manager) commitDeviceLoginLocked(ctx context.Context, login *deviceLogin) (models.AuthSession, error) {
	if err := ctx.Err(); err != nil {
		return models.AuthSession{}, err
	}
	if m.needsRefresh(login.creds, true) {
		return models.AuthSession{}, errDeviceAccessExpired
	}
	if err := m.deps.Credentials.SaveDeviceCredentials(login.creds); err != nil {
		return models.AuthSession{}, &CredentialPersistenceError{Err: err}
	}
	m.replaceLocked()
	m.creds = new(login.creds)
	m.session = models.AuthSession{Method: models.AuthMethodDevice, Token: login.creds.AccessToken, User: login.user}
	return displaySession(m.session), nil
}

func (m *Manager) waitDeviceLogin(ctx context.Context, generation uint64, call *deviceLoginCall) (*models.AuthSession, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-m.deps.Root.Done():
		return nil, m.deps.Root.Err()
	case <-call.done:
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := m.deps.Root.Err(); err != nil {
		return nil, err
	}
	if call.err != nil {
		return nil, call.err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.generation != generation+1 {
		return nil, errSessionReplaced
	}
	return new(call.session), nil
}

func (m *Manager) ClearPrivateToken() error { return m.deps.Preferences.SavePrivateToken("") }
