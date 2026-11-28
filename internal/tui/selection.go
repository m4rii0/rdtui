package tui

import "github.com/m4rii0/rdtui/pkg/models"

func (m *Model) applySelectionAction(action shortcutAction) {
	switch m.mode {
	case modeSelectFiles:
		action.selectFiles(m.selector.Selected, m.selector.Files, m.selector.Cursor)
	case modeBulkSelectFiles:
		if plan := m.bulkSelect.currentPlan(); plan != nil {
			action.selectFiles(plan.Selected, plan.Files, m.bulkSelect.FileCursor)
		}
	case modeBulkFiles:
		if plan := m.bulk.currentFilePlan(); plan != nil {
			action.applySelection(plan.Selected, len(plan.Targets), m.bulk.FileCursor, func(i int) int { return i })
		}
	case modeBulkCleanup:
		if b := m.bulk; b != nil {
			action.applySelection(b.CleanupSelected, len(b.Plans), b.CleanupCursor, func(i int) string { return b.Plans[i].ID })
		}
	}
}

func (action shortcutAction) selectFiles(selected map[int]bool, files []models.TorrentFile, cursor int) {
	action.applySelection(selected, len(files), cursor, func(i int) int { return files[i].ID })
}

func (action shortcutAction) applySelection[ID comparable](selected map[ID]bool, count, cursor int, idAt func(int) ID) {
	switch action {
	case actionToggleSelection:
		if cursor < 0 || cursor >= count {
			return
		}
		id := idAt(cursor)
		if selected[id] {
			delete(selected, id)
		} else {
			selected[id] = true
		}
	case actionSelectAll:
		for i := range count {
			selected[idAt(i)] = true
		}
	case actionClearSelection:
		clear(selected)
	}
}
