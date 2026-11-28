package tui

import (
	"strings"
	"testing"
	"testing/synctest"
)

func TestFlashExpiresOnlyItsOwnMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := Model{mode: modeMain, width: 100, height: 24}
		first := m.setFlash(flashInfo, "first notice")
		second := m.setFlash(flashInfo, "second notice")
		updated, _ := m.Update(first())
		m = updated.(Model)
		if !strings.Contains(renderView(m), "second notice") {
			t.Fatal("earlier timeout cleared the current notice")
		}
		updated, _ = m.Update(second())
		if strings.Contains(renderView(updated.(Model)), "second notice") {
			t.Fatal("notice survived its own timeout")
		}
	})
}
