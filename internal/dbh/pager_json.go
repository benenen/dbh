package dbh

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

func jsonContainer(s string) bool {
	s = strings.TrimSpace(s)
	return len(s) >= 2 && (s[0] == '{' || s[0] == '[') && json.Valid([]byte(s))
}

// Keep source slices so duplicate keys, object order and number spelling survive copying.
type jsonNode struct {
	key, raw string
	parent   *jsonNode
	children []*jsonNode
	folded   bool
}

func parseJSONTree(s string) *jsonNode {
	if !jsonContainer(s) {
		return nil
	}
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	var read func(*jsonNode, string) *jsonNode
	read = func(parent *jsonNode, key string) *jsonNode {
		start := d.InputOffset()
		tok, _ := d.Token() // jsonContainer validated the complete document.
		n := &jsonNode{parent: parent, key: key}
		if delim, ok := tok.(json.Delim); ok {
			for d.More() {
				label := ""
				if delim == '{' {
					pos := d.InputOffset()
					_, _ = d.Token()
					label = strings.TrimLeft(s[pos:d.InputOffset()], ", \t\n\r")
				}
				n.children = append(n.children, read(n, label))
			}
			_, _ = d.Token()
		}
		n.raw = strings.TrimLeft(s[start:d.InputOffset()], ",: \t\n\r")
		return n
	}
	return read(nil, "")
}

func (n *jsonNode) summary() string {
	if len(n.children) == 0 {
		return n.raw
	}
	unit := "field"
	if n.raw[0] == '[' {
		unit = "item"
	}
	if len(n.children) != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%c %d %s %c", n.raw[0], len(n.children), unit, n.raw[len(n.raw)-1])
}

func (n *jsonNode) foldAll(fold bool) {
	n.folded = fold
	for _, child := range n.children {
		child.foldAll(fold)
	}
}

type jsonLine struct {
	text string
	node *jsonNode
}

func (n *jsonNode) lines(width int) []jsonLine {
	var lines []jsonLine
	var walk func(*jsonNode, int, bool)
	walk = func(node *jsonNode, depth int, comma bool) {
		indent := strings.Repeat(" ", min(depth*2, width/2))
		emit := func(text string) {
			for _, line := range wrapCell(text, max(1, width-len(indent))) {
				lines = append(lines, jsonLine{indent + line, node})
			}
		}
		label := ""
		if node.key != "" {
			label = node.key + ": "
		}
		suffix := ""
		if comma {
			suffix = ","
		}
		switch {
		case len(node.children) == 0:
			emit("  " + label + node.raw + suffix)
		case node.folded:
			emit("▶ " + label + node.summary() + suffix)
		default:
			emit("▼ " + label + node.raw[:1])
			for i, c := range node.children {
				walk(c, depth+1, i+1 < len(node.children))
			}
			emit("  " + node.raw[len(node.raw)-1:] + suffix)
		}
	}
	walk(n, 0, false)
	return lines
}

type jsonViewer struct {
	root           *jsonNode
	cursor, offset int
	width          int
	cached         []jsonLine
	raw            bool
}

func (v *jsonViewer) layout(width, height int) []jsonLine {
	if v.cached == nil || width != v.width {
		v.width = width
		if v.raw {
			v.cached = nil
			for _, line := range wrapCell(v.root.raw, max(1, width-2)) {
				v.cached = append(v.cached, jsonLine{line, v.root})
			}
		} else {
			v.cached = v.root.lines(max(1, width-2))
		}
	}
	lines := v.cached
	v.cursor = min(max(0, v.cursor), len(lines)-1)
	v.offset = min(max(0, len(lines)-height), max(v.cursor-height+1, min(v.cursor, v.offset)))
	return lines
}

func (m *tablePagerModel) openJSON() {
	if !m.detailOpen || m.detailRow >= len(m.filteredIdx) {
		return
	}
	row := m.rawRows[m.filteredIdx[m.detailRow]]
	if m.detailField >= len(row) {
		return
	}
	if root := parseJSONTree(row[m.detailField]); root != nil {
		m.viewer = &jsonViewer{root: root}
		m.detailRawJSON = false
	}
}

func (m *tablePagerModel) openDetail(row int) {
	if row >= len(m.filteredIdx) || len(m.rawCols) == 0 {
		return
	}
	m.detailOpen = true
	m.detailRow = row
	m.detailField = 0
	m.detailYOffset = 0
	m.detailRawJSON = false
	m.viewer = nil
}

