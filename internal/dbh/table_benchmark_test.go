package dbh

import (
	"fmt"
	"io"
	"strings"
	"testing"
)

func BenchmarkTableRendering(b *testing.B) {
	for _, workload := range []struct {
		name              string
		rows, cols, width int
		value             string
	}{
		{"ascii", 500, 8, 100, "north-america"},
		{"unicode", 500, 8, 100, "上海 👩‍💻 report"},
		{"wide", 1, 96, 1000, strings.Repeat("s", 256)},
	} {
		b.Run(workload.name, func(b *testing.B) {
			cols := make([]string, workload.cols)
			rows := make([][]string, workload.rows)
			for i := range cols {
				cols[i] = fmt.Sprintf("c%d", i+1)
			}
			for i := range rows {
				rows[i] = make([]string, workload.cols)
				for j := range rows[i] {
					rows[i][j] = workload.value
				}
			}
			for b.Loop() {
				if err := renderTable(io.Discard, cols, rows, workload.width); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
