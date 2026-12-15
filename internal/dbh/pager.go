package dbh

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rivo/uniseg"
	"golang.org/x/term"
)

func validPagerMode(mode string) bool {
	return mode == "auto" || mode == "on" || mode == "off"
}

func terminalSize(out io.Writer) (width, height int, ok bool) {
	if !isTerminalWriter(out) {
		return 0, 0, false
	}
	f, ok := out.(*os.File)
	if !ok {
		return 0, 0, false
	}
	w, h, err := term.GetSize(int(f.Fd()))
	if err != nil || w <= 0 || h <= 0 {
		return 0, 0, false
	}
	return w, h, true
}

func tableNaturalWidth(columns []string, rows [][]string) int {
	total := 1
	for i, col := range columns {
		w := max(1, cellWidth(col))
		for _, row := range rows {
			if i < len(row) {
				w = max(w, cellWidth(row[i]))
			}
		}
		total += w + 3
	}
	return min(total, 4096)
}

func pagerTerminalSupported(out io.Writer) (width, height int, ok bool) {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb") {
		return 0, 0, false
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return 0, 0, false
	}
	return terminalSize(out)
}

func shouldUsePager(mode string, out io.Writer, columns []string, rows [][]string) bool {
	w, h, ok := pagerTerminalSupported(out)
	if !ok {
		return false
	}
	return shouldUsePagerForSize(mode, w, h, columns, rows)
}

func shouldUsePagerForSize(mode string, width, height int, columns []string, rows [][]string) bool {
	if len(columns) == 0 || mode == "off" || width <= 0 || height <= 0 {
		return false
	}
	if mode == "on" {
		return true
	}
	// auto: prefer the interactive table list whenever there are rows to browse.
	return len(rows) > 0
}

type pagerMatch struct {
	line     int
	colStart int
	colEnd   int
}

type tablePagerModel struct {
	lines           []string
	headerLines     int
	pinnedColWidth  int
	maxWidth        int
	table           string
	rows            int
	cols            int
	elapsed         time.Duration
	hasElapsed      bool
	truncated       bool
	width           int
	height          int
	yOffset         int
	xOffset         int
	searching       bool
	query           string
	matches         []pagerMatch
	matchIdx        int
	rawCols         []string
	rawRows         [][]string
	filteredIdx     []int
	rowStartLines   []int
	colOffsets      []int
	viewer          *jsonViewer
	folded          map[[2]int]bool
	jsonTable       bool
	selected        int
	detailOpen      bool
	detailRow       int
	detailYOffset   int
	filtering       bool
	filterQuery     string
	saving          bool
	savePath        string
	sorting         bool
	sortInput       string
	sortCol         int
	sortDir         int
	detailRawJSON   bool
	detailField     int
	helpOpen        bool
	statusMsg       string
	statusExpiresAt time.Time
	statusTTL       time.Duration
	nowFn           func() time.Time
	copyFn          func(string) error
	refreshFn       func() (pagerSnapshot, error)
}

const defaultStatusTTL = 2 * time.Second

func (m *tablePagerModel) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *tablePagerModel) setStatus(msg string) {
	m.statusMsg = msg
	if msg == "" {
		m.statusExpiresAt = time.Time{}
		return
	}
	ttl := m.statusTTL
	if ttl <= 0 {
		ttl = defaultStatusTTL
	}
	m.statusExpiresAt = m.now().Add(ttl)
}

func (m *tablePagerModel) clearStatus() {
	m.statusMsg = ""
	m.statusExpiresAt = time.Time{}
}

// NextExpiry returns the remaining duration until the active status message
// should clear, or false when no timed status message is active.
func (m *tablePagerModel) NextExpiry(now time.Time) (time.Duration, bool) {
	if m.statusMsg == "" || m.statusExpiresAt.IsZero() {
		return 0, false
	}
	return max(0, m.statusExpiresAt.Sub(now)), true
}

// Expire clears an active status message once its deadline has elapsed.
func (m *tablePagerModel) Expire(now time.Time) bool {
	if m.statusMsg == "" || m.statusExpiresAt.IsZero() || now.Before(m.statusExpiresAt) {
		return false
	}
	m.clearStatus()
	return true
}

func newTablePagerModel(content string, rows, cols int) *tablePagerModel {
	trimmed := strings.TrimSuffix(content, "\n")
	lines := strings.Split(trimmed, "\n")
	maxW := 0
	headerLines := 0
	for i, l := range lines {
		maxW = max(maxW, uniseg.StringWidth(l))
		if headerLines == 0 && strings.HasPrefix(l, "├") && i+1 < len(lines) {
			headerLines = i + 1
		}
	}
	return &tablePagerModel{
		lines:       lines,
		headerLines: headerLines,
		maxWidth:    maxW,
		rows:        rows,
		cols:        cols,
		width:       80,
		height:      24,
		copyFn: func(seq string) error {
			_, err := io.WriteString(os.Stdout, seq)
			return err
		},
	}
}

func (m *tablePagerModel) setSourceData(cols []string, rows [][]string) {
	m.rawCols = cols
	m.rawRows = rows
	m.jsonTable = hasJSON(rows)
	m.folded = make(map[[2]int]bool)
	m.viewer = nil
	m.selected = 0
	m.filteredIdx = make([]int, len(rows))
	for i := range rows {
		m.filteredIdx[i] = i
	}
	m.computeOffsets()
}

func (m *tablePagerModel) computeOffsets() {
	m.colOffsets = nil
	if len(m.lines) > 0 {
		line := m.lines[0]
		skipFirst := m.pinnedColWidth > 0
		searchStart := 0
		for {
			idx := strings.Index(line[searchStart:], "┬")
			if idx < 0 {
				break
			}
			absEnd := searchStart + idx + len("┬")
			if skipFirst {
				skipFirst = false
			} else {
				off := uniseg.StringWidth(line[:absEnd]) - m.pinnedColWidth
				if off > 0 {
					m.colOffsets = append(m.colOffsets, off)
				}
			}
			searchStart = absEnd
		}
	}
	m.rowStartLines = nil
	if m.headerLines > 0 && m.headerLines < len(m.lines) {
		m.rowStartLines = append(m.rowStartLines, m.headerLines)
		for i := m.headerLines + 1; i < len(m.lines); i++ {
			if strings.HasPrefix(m.lines[i], "├") && i+1 < len(m.lines) {
				m.rowStartLines = append(m.rowStartLines, i+1)
			}
		}
	}
}

