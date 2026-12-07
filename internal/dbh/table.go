package dbh

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"unicode"

	"github.com/rivo/uniseg"
	"golang.org/x/term"
)

func tableWidth(out io.Writer) int {
	if file, ok := out.(*os.File); ok {
		if width, _, err := term.GetSize(int(file.Fd())); err == nil && width >= 20 {
			return width
		}
	}
	return 100
}

// renderTable wraps whole grapheme clusters and separates logical records even
// when a cell contains newlines or extends over several physical terminal lines.
func renderTable(out io.Writer, columns []string, rows [][]string, width int) error {
	widths := make([]int, len(columns))
	for i, column := range columns {
		widths[i] = max(1, cellWidth(column))
	}
	for _, row := range rows {
		for i, value := range row {
			widths[i] = max(widths[i], cellWidth(value))
		}
	}
	fitTableWidths(widths, width)
	parts := make([]string, len(widths))
	widest := 0
	for i := range widths {
		parts[i] = strings.Repeat("─", widths[i]+2)
		widest = max(widest, widths[i])
	}
	border := func(left, middle, right string) []byte {
		return []byte(left + strings.Join(parts, middle) + right + "\n")
	}
	padding := strings.Repeat(" ", widest)
	cells := make([][]string, len(widths))
	var line bytes.Buffer
	record := func(values []string) error {
		height := 1
		for i, value := range values {
			cells[i] = wrapCell(value, widths[i])
			height = max(height, len(cells[i]))
		}
		for y := 0; y < height; y++ {
			line.Reset()
			line.WriteString("│")
			for i, cell := range cells[:len(values)] {
				text := ""
				if y < len(cell) {
					text = cell[y]
				}
				line.WriteByte(' ')
				line.WriteString(text)
				line.WriteString(padding[:max(0, widths[i]-tableTextWidth(text))])
				line.WriteString(" │")
			}
			if len(values) == 0 {
				line.WriteString("│")
			}
			line.WriteByte('\n')
			if _, err := out.Write(line.Bytes()); err != nil {
				return err
			}
		}
		return nil
	}
	if _, err := out.Write(border("┌", "┬", "┐")); err != nil {
		return err
	}
	if err := record(columns); err != nil {
		return err
	}
	separator := border("├", "┼", "┤")
	for _, row := range rows {
		if _, err := out.Write(separator); err != nil {
			return err
		}
		if err := record(row); err != nil {
			return err
		}
	}
	_, err := out.Write(border("└", "┴", "┘"))
	return err
}

func fitTableWidths(widths []int, width int) {
	minimum, total, largest := 1, 1, 0
	for i, w := range widths {
		w = min(w, max(2, width-4))
		widths[i] = w
		minimum += min(2, w) + 3
		total += w + 3
		largest = max(largest, w)
	}
	if minimum > width || total <= width {
		return
	}
	// Find the first cap that exceeds the budget. The old widest-first rule
	// shrinks ties from the left, so spare columns go to the rightmost cells.
	budget := width - 1 - 3*len(widths)
	cap := sort.Search(largest, func(limit int) bool {
		used := 0
		for _, w := range widths {
			used += min(w, limit)
		}
		return used > budget
	})
	for _, w := range widths {
		budget -= min(w, cap-1)
	}
	for i := len(widths) - 1; i >= 0; i-- {
		if widths[i] >= cap && budget > 0 {
			widths[i] = cap
			budget--
		} else {
			widths[i] = min(widths[i], cap-1)
		}
	}
}

func renderExpandedTable(out io.Writer, columns []string, rows [][]string, width int) error {
	if len(rows) == 0 {
		fields := make([][]string, len(columns))
		for i, column := range columns {
			fields[i] = []string{column, ""}
		}
		return renderTable(out, []string{"Column", "Value"}, fields, width)
	}
	for i, row := range rows {
		if _, err := fmt.Fprintf(out, "Row %d:\n", i+1); err != nil {
			return err
		}
		fields := make([][]string, len(columns))
		for j, column := range columns {
			fields[j] = []string{column, row[j]}
		}
		if err := renderTable(out, []string{"Column", "Value"}, fields, width); err != nil {
			return err
		}
	}
	return nil
}

func cleanCell(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	var clean strings.Builder
	for _, char := range text {
		if char == '\n' || !unicode.IsControl(char) {
			clean.WriteRune(char)
		} else {
			fmt.Fprintf(&clean, "\\x%02x", char)
		}
	}
	return clean.String()
}
func cellWidth(text string) int {
	if isPrintableASCII(text) {
		return len(text)
	}
	width := 0
	for _, line := range strings.Split(cleanCell(text), "\n") {
		width = max(width, uniseg.StringWidth(line))
	}
	return width
}

func tableTextWidth(text string) int {
	if isPrintableASCII(text) {
		return len(text)
	}
	return uniseg.StringWidth(text)
}

func isPrintableASCII(text string) bool {
	for i := 0; i < len(text); i++ {
		if text[i] < ' ' || text[i] > '~' {
			return false
		}
	}
	return true
}

func wrapCell(text string, width int) []string {
	if isPrintableASCII(text) {
		width = max(1, width)
		var lines []string
		for len(text) > width {
			lines = append(lines, text[:width])
			text = text[width:]
		}
		return append(lines, text)
	}
	var lines []string
	for _, physical := range strings.Split(cleanCell(text), "\n") {
		var line strings.Builder
		used := 0
		graphemes := uniseg.NewGraphemes(physical)
		for graphemes.Next() {
			cluster := graphemes.Str()
			size := uniseg.StringWidth(cluster)
			if used+size > width && line.Len() > 0 {
				lines = append(lines, line.String())
				line.Reset()
				used = 0
			}
			line.WriteString(cluster)
			used += size
		}
		lines = append(lines, line.String())
	}
	return lines
}
