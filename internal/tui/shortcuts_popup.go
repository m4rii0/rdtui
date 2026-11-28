package tui

func overlayShortcutDefs(m Model) []shortcutDef {
	if m.missingPickerSource() {
		return []shortcutDef{shortcut(actionPopupCancel, shortcutGroupNavigation, 0, []string{"esc"}, "esc", "dismiss")}
	}
	if (m.mode == modeSelectFiles || m.mode == modeChooseTarget) && m.pickerCheck.InFlight {
		return []shortcutDef{shortcut(actionPopupCancel, shortcutGroupNavigation, 0, []string{"esc"}, "esc", "cancel")}
	}
	switch m.mode {
	case modeSort:
		return []shortcutDef{
			shortcut(actionSortUp, shortcutGroupNavigation, 0, []string{"up", "k"}, "↑/k", "up"),
			shortcut(actionSortDown, shortcutGroupNavigation, 1, []string{"down", "j"}, "↓/j", "down"),
			shortcut(actionSortApply, shortcutGroupActions, 2, []string{"enter"}, "enter", "apply"),
			shortcut(actionSortCancel, shortcutGroupNavigation, 3, []string{"esc"}, "esc", "cancel"),
		}
	case modeQuitConfirm:
		return []shortcutDef{
			shortcut(actionQuitConfirm, shortcutGroupActions, 0, []string{"y"}, "y", "quit"),
			shortcut(actionQuitCancel, shortcutGroupNavigation, 1, []string{"n", "enter", "esc"}, "n/enter/esc", "stay"),
		}
	case modeSelectFiles, modeBulkSelectFiles, modeBulkFiles:
		return selectionShortcutDefs("confirm")
	case modeDelete:
		return deletePopupShortcutDefs()
	case modeChooseTarget:
		return targetPickerShortcutDefs()
	case modeOverwrite:
		return overwriteShortcutDefs()
	case modeShowURL:
		return showURLShortcutDefs()
	case modeBulkOrder:
		return bulkOrderShortcutDefs()
	case modeBulkConfirm:
		return bulkConfirmShortcutDefs()
	case modeBulkCleanup:
		return selectionShortcutDefs("delete")
	default:
		return nil
	}
}

func selectionShortcutDefs(confirm string) []shortcutDef {
	return []shortcutDef{
		shortcut(actionMoveUp, shortcutGroupNavigation, 0, []string{"up", "k"}, "↑/k", "up").hiddenFromHelp().withFooter(false),
		shortcut(actionMoveDown, shortcutGroupNavigation, 1, []string{"down", "j"}, "↓/j", "down").hiddenFromHelp().withFooter(false),
		helpOnlyShortcut(shortcutGroupNavigation, 2, "↑↓ j/k", "move"),
		shortcut(actionToggleSelection, shortcutGroupSelection, 10, []string{"space"}, "space", "toggle"),
		shortcut(actionSelectAll, shortcutGroupSelection, 11, []string{"ctrl+a"}, "ctrl+a", "all"),
		shortcut(actionClearSelection, shortcutGroupSelection, 12, []string{"ctrl+d"}, "ctrl+d", "clear"),
		shortcut(actionPopupConfirm, shortcutGroupActions, 20, []string{"enter"}, "enter", confirm),
		shortcut(actionPopupCancel, shortcutGroupNavigation, 21, []string{"esc"}, "esc", "cancel"),
	}
}

func targetPickerShortcutDefs() []shortcutDef {
	return []shortcutDef{
		shortcut(actionMoveUp, shortcutGroupNavigation, 0, []string{"up", "k"}, "↑/k", "up").hiddenFromHelp().withFooter(false),
		shortcut(actionMoveDown, shortcutGroupNavigation, 1, []string{"down", "j"}, "↓/j", "down").hiddenFromHelp().withFooter(false),
		helpOnlyShortcut(shortcutGroupNavigation, 2, "↑↓ j/k", "navigate"),
		shortcut(actionPopupConfirm, shortcutGroupActions, 10, []string{"enter"}, "enter", "confirm"),
		shortcut(actionPopupCancel, shortcutGroupNavigation, 11, []string{"esc"}, "esc", "cancel"),
	}
}

func deletePopupShortcutDefs() []shortcutDef {
	return []shortcutDef{
		shortcut(actionPopupConfirm, shortcutGroupActions, 0, []string{"y", "enter"}, "y/enter", "delete"),
		shortcut(actionPopupCancel, shortcutGroupNavigation, 1, []string{"n", "esc"}, "n/esc", "cancel"),
	}
}

func overwriteShortcutDefs() []shortcutDef {
	return []shortcutDef{
		shortcut(actionPopupConfirm, shortcutGroupActions, 0, []string{"y", "enter"}, "y/enter", "download again"),
		shortcut(actionPopupCancel, shortcutGroupNavigation, 1, []string{"n", "esc"}, "n/esc", "cancel"),
	}
}

func showURLShortcutDefs() []shortcutDef {
	return []shortcutDef{
		shortcut(actionPopupCancel, shortcutGroupNavigation, 0, []string{"enter", "esc"}, "enter/esc", "close"),
	}
}

func bulkOrderShortcutDefs() []shortcutDef {
	return []shortcutDef{
		shortcut(actionMoveUp, shortcutGroupNavigation, 0, []string{"up", "k"}, "↑/k", "up").hiddenFromHelp().withFooter(false),
		shortcut(actionMoveDown, shortcutGroupNavigation, 1, []string{"down", "j"}, "↓/j", "down").hiddenFromHelp().withFooter(false),
		helpOnlyShortcut(shortcutGroupNavigation, 2, "↑↓ j/k", "navigate"),
		shortcut(actionMoveItemUp, shortcutGroupSelection, 10, []string{"ctrl+up", "K"}, "K", "move up"),
		shortcut(actionMoveItemDown, shortcutGroupSelection, 11, []string{"ctrl+down", "J"}, "J", "move down"),
		shortcut(actionPopupConfirm, shortcutGroupActions, 20, []string{"enter"}, "enter", "confirm"),
		shortcut(actionPopupCancel, shortcutGroupNavigation, 21, []string{"esc"}, "esc", "cancel"),
	}
}

func bulkConfirmShortcutDefs() []shortcutDef {
	return []shortcutDef{
		shortcut(actionPopupConfirm, shortcutGroupActions, 0, []string{"y", "enter"}, "y/enter", "download"),
		shortcut(actionPopupCancel, shortcutGroupNavigation, 1, []string{"n", "esc"}, "n/esc", "cancel"),
	}
}
