package database

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestBufferedRowsCursorAndObjects(t *testing.T) {
	for count := range 17 {
		columns := []string{"value", "value"}
		values := make([][]any, count)
		objects := make([]Row, count)
		for i := range count {
			values[i] = []any{i, i + 100}
			objects[i] = Row{Values: values[i], Object: map[string]int{"original": i}}
		}
		for _, cursor := range []struct {
			rows Rows
			key  string
		}{
			{NewValueRows(columns, values), "value"},
			{NewResultRows(columns, objects), "original"},
		} {
			if got, err := cursor.rows.Columns(); err != nil || !slices.Equal(got, columns) {
				t.Fatalf("columns = %v, %v", got, err)
			}
			if _, err := cursor.rows.Row(); err == nil || err.Error() != "no current row" {
				t.Fatalf("Row before Next: %v", err)
			}
			for i := range count {
				if !cursor.rows.Next() {
					t.Fatalf("stopped at %d of %d rows", i, count)
				}
				row, err := cursor.rows.Row()
				if err != nil || !slices.Equal(row.Values, values[i]) {
					t.Fatalf("row %d = %+v, %v", i, row, err)
				}
				encoded, err := json.Marshal(row.Object)
				if err != nil {
					t.Fatal(err)
				}
				var decoded map[string]int
				if err := json.Unmarshal(encoded, &decoded); err != nil {
					t.Fatal(err)
				}
				if value, present := decoded[cursor.key]; !present || value != i {
					t.Fatalf("row %d JSON = %s, %v", i, encoded, err)
				}
				if cursor.key == "value" && decoded["value_2"] != i+100 {
					t.Fatalf("row %d lost its duplicate column: %s", i, encoded)
				}
			}
			if cursor.rows.Next() || cursor.rows.NextResultSet() || cursor.rows.Err() != nil || cursor.rows.Close() != nil {
				t.Fatal("unexpected buffered result state at exhaustion")
			}
			if count > 0 {
				row, err := cursor.rows.Row()
				if err != nil || !slices.Equal(row.Values, values[count-1]) {
					t.Fatalf("last row after exhaustion = %+v, %v", row, err)
				}
			}
		}
	}
}