func (m *tablePagerModel) topVisibleRow() int {
	if len(m.rowStartLines) == 0 || len(m.filteredIdx) == 0 {
		return 0
	}
	target := m.pinnedLines() + m.yOffset
	row := 0
	for i, lineIdx := range m.rowStartLines {
		if lineIdx <= target {
			row = i
		} else {
			break
		}
	}
	if row >= len(m.filteredIdx) {
		row = len(m.filteredIdx) - 1
	}
	return row
}

func (m *tablePagerModel) nextColOffset() int {
	for _, off := range m.colOffsets {
		if off > m.xOffset {
			return min(off, m.maxXOffset())
		}
	}
	return m.maxXOffset()
}

func (m *tablePagerModel) prevColOffset() int {
	for i := len(m.colOffsets) - 1; i >= 0; i-- {
		if m.colOffsets[i] < m.xOffset {
			return m.colOffsets[i]
		}
	}
	return 0
}

func isEmptyOrNullCell(s string) bool {
	return s == "" || strings.EqualFold(s, "NULL")
}

func compareNonNullCells(a, b string) int {
	if fa, errA := strconv.ParseFloat(strings.TrimSpace(a), 64); errA == nil && !math.IsNaN(fa) && !math.IsInf(fa, 0) {
		if fb, errB := strconv.ParseFloat(strings.TrimSpace(b), 64); errB == nil && !math.IsNaN(fb) && !math.IsInf(fb, 0) {
			if c := cmp.Compare(fa, fb); c != 0 {
				return c
			}
			return cmp.Compare(a, b)
		}
	}
	if c := cmp.Compare(strings.ToLower(a), strings.ToLower(b)); c != 0 {
		return c
	}
	return cmp.Compare(a, b)
}

func (m *tablePagerModel) applySort() {
	if m.sortDir == 0 || m.sortCol < 0 || m.sortCol >= len(m.rawCols) {
		return
	}
	col := m.sortCol
	dir := m.sortDir
	slices.SortStableFunc(m.filteredIdx, func(i, j int) int {
		var va, vb string
		if col < len(m.rawRows[i]) {
			va = m.rawRows[i][col]
		}
		if col < len(m.rawRows[j]) {
			vb = m.rawRows[j][col]
		}
		aNull, bNull := isEmptyOrNullCell(va), isEmptyOrNullCell(vb)
		if aNull != bNull {
			if aNull {
				return 1
			}
			return -1
		}
		if aNull && bNull {
			return 0
		}
		return dir * compareNonNullCells(va, vb)
	})
}

func (m *tablePagerModel) focusedCol() int {
	if len(m.rawCols) == 0 {
		return 0
	}
	col := 0
	for i, off := range m.colOffsets {
		if m.xOffset >= off {
			col = i + 1
		}
	}
	return min(col, len(m.rawCols)-1)
}

func (m *tablePagerModel) resolveSortCol(input string) (int, error) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" || len(m.rawCols) == 0 {
		return -1, fmt.Errorf("column name or number required")
	}
	for i, col := range m.rawCols {
		if strings.EqualFold(col, trimmed) {
			return i, nil
		}
	}
	numText := strings.TrimPrefix(trimmed, "#")
	if n, err := strconv.Atoi(numText); err == nil {
		if n >= 1 && n <= len(m.rawCols) {
			return n - 1, nil
		}
		return -1, fmt.Errorf("column #%d out of range (1..%d)", n, len(m.rawCols))
	}
	lower := strings.ToLower(trimmed)
	for i, col := range m.rawCols {
		if strings.HasPrefix(strings.ToLower(col), lower) {
			return i, nil
		}
	}
	for i, col := range m.rawCols {
		if strings.Contains(strings.ToLower(col), lower) {
			return i, nil
		}
	}
	return -1, fmt.Errorf("unknown column %q", trimmed)
}

func (m *tablePagerModel) cycleSortColumn(col int) {
	if col < 0 || col >= len(m.rawCols) {
		return
	}
	if m.sortDir != 0 && m.sortCol == col {
		if m.sortDir == 1 {
			m.sortDir = -1
		} else {
			m.sortDir = 0
		}
	} else {
		m.sortCol = col
		m.sortDir = 1
	}
	m.rebuildFilteredTable()
	switch m.sortDir {
	case 1:
		m.setStatus(fmt.Sprintf("Sorted by %s ↑", m.rawCols[m.sortCol]))
	case -1:
		m.setStatus(fmt.Sprintf("Sorted by %s ↓", m.rawCols[m.sortCol]))
	default:
		m.setStatus("Sort cleared")
	}
}

func (m *tablePagerModel) rebuildFilteredTable() {
	q := strings.ToLower(strings.TrimSpace(m.filterQuery))
	m.filteredIdx = m.filteredIdx[:0]
	for i, row := range m.rawRows {
		if q == "" {
			m.filteredIdx = append(m.filteredIdx, i)
			continue
		}
		matched := false
		for _, cell := range row {
			if strings.Contains(strings.ToLower(cell), q) {
				matched = true
				break
			}
		}
		if matched {
			m.filteredIdx = append(m.filteredIdx, i)
		}
	}
	m.applySort()
	numberedCols := make([]string, len(m.rawCols)+1)
	numberedCols[0] = "No"
	copy(numberedCols[1:], m.rawCols)
	numberedRows := make([][]string, len(m.filteredIdx))
	for i, origIdx := range m.filteredIdx {
		r := make([]string, len(m.rawRows[origIdx])+1)
		r[0] = strconv.Itoa(origIdx + 1)
		summaryCells(r[1:], m.rawRows[origIdx])
		numberedRows[i] = r
	}
	var buf bytes.Buffer
	width := max(tableNaturalWidth(numberedCols, numberedRows), 80)
	_ = renderTable(&buf, numberedCols, numberedRows, width)
	trimmed := strings.TrimSuffix(buf.String(), "\n")
	m.lines = strings.Split(trimmed, "\n")
	m.maxWidth = 0
	m.headerLines = 0
	for i, l := range m.lines {
		m.maxWidth = max(m.maxWidth, uniseg.StringWidth(l))
		if m.headerLines == 0 && strings.HasPrefix(l, "├") && i+1 < len(m.lines) {
			m.headerLines = i + 1
		}
	}
	m.selected = 0
	m.rows = len(m.filteredIdx)
	m.pinFirstColumn()
	m.computeOffsets()
	m.yOffset = 0
	m.xOffset = 0
	m.recomputeMatches()
	m.clamp()
}

