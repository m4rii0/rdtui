package tui

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/clipperhouse/uax29/v2/graphemes"
	"github.com/m4rii0/rdtui/pkg/models"
	"github.com/sahilm/fuzzy"
)

const (
	colStatus   = 0
	colProgress = 1
	colSize     = 2
	colName     = 3
	colAdded    = 4
	columnCount = 5
)

type columnSpec struct {
	Index      int
	Label      string
	Width      int
	AlignRight bool
}

func tableColumns(totalWidth int, showScrollbar bool) []columnSpec {
	if showScrollbar {
		totalWidth -= 2
	}
	totalWidth = max(0, totalWidth)
	if totalWidth < 3 {
		return []columnSpec{{Index: colName, Label: "Name", Width: totalWidth}}
	}
	statusW := 10
	if totalWidth < 40 {
		statusW = min(6, max(1, totalWidth/3))
	}
	cols := []columnSpec{{Index: colStatus, Label: "Status", Width: statusW}}
	if totalWidth >= 40 {
		cols = append(cols, columnSpec{Index: colProgress, Label: "%", Width: 6, AlignRight: true})
	}
	if totalWidth >= 60 {
		cols = append(cols, columnSpec{Index: colSize, Label: "Size", Width: 9, AlignRight: true})
	}
	cols = append(cols, columnSpec{Index: colName, Label: "Name"})
	if totalWidth >= 80 {
		cols = append(cols, columnSpec{Index: colAdded, Label: "Added", Width: 16, AlignRight: true})
	}
	remaining := totalWidth - (len(cols) - 1)
	for _, col := range cols {
		remaining -= col.Width
	}
	for i := range cols {
		if cols[i].Index == colName {
			cols[i].Width = max(0, remaining)
		}
	}
	return cols
}

func columnLabel(col int) string {
	switch col {
	case colStatus:
		return "Status"
	case colProgress:
		return "Progress"
	case colSize:
		return "Size"
	case colAdded:
		return "Added"
	case colName:
		return "Name"
	default:
		return ""
	}
}

func sortTorrents(torrents []models.Torrent, col int, ascending bool) {
	slices.SortStableFunc(torrents, func(a, b models.Torrent) int {
		order := compareByColumn(a, b, col)
		if order != 0 {
			if ascending {
				return order
			}
			return -order
		}
		if order := b.Added.Compare(a.Added); order != 0 {
			return order
		}
		return cmp.Compare(a.Filename, b.Filename)
	})
}

func compareByColumn(a, b models.Torrent, col int) int {
	switch col {
	case colStatus:
		return torrentStatusRank(a.Status) - torrentStatusRank(b.Status)
	case colProgress:
		if a.Progress < b.Progress {
			return -1
		}
		if a.Progress > b.Progress {
			return 1
		}
		return 0
	case colSize:
		return cmp.Compare(a.Bytes, b.Bytes)
	case colAdded:
		return a.Added.Compare(b.Added)
	case colName:
		return cmp.Compare(a.Filename, b.Filename)
	default:
		return 0
	}
}

func torrentStatusRank(status string) int {
	switch status {
	case "downloading":
		return 0
	case "queued", "compressing", "uploading":
		return 1
	case "waiting_files_selection", "magnet_conversion":
		return 2
	case "downloaded":
		return 3
	case "error", "dead", "virus", "magnet_error":
		return 5
	default:
		return 4
	}
}

func renderTableHeader(columns []columnSpec, sortCol int, sortAsc bool, width int) string {
	cells := make([]string, len(columns))
	for i, col := range columns {
		label := col.Label
		if col.Index == sortCol {
			if sortAsc {
				label += "↑"
			} else {
				label += "↓"
			}
		}
		padded := padVisual(label, col.Width, col.AlignRight)
		if col.Index == sortCol {
			cells[i] = headerSelColStyle.Render(padded)
		} else {
			cells[i] = headerRowStyle.Render(padded)
		}
	}
	return truncateLine(strings.Join(cells, " "), width)
}

