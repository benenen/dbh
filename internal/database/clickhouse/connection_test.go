package clickhouse

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/benenen/dbh/internal/database"
)

type recordingConnection struct {
	database.Connection
	queries, execs int
	err            error
}

func FuzzQueryDispatchAfterNestedComments(f *testing.F) {
	f.Add(uint8(2), true)
	f.Add(uint8(4), false)
	f.Fuzz(func(t *testing.T, depth uint8, write bool) {
		n := int(depth%32) + 1
		query := strings.Repeat("/* outer ", n) + strings.Repeat(" ; */ ", n)
		inner := &recordingConnection{}
		conn := &connection{inner}
		wantReads, wantWrites := 1, 0
		if write {
			query += "INSERT INTO t VALUES (1)"
			wantReads, wantWrites = 0, 1
		} else {
			query += "SELECT 1"
		}
		rows, err := conn.Query(context.Background(), query)
		if err != nil {
			t.Fatal(err)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		if inner.queries != wantReads || inner.execs != wantWrites {
			t.Fatalf("depth %d, write %v: executed %d reads and %d writes", n, write, inner.queries, inner.execs)
		}
	})
}

func (c *recordingConnection) Query(context.Context, string, ...any) (database.Rows, error) {
	c.queries++
	return emptyRows{}, c.err
}
func (c *recordingConnection) Exec(context.Context, string, ...any) error { c.execs++; return c.err }
func TestQueryDispatch(t *testing.T) {
	for _, test := range []struct {
		query string
		write bool
	}{
		{"/* header */ -- line\n # line\n INSERT INTO t VALUES (1)", true},
		{"CREATE TABLE t (id UInt64) ENGINE=Memory", true},
		{"/* outer /* inner */ outer */ CREATE TABLE t (id UInt64) ENGINE=Memory", true},
		{"/* outer /* inner /* deeper */ inner */ outer */ INSERT INTO t VALUES (1)", true},
		{"/* outer /* inner */ outer */ SELECT 1", false},
		{"SELECT 'INSERT INTO t'", false},
		{"WITH 1 AS x SELECT x", false},
		{"SHOW TABLES", false},
	} {
		t.Run(test.query, func(t *testing.T) {
			failure := errors.New("write failed")
			for _, err := range []error{nil, failure} {
				inner := &recordingConnection{err: err}
				conn := &connection{inner}
				rows, got := conn.Query(context.Background(), test.query)
				if !errors.Is(got, err) {
					t.Fatalf("error: %v", got)
				}
				if test.write && (inner.execs != 1 || inner.queries != 0) {
					t.Fatal("write must execute exactly once")
				}
				if !test.write && (inner.queries != 1 || inner.execs != 0) {
					t.Fatal("read must retain rows")
				}
				if err == nil {
					if rows.Next() {
						t.Fatal("unexpected row")
					}
					if err := rows.Close(); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}