func (m *tablePagerModel) saveVisible(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("file path is required")
	}
	var buf bytes.Buffer
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".tsv":
		_, _ = fmt.Fprintln(&buf, tsvLine(m.rawCols))
		for _, idx := range m.filteredIdx {
			_, _ = fmt.Fprintln(&buf, tsvLine(m.rawRows[idx]))
		}
	case ".json":
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		for _, idx := range m.filteredIdx {
			row := m.rawRows[idx]
			obj := make(map[string]string, len(m.rawCols))
			for c, col := range m.rawCols {
				if c < len(row) {
					obj[col] = row[c]
				}
			}
			if err := enc.Encode(obj); err != nil {
				return err
			}
		}
	default:
		w := csv.NewWriter(&buf)
		if err := w.Write(m.rawCols); err != nil {
			return err
		}
		for _, idx := range m.filteredIdx {
			if err := w.Write(m.rawRows[idx]); err != nil {
				return err
			}
		}
		w.Flush()
		if err := w.Error(); err != nil {
			return err
		}
	}
	return writeAtomicFile(path, buf.Bytes())
}

func (m *tablePagerModel) copyText(text, label string) {
	seq := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\x07"
	if m.copyFn != nil {
		if err := m.copyFn(seq); err != nil {
			m.setStatus("Copy failed: " + err.Error())
			return
		}
	}
	m.setStatus(label)
}

func (m *tablePagerModel) copyRow(visibleIdx int) {
	if visibleIdx < 0 || visibleIdx >= len(m.filteredIdx) {
		return
	}
	origIdx := m.filteredIdx[visibleIdx]
	m.copyText(strings.Join(m.rawRows[origIdx], "\t"), fmt.Sprintf("Copied row %d", origIdx+1))
}

func (m *tablePagerModel) copyField(visibleIdx, colIdx int) {
	if visibleIdx < 0 || visibleIdx >= len(m.filteredIdx) || colIdx < 0 || colIdx >= len(m.rawCols) {
		return
	}
	origIdx := m.filteredIdx[visibleIdx]
	val := ""
	if colIdx < len(m.rawRows[origIdx]) {
		val = m.rawRows[origIdx][colIdx]
	}
	m.copyText(val, fmt.Sprintf("Copied %s", m.rawCols[colIdx]))
}

func prettyJSONCell(val string) (string, bool) {
	trimmed := strings.TrimSpace(val)
	if len(trimmed) < 2 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return val, false
	}
	var buf bytes.Buffer
	if err := json.Indent(&buf, []byte(trimmed), "", "  "); err != nil {
		return val, false
	}
	return buf.String(), true
}

func (m *tablePagerModel) detailLayout() ([]string, []int) {
	if len(m.filteredIdx) == 0 || m.detailRow < 0 || m.detailRow >= len(m.filteredIdx) {
		return nil, nil
	}
	row := m.rawRows[m.filteredIdx[m.detailRow]]
	colW := 0
	for _, col := range m.rawCols {
		colW = max(colW, uniseg.StringWidth(col))
	}
	colW = min(colW, max(12, m.width/3))
	valW := max(12, m.width-colW-6)
	var lines []string
	fieldStarts := make([]int, len(m.rawCols))
	for i, col := range m.rawCols {
		fieldStarts[i] = len(lines)
		val := ""
		if i < len(row) {
			val = row[i]
		}
		if !m.detailRawJSON {
			if m.folded[[2]int{m.filteredIdx[m.detailRow], i}] {
				val = "▶ " + parseJSONTree(val).summary()
			} else if formatted, ok := prettyJSONCell(val); ok {
				val = "▼ " + formatted
			}
		}
		wrapped := wrapCell(val, valW)
		if len(wrapped) == 0 {
			wrapped = []string{""}
		}
		marker := "  "
		if i == m.detailField {
			marker = "▸ "
		}
		label := sliceColumns(col, 0, colW)
		pad := strings.Repeat(" ", max(0, colW-uniseg.StringWidth(label)))
		lines = append(lines, marker+label+pad+" │ "+wrapped[0])
		blank := "  " + strings.Repeat(" ", colW) + " │ "
		for _, extra := range wrapped[1:] {
			lines = append(lines, blank+extra)
		}
	}
	return lines, fieldStarts
}

func (m *tablePagerModel) detailLines() []string {
	lines, _ := m.detailLayout()
	return lines
}

func (m *tablePagerModel) Resize(width, height int) {
	m.width = width
	m.height = height
	m.clamp()
}

func (m *tablePagerModel) viewHeight() int {
	return max(1, m.height-2)
}

func (m *tablePagerModel) pinnedLines() int {
	if m.headerLines > 0 && m.viewHeight() > m.headerLines {
		return m.headerLines
	}
	return 0
}

func (m *tablePagerModel) pinFirstColumn() {
	if len(m.lines) == 0 {
		return
	}
	if idx := strings.Index(m.lines[0], "┬"); idx >= 0 {
		m.pinnedColWidth = uniseg.StringWidth(m.lines[0][:idx+len("┬")])
	}
}