func renderTableRow(torrent models.Torrent, columns []columnSpec, matchIndices []int, selected bool) string {
	var fm [columnCount][]int
	if len(matchIndices) > 0 {
		fm = fieldMatchIndices(torrent, matchIndices)
	}
	cells := make([]string, len(columns))
	for i, col := range columns {
		var value string
		switch col.Index {
		case colStatus:
			plain := highlightChars(statusLabelForSearch(torrent.Status), fm[colStatus])
			if col.Width > 6 {
				plain = statusLabelPrefix(torrent.Status) + plain
			}
			value = styledStatusLabel(torrent.Status, plain)
		case colProgress:
			value = highlightChars(formatProgress(torrent.Progress), fm[colProgress])
		case colSize:
			value = highlightChars(humanBytes(torrent.Bytes), fm[colSize])
		case colAdded:
			value = highlightChars(formatAddedTime(torrent.Added), fm[colAdded])
		case colName:
			value = highlightChars(torrent.Filename, fm[colName])
			if selected {
				value = selectedStyle.Render(value)
			}
		}
		cells[i] = padVisual(oneLine(value, col.Width), col.Width, col.AlignRight)
	}
	return strings.Join(cells, " ")
}

func padVisual(content string, width int, alignRight bool) string {
	visual := lipgloss.Width(content)
	if visual > width {
		return ansi.Truncate(content, width, "…")
	}
	pad := strings.Repeat(" ", width-visual)
	if alignRight {
		return pad + content
	}
	return content + pad
}

func statusLabelPrefix(status string) string {
	switch status {
	case "downloaded":
		return "✓ "
	case "downloading":
		return "● "
	case "queued", "compressing", "uploading":
		return "◌ "
	case "waiting_files_selection", "magnet_conversion":
		return "◐ "
	case "error", "dead", "virus", "magnet_error":
		return "✗ "
	default:
		return ""
	}
}

// statusLabelForSearch omits decoration that is not part of the searchable text.
func statusLabelForSearch(status string) string {
	switch status {
	case "downloaded":
		return "DONE"
	case "downloading":
		return "DL"
	case "queued":
		return "QD"
	case "compressing":
		return "CMP"
	case "uploading":
		return "UL"
	case "waiting_files_selection":
		return "WAIT"
	case "magnet_conversion":
		return "MAG"
	case "error":
		return "ERR"
	case "dead":
		return "DEAD"
	case "virus":
		return "VIRUS"
	case "magnet_error":
		return "MAGERR"
	default:
		return status
	}
}

func torrentMatchFields(t models.Torrent) [columnCount]string {
	return [columnCount]string{
		colStatus:   statusLabelForSearch(t.Status),
		colProgress: formatProgress(t.Progress),
		colSize:     humanBytes(t.Bytes),
		colName:     t.Filename,
		colAdded:    formatAddedTime(t.Added),
	}
}

func torrentMatchString(t models.Torrent) string {
	fields := torrentMatchFields(t)
	return strings.Join(fields[:], " ")
}

type filterResult struct {
	torrent models.Torrent
	indices []int
}

// filterTorrentsWithMatches keeps the torrents that match every
// whitespace-separated term of query, in their original order.
func filterTorrentsWithMatches(torrents []models.Torrent, query string) []filterResult {
	source := make([]string, len(torrents))
	for i, t := range torrents {
		source[i] = torrentMatchString(t)
	}
	terms := strings.Fields(query)
	matchedTerms := make([]int, len(torrents))
	indices := make([][]int, len(torrents))
	for _, term := range terms {
		if !strings.ContainsFunc(term, unicode.IsLetter) {
			for i, text := range source {
				if found := literalMatchIndices(text, term); len(found) > 0 {
					matchedTerms[i]++
					indices[i] = append(indices[i], found...)
				}
			}
			continue
		}
		for _, match := range fuzzy.Find(term, source) {
			matchedTerms[match.Index]++
			indices[match.Index] = append(indices[match.Index], match.MatchedIndexes...)
		}
	}
	result := make([]filterResult, 0, len(torrents))
	for i, t := range torrents {
		if matchedTerms[i] != len(terms) {
			continue
		}
		slices.Sort(indices[i])
		merged := joinAdjacentMatches(source[i], slices.Compact(indices[i]))
		result = append(result, filterResult{torrent: t, indices: merged})
	}
	return result
}

