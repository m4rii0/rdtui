package tui

import (
	"time"

	tea "charm.land/bubbletea/v2"
)

type flashLevel int

const (
	flashInfo flashLevel = iota
	flashSuccess
	flashWarn
	flashError
)

type flashState struct {
	message string
	level   flashLevel
	id      flashTimeoutMsg
}

type flashTimeoutMsg uint64

const flashDuration = 3 * time.Second

func (m *Model) setFlash(level flashLevel, msg string) tea.Cmd {
	id := m.flash.id + 1
	m.flash = flashState{
		message: msg,
		level:   level,
		id:      id,
	}
	return tea.Tick(flashDuration, func(time.Time) tea.Msg { return id })
}

func (m *Model) clearFlash() {
	m.flash = flashState{id: m.flash.id}
}

func renderFlash(m Model) string {
	if m.flash.message == "" {
		return ""
	}
	var style = infoStyle
	switch m.flash.level {
	case flashSuccess:
		style = okStyle
	case flashError:
		style = errorStyle
	case flashWarn:
		style = warnStyle
	}
	return style.Render("  ▸ " + m.flash.message)
}