// Reserve a fixed gutter so the row marker stays visible during horizontal scrolling.
func (m *tablePagerModel) tableWidth() int {
	if len(m.rowStartLines) > 0 && m.width > 2 {
		return m.width - 2
	}
	return m.width
}

func (m *tablePagerModel) pinnedCols() int {
	if m.pinnedColWidth > 0 && m.tableWidth() > m.pinnedColWidth+4 {
		return m.pinnedColWidth
	}
	return 0
}

func (m *tablePagerModel) bodyHeight() int {
	return max(1, m.viewHeight()-m.pinnedLines())
}

func (m *tablePagerModel) maxYOffset() int {
	return max(0, len(m.lines)-m.pinnedLines()-m.bodyHeight())
}

func (m *tablePagerModel) maxXOffset() int {
	return max(0, m.maxWidth-m.tableWidth())
}

func (m *tablePagerModel) clamp() {
	m.yOffset = min(max(0, m.yOffset), m.maxYOffset())
	m.xOffset = min(max(0, m.xOffset), m.maxXOffset())
}

func (m *tablePagerModel) recomputeMatches() {
	m.matches = nil
	m.matchIdx = 0
	if m.query == "" {
		return
	}
	qRunes := []rune(m.query)
	for i, r := range qRunes {
		qRunes[i] = unicode.ToLower(r)
	}
	qLen := len(qRunes)
	for lineIdx, line := range m.lines {
		lRunes := []rune(line)
		if len(lRunes) < qLen {
			continue
		}
		lowerRunes := make([]rune, len(lRunes))
		singleWidth := uniseg.EastAsianAmbiguousWidth == 1
		for i, r := range lRunes {
			lowerRunes[i] = unicode.ToLower(r)
			// Printable ASCII and box drawing stay one column per rune.
			singleWidth = singleWidth && (r >= ' ' && r <= '~' || r >= '─' && r <= '╿')
		}
		for i := 0; i <= len(lowerRunes)-qLen; {
			matched := true
			for j := 0; j < qLen; j++ {
				if lowerRunes[i+j] != qRunes[j] {
					matched = false
					break
				}
			}
			if matched {
				colStart, colEnd := i, i+qLen
				if !singleWidth {
					colStart = uniseg.StringWidth(string(lRunes[:i]))
					colEnd = colStart + uniseg.StringWidth(string(lRunes[i:i+qLen]))
				}
				m.matches = append(m.matches, pagerMatch{
					line:     lineIdx,
					colStart: colStart,
					colEnd:   colEnd,
				})
				i += qLen
				continue
			}
			i++
		}
	}
	if len(m.matches) > 0 {
		m.scrollToMatch(0)
	}
}

func (m *tablePagerModel) scrollToMatch(idx int) {
	if idx < 0 || idx >= len(m.matches) {
		return
	}
	match := m.matches[idx]
	for i, start := range m.rowStartLines {
		if start > match.line {
			break
		}
		m.selected = i
	}
	pinned := m.pinnedLines()
	bh := m.bodyHeight()
	if match.line >= pinned {
		bodyLine := match.line - pinned
		if bodyLine < m.yOffset || bodyLine >= m.yOffset+bh {
			m.yOffset = bodyLine - bh/3
		}
	}
	pinW := m.pinnedCols()
	scrollW := m.tableWidth() - pinW
	if match.colStart >= pinW && (match.colStart < pinW+m.xOffset || match.colEnd > pinW+m.xOffset+scrollW) {
		m.xOffset = (match.colStart - pinW) - scrollW/4
	}
	m.clamp()
}

func (m *tablePagerModel) highlightVisibleLine(visible string, lineIdx, startCol int) string {
	// Matches are appended in line order by recomputeMatches.
	first, found := slices.BinarySearchFunc(m.matches, lineIdx, func(match pagerMatch, line int) int {
		return cmp.Compare(match.line, line)
	})
	if !found {
		return visible
	}
	end := first + 1
	for end < len(m.matches) && m.matches[end].line == lineIdx {
		end++
	}
	lineMatches := m.matches[first:end]
	var b strings.Builder
	col := startCol
	state := 0 // 0=none, 1=other match, 2=active match
	g := uniseg.NewGraphemes(visible)
	for g.Next() {
		cluster := g.Str()
		cw := uniseg.StringWidth(cluster)
		nextState := 0
		for idx, match := range lineMatches {
			if col < match.colEnd && col+cw > match.colStart {
				if first+idx == m.matchIdx {
					nextState = 2
					break
				}
				nextState = 1
			}
		}
		if nextState != state {
			if state != 0 {
				b.WriteString("\x1b[0m")
			}
			switch nextState {
			case 1:
				b.WriteString("\x1b[30;43m")
			case 2:
				b.WriteString("\x1b[7;1m")
			}
			state = nextState
		}
		b.WriteString(cluster)
		col += cw
	}
	if state != 0 {
		b.WriteString("\x1b[0m")
	}
	return b.String()
}

func (m *tablePagerModel) refreshData() {
	if m.refreshFn == nil {
		m.setStatus("Refresh unavailable for this query")
		return
	}
	snap, err := m.refreshFn()
	if err != nil {
		m.setStatus("Refresh failed: " + err.Error())
		return
	}
	prevY, prevX := m.yOffset, m.xOffset
	prevSelected := m.selected
	prevDetailRow, prevDetailY := m.detailRow, m.detailYOffset
	m.cols = len(snap.columns)
	m.elapsed = snap.elapsed
	m.hasElapsed = true
	m.truncated = snap.truncated
	wasTree := m.viewer != nil
	m.setSourceData(snap.columns, snap.rows)
	m.detailField = min(m.detailField, max(0, len(snap.columns)-1))
	m.rebuildFilteredTable()
	m.yOffset = prevY
	m.xOffset = prevX
	m.clamp()
	if len(m.filteredIdx) > 0 {
		m.selected = min(max(0, prevSelected), len(m.filteredIdx)-1)
	} else {
		m.selected = 0
	}
	if m.detailOpen {
		if len(m.filteredIdx) == 0 {
			m.detailOpen = false
			m.detailRow = 0
			m.detailYOffset = 0
		} else {
			m.detailRow = min(prevDetailRow, len(m.filteredIdx)-1)
			if wasTree {
				m.openJSON()
			}
			maxOff := max(0, len(m.detailLines())-m.viewHeight())
			m.detailYOffset = min(prevDetailY, maxOff)
		}
	}
	m.setStatus(fmt.Sprintf("Refreshed (%d rows • %s)", len(snap.rows), snap.elapsed.Round(time.Microsecond)))
}

