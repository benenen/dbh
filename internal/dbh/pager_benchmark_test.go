package dbh

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func BenchmarkPagerSearch(b *testing.B) {
	for _, rowCount := range []int{25, 1000} {
		b.Run(fmt.Sprintf("rows=%d", rowCount), func(b *testing.B) {
			cols := []string{"event", "message", "tags", "payload"}
			rows := make([][]string, rowCount)
			for i := range rows {
				rows[i] = []string{
					fmt.Sprintf("trace-%05d", i),
					"trace started; trace queued; trace processed; trace complete",
					"trace=enabled component=api",
					"trace_id=2fcc span_id=7cee parent_trace=0 upstream_trace=queues",
				}
			}
			numberedCols, numberedRows := prependRowNumbers(cols, rows)
			var table bytes.Buffer
			if err := renderTable(&table, numberedCols, numberedRows, tableNaturalWidth(numberedCols, numberedRows)); err != nil {
				b.Fatal(err)
			}
			newPager := func() *tablePagerModel {
				m := newTablePagerModel(table.String(), rowCount, len(cols))
				m.pinFirstColumn()
				m.setSourceData(cols, rows)
				m.Resize(100, 30)
				return m
			}
			b.Run("query", func(b *testing.B) {
				m := newPager()
				m.query = "trace"
				for b.Loop() {
					m.recomputeMatches()
				}
				if got, want := len(m.matches), 9*rowCount; got != want {
					b.Fatalf("got %d matches, want %d", got, want)
				}
			})
			b.Run("next_frame", func(b *testing.B) {
				m := newPager()
				m.query = "trace"
				m.recomputeMatches()
				key := tuiKey{kind: keyRune, r: 'n'}
				var frame string
				for b.Loop() {
					m.HandleKey(key)
					frame = m.Render()
				}
				if len(m.matches) != 9*rowCount || !strings.Contains(frame, "\x1b[7;1m") {
					b.Fatal("expected the query results and an active hit in the rendered frame")
				}
			})
		})
	}
}
