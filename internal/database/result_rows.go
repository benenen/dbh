package database

import (
	"encoding/json"
	"errors"
	"sort"
)

// NewResultRows returns a single, already buffered result set.
func NewResultRows(columns []string, rows []Row) Rows {
	return &resultRows{columns: columns, rows: rows}
}

// NewValueRows builds a buffered result set from tabular values.
func NewValueRows(columns []string, values [][]any) Rows {
	rows := make([]Row, len(values))
	if len(values) > 0 {
		keys := objectKeys(columns)
		for i, row := range values {
			rows[i] = Row{Values: row, Object: object{keys: keys, values: row}}
		}
	}
	return NewResultRows(columns, rows)
}

type resultRows struct {
	columns []string
	rows    []Row
	pos     int
}

func (r *resultRows) Columns() ([]string, error) { return r.columns, nil }

func (r *resultRows) Next() bool {
	if r.pos >= len(r.rows) {
		return false
	}
	r.pos++
	return true
}

func (r *resultRows) Row() (Row, error) {
	if r.pos == 0 {
		return Row{}, errors.New("no current row")
	}
	return r.rows[r.pos-1], nil
}

func (*resultRows) Err() error          { return nil }
func (*resultRows) NextResultSet() bool { return false }
func (*resultRows) Close() error        { return nil }

type memRows struct {
	cols []string
	rows [][]any
	idx  int
	keys []string
}

// NewMemoryRows wraps raw values and invalidates the current row at EOF.
func NewMemoryRows(cols []string, rows [][]any) Rows {
	return &memRows{cols: cols, rows: rows, idx: -1, keys: objectKeys(cols)}
}

func (r *memRows) Columns() ([]string, error) { return r.cols, nil }
func (r *memRows) Next() bool {
	r.idx++
	return r.idx < len(r.rows)
}
func (r *memRows) Row() (Row, error) {
	if r.idx < 0 || r.idx >= len(r.rows) {
		return Row{}, errors.New("row index out of bounds")
	}
	v := r.rows[r.idx]
	return Row{Values: v, Object: object{keys: r.keys, values: v}}, nil
}
func (r *memRows) Err() error          { return nil }
func (r *memRows) NextResultSet() bool { return false }
func (r *memRows) Close() error        { return nil }

// NewJSONRows converts a decoded JSON response to tabular rows, retaining original objects.
func NewJSONRows(val any) Rows {
	switch v := val.(type) {
	case []any:
		return rowsFromJSONArray(v)
	case map[string]any:
		compact, _ := json.Marshal(v)
		return NewResultRows(
			[]string{"document"},
			[]Row{{Values: []any{string(compact)}, Object: v}},
		)
	default:
		return NewValueRows([]string{"value"}, [][]any{{v}})
	}
}

func rowsFromJSONArray(items []any) Rows {
	if len(items) == 0 {
		return NewValueRows(nil, nil)
	}
	keySet := map[string]bool{}

	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			rows := make([][]any, len(items))
			for i, it := range items {
				rows[i] = []any{it}
			}
			return NewValueRows([]string{"value"}, rows)
		}

		for k := range m {
			keySet[k] = true
		}
	}
	cols := make([]string, 0, len(keySet))
	for k := range keySet {
		cols = append(cols, k)
	}
	sort.Strings(cols)
	rows := make([]Row, len(items))
	for i, item := range items {
		m := item.(map[string]any)
		vals := make([]any, len(cols))
		for j, col := range cols {
			vals[j] = m[col]
		}
		rows[i] = Row{Values: vals, Object: m}
	}
	return NewResultRows(cols, rows)
}
