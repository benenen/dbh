package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func FuzzObjectKeepsEveryAlias(f *testing.F) {
	for _, seed := range []string{"id,id,id_2", ",_2,,", "a,a_2,a,a_2,a_2_2", "主键,主键"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > 128 {
			return
		}
		columns := strings.Split(input, ",")
		// Each duplicate receives the smallest unused suffix without reserving
		// another column's original name.
		want := make([]string, 0, len(columns))
		for _, column := range columns {
			name := column
			for suffix := 2; slices.Contains(want, name); suffix++ {
				name = column + "_" + strconv.Itoa(suffix)
				for slices.Contains(columns, name) {
					suffix++
					name = column + "_" + strconv.Itoa(suffix)
				}
			}
			want = append(want, name)
		}
		if got := newObject(columns, nil).keys; !slices.Equal(got, want) {
			t.Fatalf("aliases %q: got %q, want %q", columns, got, want)
		}
	})
}

type twoSetDriver struct{}

func (d twoSetDriver) Driver() driver.Driver                        { return d }
func (d twoSetDriver) Connect(context.Context) (driver.Conn, error) { return d.Open("") }
func (twoSetDriver) Open(string) (driver.Conn, error)               { return twoSetConn{}, nil }

type twoSetConn struct{ driver.Conn }

func (twoSetConn) Close() error { return nil }
func (twoSetConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &twoSetRows{}, nil
}

type twoSetRows struct {
	second bool
	rows   int
}

func (r *twoSetRows) Columns() []string {
	if r.second {
		return []string{"blob", "again"}
	}
	return []string{"id", "id"}
}
func (r *twoSetRows) ColumnTypeDatabaseTypeName(i int) string {
	if r.second && i == 0 {
		return "VARBINARY"
	}
	return "VARCHAR"
}
func (*twoSetRows) Close() error { return nil }
func (r *twoSetRows) Next(dest []driver.Value) error {
	if r.rows == 2 {
		return io.EOF
	}
	r.rows++
	dest[0] = []byte("ascii")
	dest[1] = int64(r.rows)
	return nil
}
func (r *twoSetRows) HasNextResultSet() bool { return !r.second }
func (r *twoSetRows) NextResultSet() error {
	r.second, r.rows = true, 0
	return nil
}

func TestSQLRowMetadataFollowsResultSet(t *testing.T) {
	db := sql.OpenDB(twoSetDriver{})
	conn, err := ConnectSQL(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	rows, err := conn.Query(context.Background(), "two result sets")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	read := func() Row {
		t.Helper()
		if !rows.Next() {
			t.Fatalf("expected another row: %v", rows.Err())
		}
		row, err := rows.Row()
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	first, second := read(), read()
	if rows.Next() || !rows.NextResultSet() {
		t.Fatal("expected the second result set")
	}
	third, fourth := read(), read()
	want := []string{
		`{"id":"ascii","id_2":1}`, `{"id":"ascii","id_2":2}`,
		`{"blob":"0x6173636969","again":1}`, `{"blob":"0x6173636969","again":2}`,
	}
	for i, row := range []Row{first, second, third, fourth} {
		got, err := json.Marshal(row.Object)
		if err != nil || string(got) != want[i] {
			t.Fatalf("row %d: got %s, want %s (%v)", i, got, want[i], err)
		}
	}
}