func (m *tablePagerModel) HandleKey(k tuiKey) bool {
	if m.helpOpen {
		if k.kind == keyCtrlC {
			return true
		}
		m.helpOpen = false
		return false
	}
	if !m.searching && !m.filtering && !m.saving && !m.sorting {
		m.clearStatus()
	}
	if m.detailOpen {
		if m.viewer != nil {
			return m.handleJSONKey(k)
		}
		return m.handleDetailKey(k)
	}
	if m.sorting {
		switch k.kind {
		case keyCtrlC:
			return true
		case keyEsc:
			m.sorting = false
			m.sortInput = ""
		case keyEnter:
			input := strings.TrimSpace(m.sortInput)
			m.sorting = false
			m.sortInput = ""
			if input == "" {
				if m.sortDir != 0 {
					m.sortDir = 0
					m.rebuildFilteredTable()
					m.setStatus("Sort cleared")
				} else {
					m.cycleSortColumn(m.focusedCol())
				}
			} else if col, err := m.resolveSortCol(input); err != nil {
				m.setStatus("Sort: " + err.Error())
			} else {
				m.cycleSortColumn(col)
			}
		case keyBackspace:
			if m.sortInput != "" {
				_, size := utf8.DecodeLastRuneInString(m.sortInput)
				m.sortInput = m.sortInput[:len(m.sortInput)-size]
			}
		case keyCtrlU:
			m.sortInput = ""
		case keyCtrlW:
			if m.sortInput != "" {
				m.sortInput = string(deleteLastWordRunes([]rune(m.sortInput)))
			}
		case keyRune:
			m.sortInput += string(k.r)
		}
		return false
	}
	if m.filtering {
		switch k.kind {
		case keyCtrlC:
			return true
		case keyEsc:
			m.filtering = false
			m.filterQuery = ""
			m.rebuildFilteredTable()
		case keyEnter:
			m.filtering = false
			m.rebuildFilteredTable()
		case keyBackspace:
			if m.filterQuery != "" {
				_, size := utf8.DecodeLastRuneInString(m.filterQuery)
				m.filterQuery = m.filterQuery[:len(m.filterQuery)-size]
			}
		case keyCtrlU:
			m.filterQuery = ""
		case keyCtrlW:
			if m.filterQuery != "" {
				m.filterQuery = string(deleteLastWordRunes([]rune(m.filterQuery)))
			}
		case keyRune:
			m.filterQuery += string(k.r)
		}
		return false
	}
	if m.saving {
		switch k.kind {
		case keyCtrlC:
			return true
		case keyEsc:
			m.saving = false
			m.savePath = ""
		case keyEnter:
			path := m.savePath
			m.saving = false
			m.savePath = ""
			if err := m.saveVisible(path); err != nil {
				m.setStatus("Save failed: " + err.Error())
			} else {
				m.setStatus(fmt.Sprintf("Saved %d rows to %s", len(m.filteredIdx), path))
			}
		case keyBackspace:
			if m.savePath != "" {
				_, size := utf8.DecodeLastRuneInString(m.savePath)
				m.savePath = m.savePath[:len(m.savePath)-size]
			}
		case keyCtrlU:
			m.savePath = ""
		case keyCtrlW:
			if m.savePath != "" {
				m.savePath = string(deleteLastWordRunes([]rune(m.savePath)))
			}
		case keyRune:
			m.savePath += string(k.r)
		}
		return false
	}
	if m.searching {
		switch k.kind {
		case keyCtrlC:
			return true
		case keyEsc:
			m.searching = false
			m.query = ""
			m.matches = nil
			m.matchIdx = 0
		case keyEnter:
			m.searching = false
		case keyBackspace:
			if m.query != "" {
				_, size := utf8.DecodeLastRuneInString(m.query)
				m.query = m.query[:len(m.query)-size]
				m.recomputeMatches()
			}
		case keyCtrlU:
			m.query = ""
			m.recomputeMatches()
		case keyCtrlW:
			if m.query != "" {
				m.query = string(deleteLastWordRunes([]rune(m.query)))
				m.recomputeMatches()
			}
		case keyRune:
			m.query += string(k.r)
			m.recomputeMatches()
		}
		return false
	}
	switch k.kind {
	case keyCtrlC:
		return true
	case keyEsc:
		if m.query != "" {
			m.query = ""
			m.matches = nil
			m.matchIdx = 0
			return false
		}
		if m.filterQuery != "" {
			m.filterQuery = ""
			m.rebuildFilteredTable()
			return false
		}
		if m.sortDir != 0 {
			m.sortDir = 0
			m.rebuildFilteredTable()
			m.setStatus("Sort cleared")
			return false
		}
		return true
	case keyEnter:
		m.openDetail(m.activeRow())
		return false
	case keyTab:
		m.xOffset = m.nextColOffset()
	case keyShiftTab:
		m.xOffset = m.prevColOffset()
	case keyUp:
		if len(m.rowStartLines) > 0 {
			m.selectRow(m.selected - 1)
			return false
		}
		m.yOffset--
	case keyDown:
		if len(m.rowStartLines) > 0 {
			m.selectRow(m.selected + 1)
			return false
		}
		m.yOffset++
	case keyLeft:
		m.xOffset -= 4
	case keyRight:
		m.xOffset += 4
	case keyPgUp:
		m.yOffset -= max(1, m.bodyHeight()-1)
	case keyPgDown:
		m.yOffset += max(1, m.bodyHeight()-1)
	case keyHome:
		if len(m.rowStartLines) > 0 {
			m.selectRow(0)
			return false
		}
		m.yOffset = 0
	case keyEnd:
		m.yOffset = m.maxYOffset()
		if count := min(len(m.rowStartLines), len(m.filteredIdx)); count > 0 {
			m.selected = count - 1
		}
	case keyF5:
		m.refreshData()
		return false
	case keyRune:
		switch k.r {
		case 'q', 'Q':
			return true
		case 'v':
			m.openDetail(m.activeRow())
			return false
		case '?':
			m.helpOpen = true
			return false
		case 'o':
			m.sorting = true
			m.sortInput = ""
			return false
		case 'O':
			if len(m.rawCols) > 0 {
				m.cycleSortColumn(m.focusedCol())
			}
			return false
		case '&':
			m.filtering = true
			return false
		case 's':
			m.saving = true
			return false
		case 'y':
			m.copyRow(m.activeRow())
			return false
		case 'w':
			m.xOffset = m.nextColOffset()
		case 'b':
			m.xOffset = m.prevColOffset()
		case '/':
			m.searching = true
			m.query = ""
			m.matches = nil
			m.matchIdx = 0
			return false
		case 'n':
			if len(m.matches) > 0 {
				m.matchIdx = (m.matchIdx + 1) % len(m.matches)
				m.scrollToMatch(m.matchIdx)
			}
			return false
		case 'N':
			if len(m.matches) > 0 {
				m.matchIdx = (m.matchIdx - 1 + len(m.matches)) % len(m.matches)
				m.scrollToMatch(m.matchIdx)
			}
			return false
		case 'k':
			if len(m.rowStartLines) > 0 {
				m.selectRow(m.selected - 1)
				return false
			}
			m.yOffset--
		case 'j':
			if len(m.rowStartLines) > 0 {
				m.selectRow(m.selected + 1)
				return false
			}
			m.yOffset++
		case 'h':
			m.xOffset -= 4
		case 'l':
			m.xOffset += 4
		case 'g':
			if len(m.rowStartLines) > 0 {
				m.selectRow(0)
				return false
			}
			m.yOffset = 0
		case 'G':
			m.yOffset = m.maxYOffset()
			if count := min(len(m.rowStartLines), len(m.filteredIdx)); count > 0 {
				m.selected = count - 1
			}
		case '0', '^':
			m.xOffset = 0
		case '$':
			m.xOffset = m.maxXOffset()
		case 'H':
			m.xOffset -= max(4, (m.tableWidth()-m.pinnedCols())/2)
		case 'L':
			m.xOffset += max(4, (m.tableWidth()-m.pinnedCols())/2)
		case ' ':
			m.yOffset += max(1, m.bodyHeight()-1)
		}
	}
	m.clamp()
	if k.kind == keyPgUp || k.kind == keyPgDown || k.r == ' ' {
		m.selected = m.topVisibleRow()
	}
	return false
}

