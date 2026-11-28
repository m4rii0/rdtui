package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/m4rii0/rdtui/internal/app"
	"github.com/m4rii0/rdtui/pkg/models"
)

func (m Model) standaloneStarting() bool {
	return m.admission.InFlight && !m.bulk.ownsAdmission()
}

func (m Model) activityMode() mode {
	if m.standaloneStarting() {
		return modeDownload
	}
	if m.activityIsQueue() {
		return modeBulkDownload
	}
	if m.download != nil {
		return modeDownload
	}
	return ""
}

func (m Model) activityIsQueue() bool {
	b := m.bulk
	if b == nil || (!b.Starting && b.QueueID == 0) {
		return false
	}
	if !b.isFinished() {
		return true
	}
	return m.download == nil || (b.Snapshot.Download != nil && b.Snapshot.Download.Ref == m.downloadRef)
}

func (m Model) hasActiveWork() bool {
	return m.admission.InFlight || m.bulk.ownsAdmission() || (m.download != nil && !m.download.IsTerminal())
}

func activityBase(md mode) bool {
	switch md {
	case modeMain, modeSearch, modeDetail, modeDownload, modeBulkDownload:
		return true
	}
	return false
}

func activityShortcutContext(md mode) bool {
	return activityBase(md) && md != modeSearch
}

func renderActivity(m Model, width int) string {
	prefix := "Activity · "
	if activityShortcutContext(m.mode) {
		prefix = "a activity · "
	}
	text := "No active download"
	switch m.activityMode() {
	case modeBulkDownload:
		b := m.bulk
		s := b.Snapshot
		switch {
		case b.Starting:
			text = "Queue starting"
		case s.Finished:
			ok, failed, skipped := b.resultCounts()
			state := "Queue finished"
			if s.StopErr != nil {
				state = "Queue stopped"
			}
			text = state + " · " + bulkSummaryLine(ok, failed, skipped)
			if canceled := b.canceledCount(); canceled > 0 {
				text += fmt.Sprintf(" · %d canceled", canceled)
			}
		case s.CurrentIndex >= 0 && s.CurrentIndex < len(s.Items):
			item := s.Items[s.CurrentIndex]
			label := bulkItemLabel(bulkQueueItem{Target: item.Item.Target, TorrentName: item.Item.TorrentName})
			status := string(item.Status)
			if item.Status == app.QueueItemActive && s.Download != nil {
				status = activityDownloadStats(s.Download.Download.Status, s.Download.Download.Progress(), s.Download.Download.DownloadSpeed, s.Download.Download.TotalLength)
			}
			text = fmt.Sprintf("Queue %d/%d · %s · %s", s.CurrentIndex+1, len(s.Items), status, label)
		default:
			text = "Queue waiting"
		}
	case modeDownload:
		if m.standaloneStarting() {
			text = "Starting download"
			break
		}
		d := m.download
		text = activityDownloadStats(d.Status, d.Progress(), d.DownloadSpeed, d.TotalLength) + " · " + d.Filename
		if m.observationFailed && !d.IsTerminal() {
			text = "Status unavailable; retrying · " + text
		}
	}
	return oneLine(infoStyle.Render(prefix+text), width)
}

func activityDownloadStats(status models.ManagedDownloadStatus, pct float64, speed, total int64) string {
	text := string(status)
	if total > 0 {
		text += fmt.Sprintf(" · %.1f%%", pct)
	}
	if speed > 0 {
		text += " · " + humanBytes(speed) + "/s"
	}
	return text
}

func (m Model) openActivity() (tea.Model, tea.Cmd) {
	if target := m.activityMode(); target != "" {
		m.showDownloadScreen(target)
	}
	return m, nil
}

func (m Model) activityIssue() string {
	screen := m.mode
	if screen != modeBulkDownload && screen != modeDownload {
		screen = m.activityMode()
	}
	switch screen {
	case modeBulkDownload:
		if m.bulk != nil && m.bulk.Snapshot.StopErr != nil {
			return "Queue stopped: " + m.bulk.Snapshot.StopErr.Error()
		}
	case modeDownload:
		if !m.standaloneStarting() && m.download != nil && m.download.IsComplete() && m.downloadBackendErr != nil {
			return m.downloadBackendErr.Error()
		}
	}
	return ""
}

func activityFooter(m Model, width int) string {
	defs := m.renderShortcutDefs()
	if m.mode == modeMain && m.batchMode {
		return renderBatchFooter(defs, m, width)
	}
	var primary, filtered []shortcutDef
	list := m.mode == modeMain || m.mode == modeSearch
	for _, def := range defs {
		movement := list && (def.action == actionMoveUp || def.action == actionMoveDown || (def.action == "" && def.binding.Help().Desc == "move"))
		if def.action == actionOpenActivity || def.action == actionToggleHelp {
			primary = append(primary, def)
		} else if !movement {
			filtered = append(filtered, def)
		}
	}
	var parts []string
	if len(primary) != 0 {
		parts = append(parts, renderShortcutFooter(primary, m))
	}
	if list {
		parts = append(parts, "↑↓ move")
	}
	parts = append(parts, renderShortcutFooter(filtered, m))
	return oneLine(strings.Join(parts, " · "), width)
}

func renderBatchFooter(defs []shortcutDef, m Model, width int) string {
	var primary, other []shortcutDef
	for _, def := range defs {
		switch def.action {
		case actionBatchMark, actionBatchAll, actionExitBatch:
			primary = append(primary, def)
		default:
			other = append(other, def)
		}
	}
	essential := renderShortcutFooter(primary, m)
	if lipgloss.Width(essential) > width {
		for i := range primary {
			switch primary[i].action {
			case actionBatchAll:
				primary[i].binding.SetHelp("^A", "all")
			case actionExitBatch:
				primary[i].binding.SetHelp("esc", "exit")
			}
		}
		essential = renderShortcutFooter(primary, m)
	}
	return oneLine(essential+" · "+renderShortcutFooter(other, m), width)
}

func finishWorkbench(m Model, lines []string, width int) string {
	height := 0
	capacity := max(1, len(lines))
	if m.height > 0 {
		height = max(1, m.height-6)
		capacity = height
	}
	content := make([]string, 0, capacity+4)
blocks:
	for _, block := range lines {
		for line := range strings.SplitSeq(block, "\n") {
			if height > 0 && len(content) == height {
				content[height-1] = mutedStyle.Render("...")
				break blocks
			}
			content = append(content, line)
		}
	}
	if len(content) == 0 {
		content = append(content, "")
	}
	content = fitLines(content, height)
	content = append(content, renderActivity(m, width), renderFeedback(m, width), dividerLine(width), activityFooter(m, width))
	for i := range content {
		content[i] = oneLine(content[i], width)
	}
	return strings.Join(content, "\n")
}
