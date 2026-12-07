package database

import "errors"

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