// joinAdjacentMatches adds the single space between two matched runes, so a
// phrase typed as several terms is highlighted without gaps.
func joinAdjacentMatches(text string, indices []int) []int {
	joined := make([]int, 0, len(indices))
	for i, index := range indices {
		if i > 0 {
			_, size := utf8.DecodeRuneInString(text[indices[i-1]:])
			if space := indices[i-1] + size; space+1 == index && text[space] == ' ' {
				joined = append(joined, space)
			}
		}
		joined = append(joined, index)
	}
	return joined
}

// literalMatchIndices returns the byte offset of each rune in every occurrence
// of term. Dates, times, and numbers use it because their characters appear
// scattered through almost every row, so a fuzzy match would accept nearly all
// of them. A term has no spaces, so an occurrence never spans two fields.
func literalMatchIndices(text, term string) []int {
	var indices []int
	for start := 0; ; {
		offset := strings.Index(text[start:], term)
		if offset < 0 {
			return indices
		}
		start += offset
		for i := range term {
			indices = append(indices, start+i)
		}
		start += len(term)
	}
}

func (m Model) visibleTorrents() []models.Torrent {
	if m.filterApplied || m.mode == modeSearch {
		return m.filteredTorrents
	}
	return m.torrents
}

func (m *Model) applyFilter() {
	query := m.searchInput.Value()
	if query == "" {
		m.filteredTorrents = slices.Clone(m.torrents)
		m.filterMatches = nil
	} else {
		results := filterTorrentsWithMatches(m.torrents, query)
		m.filteredTorrents = make([]models.Torrent, len(results))
		m.filterMatches = make(map[string][]int, len(results))
		for i, r := range results {
			m.filteredTorrents[i] = r.torrent
			m.filterMatches[r.torrent.ID] = r.indices
		}
	}
	sortTorrents(m.filteredTorrents, m.sortColumn, m.sortAscending)
	if m.selectedIdx >= len(m.filteredTorrents) {
		m.selectedIdx = max(0, len(m.filteredTorrents)-1)
	}
}

// indices are the increasing byte offsets of matched runes. Style whole
// graphemes so ANSI escapes do not split what the terminal treats as one cell.
func highlightChars(s string, indices []int) string {
	if len(indices) == 0 {
		return s
	}
	var b strings.Builder
	start, next := 0, 0
	matching := false
	for clusters := graphemes.FromString(s); clusters.Next(); {
		offset := clusters.Start()
		matched := next < len(indices) && indices[next] < clusters.End()
		for next < len(indices) && indices[next] < clusters.End() {
			next++
		}
		if matched == matching {
			continue
		}
		b.WriteString(s[start:offset])
		if matched {
			b.WriteString(matchHighlightSGR)
		} else {
			b.WriteString(ansi.ResetStyle)
		}
		start, matching = offset, matched
	}
	b.WriteString(s[start:])
	if matching {
		b.WriteString(ansi.ResetStyle)
	}
	return b.String()
}

func fieldMatchIndices(t models.Torrent, matchIndices []int) [columnCount][]int {
	var result [columnCount][]int
	start, next := 0, 0
	for col, field := range torrentMatchFields(t) {
		end := start + len(field)
		for next < len(matchIndices) && matchIndices[next] < end {
			result[col] = append(result[col], matchIndices[next]-start)
			next++
		}
		// Ignore matches on the single space between fields.
		if next < len(matchIndices) && matchIndices[next] == end {
			next++
		}
		if next == len(matchIndices) {
			break
		}
		start = end + 1
	}
	return result
}