func (m *tablePagerModel) ensureDetailFieldVisible(lines []string, fieldStarts []int) {
	if len(fieldStarts) == 0 || m.detailField < 0 || m.detailField >= len(fieldStarts) {
		return
	}
	vh := m.viewHeight()
	maxOff := max(0, len(lines)-vh)
	start := fieldStarts[m.detailField]
	if start < m.detailYOffset {
		m.detailYOffset = start
	} else if start >= m.detailYOffset+vh {
		m.detailYOffset = min(maxOff, start)
	}
	m.detailYOffset = min(max(0, m.detailYOffset), maxOff)
}

func (m *tablePagerModel) handleDetailKey(k tuiKey) bool {
	lines, fieldStarts := m.detailLayout()
	maxOff := max(0, len(lines)-m.viewHeight())
	switch k.kind {
	case keyCtrlC:
		return true
	case keyEnter:
		if !m.jsonTable {
			m.selectRow(m.detailRow)
			m.detailOpen = false
			return false
		}
		m.toggleField()
	case keyEsc:
		m.selectRow(m.detailRow)
		m.viewer = nil
		m.detailOpen = false
		return false
	case keyUp:
		if m.jsonTable && m.detailField > 0 {
			m.detailField--
			m.ensureDetailFieldVisible(lines, fieldStarts)
			return false
		}
		m.detailYOffset = max(0, m.detailYOffset-1)
	case keyDown:
		if m.jsonTable && m.detailField+1 < len(fieldStarts) {
			m.detailField++
			m.ensureDetailFieldVisible(lines, fieldStarts)
			return false
		}
		m.detailYOffset = min(maxOff, m.detailYOffset+1)
	case keyPgUp:
		m.detailYOffset = max(0, m.detailYOffset-max(1, m.viewHeight()-1))
	case keyPgDown:
		m.detailYOffset = min(maxOff, m.detailYOffset+max(1, m.viewHeight()-1))
	case keyLeft:
		if m.detailRow > 0 {
			m.detailRow--
			m.detailField = 0
			m.detailYOffset = 0
		}
	case keyRight:
		if m.detailRow < len(m.filteredIdx)-1 {
			m.detailRow++
			m.detailField = 0
			m.detailYOffset = 0
		}
	case keyTab:
		if len(m.rawCols) > 0 {
			m.detailField = (m.detailField + 1) % len(m.rawCols)
			m.ensureDetailFieldVisible(lines, fieldStarts)
		}
	case keyShiftTab:
		if len(m.rawCols) > 0 {
			m.detailField = (m.detailField - 1 + len(m.rawCols)) % len(m.rawCols)
			m.ensureDetailFieldVisible(lines, fieldStarts)
		}
	case keyF5:
		m.refreshData()
		return false
	case keyRune:
		switch k.r {
		case 'v':
			if !m.jsonTable {
				m.selectRow(m.detailRow)
				m.detailOpen = false
				return false
			}
			m.openJSON()
		case ' ':
			m.toggleField()
		case 'q', 'Q':
			if !m.jsonTable {
				m.selectRow(m.detailRow)
			}
			m.detailOpen = false
			return m.jsonTable
		case '?':
			m.helpOpen = true
			return false
		case 'k':
			m.detailYOffset = max(0, m.detailYOffset-1)
		case 'j':
			m.detailYOffset = min(maxOff, m.detailYOffset+1)
		case 'h':
			if m.detailRow > 0 {
				m.detailRow--
				m.detailField = 0
				m.detailYOffset = 0
			}
		case 'l':
			if m.detailRow < len(m.filteredIdx)-1 {
				m.detailRow++
				m.detailField = 0
				m.detailYOffset = 0
			}
		case ']':
			if len(m.rawCols) > 0 {
				m.detailField = (m.detailField + 1) % len(m.rawCols)
				m.ensureDetailFieldVisible(lines, fieldStarts)
			}
		case '[':
			if len(m.rawCols) > 0 {
				m.detailField = (m.detailField - 1 + len(m.rawCols)) % len(m.rawCols)
				m.ensureDetailFieldVisible(lines, fieldStarts)
			}
		case 'c':
			m.copyField(m.detailRow, m.detailField)
		case 'p':
			m.detailRawJSON = !m.detailRawJSON
			newLines := m.detailLines()
			newMax := max(0, len(newLines)-m.viewHeight())
			m.detailYOffset = min(m.detailYOffset, newMax)
			if m.detailRawJSON {
				m.setStatus("Raw JSON")
			} else {
				m.setStatus("Pretty JSON")
			}
		case 'y':
			m.copyRow(m.detailRow)
		}
	}
	return false
}

