package database

import (
	"strconv"
	"testing"
)

func BenchmarkNewRowAliases(b *testing.B) {
	for _, same := range []bool{false, true} {
		name := "distinct"
		if same {
			name = "repeated"
		}
		b.Run(name, func(b *testing.B) {
			columns := make([]string, 256)
			values := make([]any, len(columns))
			for i := range columns {
				columns[i] = "id"
				if !same {
					columns[i] += strconv.Itoa(i + 1)
				}
				values[i] = i
			}
			last := columns[len(columns)-1]
			if same {
				last = "id_256"
			}
			for b.Loop() {
				result := NewRow(columns, values).Object.(object)
				if len(result.keys) != len(columns) || result.keys[len(columns)-1] != last {
					b.Fatal("missing or renamed column")
				}
			}
		})
	}
}