func (m *tablePagerModel) handleJSONKey(k tuiKey) bool {
	v := m.viewer
	lines := v.layout(m.width, m.viewHeight())
	node := lines[v.cursor].node
	if v.raw && (k.kind == keyLeft || k.kind == keyRight || k.kind == keyEnter || k.r == ' ' || k.r == 'C' || k.r == 'E') {
		return false
	}
	switch k.kind {
	case keyCtrlC:
		return true
	case keyEsc:
		m.viewer = nil
	case keyUp:
		v.cursor--
	case keyDown:
		v.cursor++
	case keyPgUp:
		v.cursor -= m.viewHeight()
	case keyPgDown:
		v.cursor += m.viewHeight()
	case keyHome:
		v.cursor = 0
	case keyEnd:
		v.cursor = len(lines) - 1
	case keyLeft:
		if len(node.children) == 0 || node.folded {
			if node.parent == nil {
				return false
			}
			node = node.parent
		}
		node.folded = true
	case keyRight:
		if node.folded {
			node.folded = false
		} else if len(node.children) > 0 {
			node = node.children[0]
		}
	case keyEnter:
		node.folded = !node.folded
	case keyF5:
		m.refreshData()
	case keyRune:
		switch k.r {
		case 'q', 'Q':
			return true
		case '?':
			m.helpOpen = true
		case 'j':
			v.cursor++
		case 'k':
			v.cursor--
		case ' ':
			node.folded = !node.folded
		case 'C', 'E':
			v.root.foldAll(k.r == 'C')
			v.cached = nil
			v.cursor = 0
		case 'c':
			m.copyText(node.raw, "Copied JSON value")
		case 'y':
			m.copyRow(m.detailRow)
		case 'v':
			m.viewer = nil
		case 'p':
			v.raw = !v.raw
			v.cursor = 0
			v.cached = nil
		}
	}
	if k.kind == keyLeft || k.kind == keyRight || k.kind == keyEnter || k.r == ' ' {
		v.cached = nil
		for i, l := range lines {
			if l.node == node {
				v.cursor = i
				break
			}
		}
	}
	return false
}

func (m *tablePagerModel) renderJSON() string {
	v := m.viewer
	vh := m.viewHeight()
	lines := v.layout(m.width, vh)
	var b strings.Builder
	header := fmt.Sprintf("JSON • Row %d/%d › %s", m.detailRow+1, len(m.filteredIdx), cleanCell(m.rawCols[m.detailField]))
	if v.raw {
		header = "Raw " + header
	} else {
		var path []string
		for n := lines[v.cursor].node; n.parent != nil; n = n.parent {
			if n.key != "" {
				path = append(path, n.key)
			} else {
				path = append(path, fmt.Sprintf("[%d]", slices.Index(n.parent.children, n)))
			}
		}
		slices.Reverse(path)
		if len(path) > 0 {
			header += " › " + strings.Join(path, " › ")
		}
	}
	fmt.Fprintf(&b, "\x1b[1;36m%s\x1b[0m\n", sliceColumns(header, 0, m.width))
	for i := v.offset; i < v.offset+vh; i++ {
		if i < len(lines) {
			marker := "  "
			if i == v.cursor {
				marker = "▸ "
			}
			b.WriteString(sliceColumns(marker+lines[i].text, 0, m.width))
		}
		b.WriteByte('\n')
	}
	footer := "↑↓ move • ←→ fold/open • Space toggle • E/C all • c copy • p raw • Esc back"
	if v.raw {
		footer = "↑↓ move • c copy • p tree • Esc back"
	}
	if m.statusMsg != "" {
		footer = m.statusMsg + " • " + footer
	}
	fmt.Fprintf(&b, "\x1b[2m%s\x1b[0m", sliceColumns(footer, 0, m.width))
	return b.String()
}

func hasJSON(rows [][]string) bool {
	for _, row := range rows {
		for _, s := range row {
			if jsonContainer(s) {
				return true
			}
		}
	}
	return false
}

func summaryCells(dst, row []string) {
	for i, s := range row {
		dst[i] = s
		if root := parseJSONTree(s); root != nil {
			dst[i] = root.summary()
		}
	}
}

func (m *tablePagerModel) activeRow() int {
	if len(m.rowStartLines) > 0 {
		return m.selected
	}
	return m.topVisibleRow()
}

func (m *tablePagerModel) toggleField() {
	idx := m.filteredIdx[m.detailRow]
	row := m.rawRows[idx]
	if m.detailField >= len(row) || !jsonContainer(row[m.detailField]) {
		return
	}
	m.detailRawJSON = false
	key := [2]int{idx, m.detailField}
	m.folded[key] = !m.folded[key]
	lines, starts := m.detailLayout()
	m.ensureDetailFieldVisible(lines, starts)
}

func (m *tablePagerModel) selectRow(row int) {
	count := min(len(m.rowStartLines), len(m.filteredIdx))
	if count == 0 {
		return
	}
	m.selected = min(max(0, row), count-1)
	line := m.rowStartLines[m.selected] - m.pinnedLines()
	endLine := line
	if m.selected == count-1 && len(m.lines) > 0 {
		endLine = min(len(m.lines)-1-m.pinnedLines(), line+max(1, m.bodyHeight())-1)
	}
	m.yOffset = max(endLine-m.bodyHeight()+1, min(m.yOffset, line))
	m.clamp()
}