func (m *tablePagerModel) renderHelp() string {
	var b strings.Builder
	fmt.Fprintf(&b, "\x1b[1;36m%s\x1b[0m\n", sliceColumns("dbh pager shortcuts", 0, m.width))
	helpLines := []string{
		"Navigation",
		"  ↑/↓ or j/k       Select row (scrolls viewport as needed)",
		"  PgUp/PgDn/Space  Page up / down",
		"  g / G            Jump to top / bottom",
		"  ←/→ or h/l       Scroll horizontally",
		"  H / L            Jump half-screen left / right",
		"  Tab / Shift-Tab  Next / previous column (also w / b)",
		"  0 / ^ / $        First / last column",
		"",
		"Search, Filter & Sort",
		"  /                Search text (n / N next / prev match)",
		"  &                Filter rows by substring",
		"  o                Sort by column name or #number (empty clears/cycles)",
		"  O                Quick-sort focused column (asc → desc → clear)",
		"  Esc              Clear search → filter → sort → exit pager",
		"",
		"Row Detail & Actions",
		"  Enter or v       Open row detail view",
		"  Tab / [ / ]      Select field in detail view",
		"  c / y            Copy selected field / copy full row (OSC 52)",
		"  Enter / Space    Fold selected JSON field or tree node",
		"  v                Open selected JSON field in tree view",
		"  ↑↓ / ←→          Move / collapse or expand in tree view",
		"  E / C / c        Expand all / collapse all / copy node",
		"  p                Toggle raw JSON",
		"  s                Export visible rows (.csv / .tsv / .json)",
		"  F5               Refresh query results (when available)",
		"  ? / q            Toggle help / quit pager",
	}
	vh := m.viewHeight()
	end := min(len(helpLines), vh)
	for i := 0; i < end; i++ {
		b.WriteString(sliceColumns(helpLines[i], 0, m.width))
		b.WriteByte('\n')
	}
	for i := end; i < vh; i++ {
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "\x1b[2m%s\x1b[0m", sliceColumns("Press any key to close help", 0, m.width))
	return b.String()
}

func (m *tablePagerModel) renderDetail() string {
	var b strings.Builder
	origNo := m.detailRow + 1
	if m.detailRow >= 0 && m.detailRow < len(m.filteredIdx) {
		origNo = m.filteredIdx[m.detailRow] + 1
	}
	header := fmt.Sprintf("Row %d (%d/%d)", origNo, m.detailRow+1, len(m.filteredIdx))
	if m.table != "" {
		header += " • " + m.table
	}
	header += fmt.Sprintf(" • %d cols", len(m.rawCols))
	fmt.Fprintf(&b, "\x1b[1;36m%s\x1b[0m\n", sliceColumns(header, 0, m.width))
	lines := m.detailLines()
	vh := m.viewHeight()
	maxOff := max(0, len(lines)-vh)
	off := min(max(0, m.detailYOffset), maxOff)
	end := min(len(lines), off+vh)
	for i := off; i < end; i++ {
		b.WriteString(sliceColumns(lines[i], 0, m.width))
		b.WriteByte('\n')
	}
	for i := end - off; i < vh; i++ {
		b.WriteByte('\n')
	}
	footer := "↑↓/jk scroll • ←→/hl row • Tab field • c copy • y row • p json • ? help • Esc back"
	if m.jsonTable {
		footer = "↑↓ field • Enter fold • v tree • ←→ row • jk scroll • p raw • Esc back"
	}
	if m.refreshFn != nil {
		footer = "F5 refresh • " + footer
	}
	if m.statusMsg != "" {
		footer = m.statusMsg + " • " + footer
	}
	fmt.Fprintf(&b, "\x1b[2m%s\x1b[0m", sliceColumns(footer, 0, m.width))
	return b.String()
}

