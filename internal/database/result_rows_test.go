package database

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"unicode/utf8"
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

func FuzzKeyTokenRoundTrip(f *testing.F) {
	for _, key := range []string{"", "a\rb", `a b\c`, `a"b'`, "界\u2003名"} {
		f.Add(key)
	}
	f.Fuzz(func(t *testing.T, key string) {
		if !utf8.ValidString(key) {
			t.Skip()
		}
		got, err := SplitTokens("GET " + QuoteToken(key))
		if err != nil || !slices.Equal(got, []string{"GET", key}) {
			t.Fatalf("%q: %q, %v", key, got, err)
		}
	})
}

func TestMemoryRowsBounds(t *testing.T) {
	for n := range 17 {
		values := make([][]any, n)
		for i := range values {
			values[i] = []any{i, i + 1}
		}
		r := NewMemoryRows([]string{"x", "x"}, values)
		if _, err := r.Row(); err == nil {
			t.Fatal("row before Next")
		}
		for i := range values {
			if !r.Next() {
				t.Fatal("early EOF")
			}
			row, err := r.Row()
			if err != nil || !slices.Equal(row.Values, values[i]) || !slices.Equal(row.Object.(object).keys, []string{"x", "x_2"}) {
				t.Fatalf("row %d: %v %v", i, row, err)
			}
		}
		for range 2 {
			if r.Next() {
				t.Fatal("past EOF")
			}
		}
		if _, err := r.Row(); err == nil {
			t.Fatal("row after EOF")
		}
	}
}

func TestJSONRowsSparseObjects(t *testing.T) {
	for mask := range 64 {
		items := make([]any, 2)
		var want []string
		for i := range items {
			m := map[string]any{}
			for j, k := range []string{"a", "b", "c"} {
				if mask&(1<<(i*3+j)) != 0 {
					m[k] = i + j
				}
				if i == 0 && (mask&(1<<j) != 0 || mask&(1<<(3+j)) != 0) {
					want = append(want, k)
				}
			}
			items[i] = m
		}
		rows := NewJSONRows(items)
		cols, err := rows.Columns()
		if err != nil || !slices.Equal(cols, want) {
			t.Fatalf("mask %d: %q %v", mask, cols, err)
		}
		for _, item := range items {
			if !rows.Next() {
				t.Fatal("early EOF")
			}
			row, err := rows.Row()
			if err != nil || !reflect.DeepEqual(row.Object, item) || len(row.Values) != len(cols) {
				t.Fatalf("mask %d: %v %v", mask, row, err)
			}
			for j, key := range cols {
				if row.Values[j] != item.(map[string]any)[key] {
					t.Fatalf("mask %d: %v", mask, row)
				}
			}
		}
		if rows.Next() {
			t.Fatal("extra row")
		}
	}
}
