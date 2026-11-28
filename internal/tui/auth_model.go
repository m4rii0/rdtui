package tui

import (
	"context"
	"errors"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/m4rii0/rdtui/internal/app"
	"github.com/m4rii0/rdtui/internal/auth"
	"github.com/m4rii0/rdtui/internal/realdebrid"
	"github.com/m4rii0/rdtui/pkg/models"
)

type AuthService interface {
	Bootstrap(context.Context) (*models.AuthSession, error)
	AuthenticateWithToken(context.Context, string, bool) (*models.AuthSession, error)
	StartDeviceFlow(context.Context) (models.DeviceCode, error)
	CompleteDeviceFlow(context.Context, models.DeviceCode) (*models.AuthSession, error)
}

// AuthState reads the session owner's current state, not the UI's older display
// snapshot. It resolves delayed authentication results and rejections.
type AuthState interface {
	Snapshot() models.AuthSession
}

type authModel struct {
	authService    AuthService
	authState      AuthState
	auth           asyncRequest
	session        *models.AuthSession
	deviceCode     *models.DeviceCode
	retryBootstrap bool
	retryDevice    bool
}

const unsavedCredentials = "Credentials have not been saved"

func (a *authModel) update(m *Model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case bootstrapMsg:
		if errors.Is(msg.err, auth.ErrSessionReplaced) {
			return a.sessionSuperseded(m)
		}
		a.auth.invalidate()
		retrying := a.retryBootstrap
		a.retryBootstrap = false
		m.loading = false
		if msg.err == nil {
			return m.sessionAvailable(msg.session)
		}
		m.mode = modeAuthChoice
		m.status = "Choose an authentication method"
		switch {
		case errors.Is(msg.err, auth.ErrNoValidCredentials):
			m.errText = ""
		default:
			m.errText = "Could not restore saved credentials"
			if _, ok := errors.AsType[*auth.CredentialPersistenceError](msg.err); ok {
				m.errText = unsavedCredentials
				a.retryBootstrap = true
				m.status = "Retry saving credentials with r or enter"
			} else if retrying {
				a.retryBootstrap = true
				m.status = "Retry restoring credentials with r or enter"
			}
		}
	case authMsg:
		if errors.Is(msg.err, auth.ErrSessionReplaced) {
			return a.sessionSuperseded(m)
		}
		a.auth.invalidate()
		m.loading = false
		if msg.err != nil {
			// Error bodies can echo all or part of the submitted credential.
			m.errText = "Private token authentication failed"
			if _, ok := errors.AsType[*auth.CredentialPersistenceError](msg.err); ok {
				m.errText = "Could not save the private token"
			}
			return nil
		}
		return m.sessionAvailable(msg.session)
	case deviceStartMsg:
		m.loading = false
		a.retryDevice = false
		if msg.err != nil {
			m.errText = "Could not start device authentication"
			m.mode = modeAuthChoice
			return nil
		}
		a.deviceCode = new(msg.code)
		m.mode = modeDeviceAuth
		m.status = "Finish device authorization in your browser"
		m.errText = ""
		return m.after(time.Duration(max(1, msg.code.Interval))*time.Second, devicePollTickMsg{requestID{a.auth.Generation}})
	case devicePollMsg:
		if msg.err == nil {
			a.auth.invalidate()
			return m.sessionAvailable(msg.session)
		}
		if errors.Is(msg.err, auth.ErrSessionReplaced) {
			return a.sessionSuperseded(m)
		}
		if _, ok := errors.AsType[*auth.CredentialPersistenceError](msg.err); ok {
			// The manager retains this validated candidate and retries the
			// save before using OAuth to renew expired access.
			a.retryDevice = true
			m.errText = unsavedCredentials
			m.status = "Retry saving credentials with r or enter"
			return nil
		}
		if a.retryDevice && a.deviceCode != nil && !errors.Is(msg.err, auth.ErrNoValidCredentials) {
			m.errText = "Could not finish device authentication; retry with r or enter"
			return nil
		}
		if errors.Is(msg.err, realdebrid.ErrAuthorizationPending) {
			if a.deviceCode != nil && time.Since(a.deviceCode.RequestedAt) < time.Duration(a.deviceCode.ExpiresIn)*time.Second {
				return m.after(time.Duration(max(1, a.deviceCode.Interval))*time.Second, devicePollTickMsg{requestID{a.auth.Generation}})
			}
			m.errText = "device code expired"
		} else {
			m.errText = "Device authentication failed"
		}
		m.mode = modeAuthChoice
		a.deviceCode = nil
		a.retryDevice = false
	case devicePollTickMsg:
		if a.auth.current(msg.request) && !a.auth.InFlight && a.deviceCode != nil && m.mode == modeDeviceAuth {
			return m.pollDevice()
		}
	}
	return nil
}

func (a *authModel) sessionSuperseded(m *Model) tea.Cmd {
	a.auth.invalidate()
	m.loading = false
	if a.authState != nil {
		session := a.authState.Snapshot()
		switch session.Method {
		case models.AuthMethodToken, models.AuthMethodDevice:
			return m.sessionAvailable(&session)
		}
	}
	a.session, a.deviceCode = nil, nil
	a.retryBootstrap, a.retryDevice = false, false
	m.mode = modeAuthChoice
	m.resetInput()
	m.status = "Choose an authentication method"
	m.errText = "Session changed; sign in again"
	return nil
}

func (m *Model) sessionAvailable(session *models.AuthSession) tea.Cmd {
	m.session, m.deviceCode = session, nil
	m.retryBootstrap, m.retryDevice = false, false
	m.observationPaused = false
	m.mode = modeMain
	m.resetInput()
	m.status = "Authenticated as " + session.User.Username
	m.errText = ""
	var admissionFeedback tea.Cmd
	if m.admissionErr != nil {
		admissionFeedback = m.setFlash(flashWarn, "Download start failed: "+m.admissionErr.Error())
		m.admissionErr = nil
	}
	return tea.Batch(m.refresh(), m.pollBulkQueue(), m.pollDownload(), admissionFeedback)
}

func (m *Model) pollDevice() tea.Cmd {
	if m.auth.InFlight || m.deviceCode == nil {
		return nil
	}
	return m.beginFeature(authFeature, func(ctx context.Context) tea.Cmd {
		return pollDeviceCmd(ctx, m.runtime, m.authService, *m.deviceCode)
	})
}

func bootstrapCmd(ctx context.Context, runtime *app.Runtime, service AuthService) tea.Cmd {
	return operationCmd(ctx, runtime, func(ctx context.Context) tea.Msg {
		session, err := service.Bootstrap(ctx)
		return bootstrapMsg{session: session, err: err}
	})
}

func authTokenCmd(ctx context.Context, runtime *app.Runtime, service AuthService, token string) tea.Cmd {
	return operationCmd(ctx, runtime, func(ctx context.Context) tea.Msg {
		session, err := service.AuthenticateWithToken(ctx, token, true)
		return authMsg{session: session, err: err}
	})
}

func startDeviceCmd(ctx context.Context, runtime *app.Runtime, service AuthService) tea.Cmd {
	return operationCmd(ctx, runtime, func(ctx context.Context) tea.Msg {
		code, err := service.StartDeviceFlow(ctx)
		return deviceStartMsg{code: code, err: err}
	})
}

func pollDeviceCmd(ctx context.Context, runtime *app.Runtime, service AuthService, code models.DeviceCode) tea.Cmd {
	return operationCmd(ctx, runtime, func(ctx context.Context) tea.Msg {
		session, err := service.CompleteDeviceFlow(ctx, code)
		return devicePollMsg{session: session, err: err}
	})
}