func (m *tablePagerModel) Render() string {
	if m.helpOpen {
		return m.renderHelp()
	}
	if m.detailOpen {
		if m.viewer != nil {
			return m.renderJSON()
		}
		return m.renderDetail()
	}
	var b strings.Builder
	header := fmt.Sprintf("dbh results (%d rows × %d cols)", m.rows, m.cols)
	if m.table != "" {
		header += " • " + m.table
	}
	if m.filterQuery != "" {
		header += fmt.Sprintf(" • filter:%q", m.filterQuery)
	}
	if m.sortDir != 0 && m.sortCol >= 0 && m.sortCol < len(m.rawCols) {
		arrow := "↑"
		if m.sortDir < 0 {
			arrow = "↓"
		}
		header += fmt.Sprintf(" • sort:%s %s", m.rawCols[m.sortCol], arrow)
	}
	if m.truncated {
		header += " • truncated"
	}
	if m.hasElapsed {
		header += fmt.Sprintf(" • Time: %s; %d rows returned",
			m.elapsed.Round(time.Microsecond), m.rows)
	}
	fmt.Fprintf(&b, "\x1b[1;36m%s\x1b[0m\n", sliceColumns(header, 0, m.width))
	vh := m.viewHeight()
	pinned := m.pinnedLines()
	bh := m.bodyHeight()
	for i := 0; i < pinned; i++ {
		b.WriteString(m.renderLine(i))
		b.WriteByte('\n')
	}
	start := min(len(m.lines), pinned+m.yOffset)
	end := min(len(m.lines), start+bh)
	for i := start; i < end; i++ {
		b.WriteString(m.renderLine(i))
		b.WriteByte('\n')
	}
	for i := pinned + (end - start); i < vh; i++ {
		b.WriteByte('\n')
	}
	if m.sorting {
		prompt := "Sort (col name or #1..N, empty clears): " + m.sortInput
		hint := sliceColumns(" • Enter sort • Esc cancel", 0, max(0, m.width-uniseg.StringWidth(prompt)))
		fmt.Fprintf(&b, "%s\x1b[2m%s\x1b[0m", sliceColumns(prompt, 0, m.width), hint)
		return b.String()
	}
	if m.filtering {
		prompt := "&" + m.filterQuery
		hint := sliceColumns(" • Enter filter • Esc clear", 0, max(0, m.width-uniseg.StringWidth(prompt)))
		fmt.Fprintf(&b, "%s\x1b[2m%s\x1b[0m", sliceColumns(prompt, 0, m.width), hint)
		return b.String()
	}
	if m.saving {
		prompt := "Save (.csv/.tsv/.json): " + m.savePath
		hint := sliceColumns(" • Enter save • Esc cancel", 0, max(0, m.width-uniseg.StringWidth(prompt)))
		fmt.Fprintf(&b, "%s\x1b[2m%s\x1b[0m", sliceColumns(prompt, 0, m.width), hint)
		return b.String()
	}
	if m.searching {
		status := ""
		if m.query != "" {
			if len(m.matches) == 0 {
				status = " (no matches)"
			} else {
				status = fmt.Sprintf(" (%d/%d)", m.matchIdx+1, len(m.matches))
			}
		}
		prompt := "/" + m.query + status
		hint := sliceColumns(" • Enter confirm • Esc cancel", 0, max(0, m.width-uniseg.StringWidth(prompt)))
		fmt.Fprintf(&b, "%s\x1b[2m%s\x1b[0m", sliceColumns(prompt, 0, m.width), hint)
		return b.String()
	}
	pct := formatScrollPercent(m.yOffset, m.maxYOffset())
	var footer string
	if m.statusMsg != "" {
		footer = fmt.Sprintf("%s • %s", pct, m.statusMsg)
	} else if m.query != "" {
		status := "(no matches)"
		if len(m.matches) > 0 {
			status = fmt.Sprintf("(%d/%d)", m.matchIdx+1, len(m.matches))
		}
		footer = fmt.Sprintf("%s • col +%d • /%s %s • n/N next/prev • Esc clear • q back", pct, m.xOffset, m.query, status)
		if m.jsonTable {
			footer = "↑↓ row • Enter detail • ←→ scroll • & filter • ? help • q back"
		}
	} else {
		refreshHint := ""
		if m.refreshFn != nil {
			refreshHint = "F5 refresh • "
		}
		footer = fmt.Sprintf("%s • col +%d • %s↑↓ row • ←→ scroll • Tab/0/$ cols • Enter detail • / search • & filter • o/O sort • s save • y copy • ? help • q back", pct, m.xOffset, refreshHint)
	}
	fmt.Fprintf(&b, "\x1b[2m%s\x1b[0m", sliceColumns(footer, 0, m.width))
	return b.String()
}

func (m *tablePagerModel) renderLine(lineIdx int) string {
	width := m.tableWidth()
	marker := ""
	if width < m.width {
		marker = "  "
		if m.selected < len(m.rowStartLines) && lineIdx == m.rowStartLines[m.selected] {
			marker = "▸ "
		}
	}
	if pinW := m.pinnedCols(); pinW > 0 {
		left := m.highlightVisibleLine(sliceColumns(m.lines[lineIdx], 0, pinW), lineIdx, 0)
		right := m.highlightVisibleLine(sliceColumns(m.lines[lineIdx], pinW+m.xOffset, width-pinW), lineIdx, pinW+m.xOffset)
		return marker + left + right
	}
	return marker + m.highlightVisibleLine(sliceColumns(m.lines[lineIdx], m.xOffset, width), lineIdx, m.xOffset)
}

func prependRowNumbers(columns []string, rows [][]string) ([]string, [][]string) {
	numberedCols := make([]string, len(columns)+1)
	numberedCols[0] = "No"
	copy(numberedCols[1:], columns)

	numberedRows := make([][]string, len(rows))
	for i, row := range rows {
		r := make([]string, len(row)+1)
		r[0] = strconv.Itoa(i + 1)
		summaryCells(r[1:], row)
		numberedRows[i] = r
	}
	return numberedCols, numberedRows
}

// runTablePager opens an interactive scrollable viewport for wide or tall table
// results, preserving horizontal width without forced column wrapping.
func runTablePager(req pagerRequest) error {
	numberedCols, numberedRows := prependRowNumbers(req.columns, req.rows)
	var buf bytes.Buffer
	width := max(tableNaturalWidth(numberedCols, numberedRows), 80)
	if err := renderTable(&buf, numberedCols, numberedRows, width); err != nil {
		return err
	}
	m := newTablePagerModel(buf.String(), len(req.rows), len(req.columns))
	m.pinFirstColumn()
	m.setSourceData(req.columns, req.rows)
	m.table = req.table
	m.elapsed = req.elapsed
	m.hasElapsed = true
	m.truncated = req.truncated
	m.refreshFn = req.refresh
	return runAltScreenTUI(m)
}
