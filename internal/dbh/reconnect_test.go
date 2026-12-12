package dbh

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/benenen/dbh/internal/database"
	"github.com/benenen/dbh/internal/database/registry"
)

type watcherConn struct {
	dead      atomic.Bool
	totalRows int
	closed    bool
}

func (c *watcherConn) Query(ctx context.Context, _ string, _ ...any) (database.Rows, error) {
	if c.dead.Load() {
		return nil, driver.ErrBadConn
	}
	r := &watcherRows{
		conn:     c,
		total:    c.totalRows,
		finishCh: make(chan struct{}),
		doneCh:   make(chan struct{}),
	}
	go func() {
		defer close(r.doneCh)
		select {
		case <-ctx.Done():
			c.dead.Store(true)
		case <-r.finishCh:
		}
	}()
	return r, nil
}

func (c *watcherConn) Exec(context.Context, string, ...any) error { return nil }
func (c *watcherConn) Close() error                               { return nil }

type watcherRows struct {
	conn      *watcherConn
	total     int
	read      int
	finishCh  chan struct{}
	doneCh    chan struct{}
	closeOnce sync.Once
	closeErr  error
}

func (r *watcherRows) Columns() ([]string, error) { return []string{"id"}, nil }
func (r *watcherRows) Next() bool {
	if r.conn.dead.Load() || r.read >= r.total {
		return false
	}
	r.read++
	return true
}
func (r *watcherRows) Row() (database.Row, error) {
	return database.NewRow([]string{"id"}, []any{r.read}), nil
}
func (r *watcherRows) Err() error          { return nil }
func (r *watcherRows) NextResultSet() bool { return false }
func (r *watcherRows) Close() error {
	r.closeOnce.Do(func() {
		r.conn.closed = true
		select {
		case r.finishCh <- struct{}{}:
		case <-r.doneCh:
		}
		<-r.doneCh
		if r.conn.dead.Load() {
			r.closeErr = driver.ErrBadConn
		}
	})
	return r.closeErr
}

func TestTruncatedPagerClosesRowsBeforeTimeout(t *testing.T) {
	backend, err := registry.Lookup("mysql")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		maxRows int
		wantSub string
	}{
		{name: "truncated", maxRows: 2, wantSub: "Result truncated after 2 rows"},
		{name: "untruncated", maxRows: 10, wantSub: "(5 rows)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := &watcherConn{totalRows: 5}
			var out, notice bytes.Buffer
			s := &Session{
				Conn:    conn,
				Driver:  "mysql",
				backend: backend,
				Timeout: 80 * time.Millisecond,
				MaxRows: tc.maxRows,
				Notice:  &notice,
				Pager: func(pagerRequest) (bool, error) {
					time.Sleep(180 * time.Millisecond)
					return true, nil
				},
			}
			if err := s.Execute(context.Background(), "SELECT id FROM t;", "table", &out); err != nil {
				t.Fatalf("first query failed: %v", err)
			}
			combined := out.String() + notice.String()
			if !strings.Contains(combined, tc.wantSub) {
				t.Fatalf("expected %q in output/notice, got out=%q notice=%q", tc.wantSub, out.String(), notice.String())
			}
			if conn.dead.Load() {
				t.Fatal("expected connection to remain alive after pager closed")
			}

			out.Reset()
			notice.Reset()
			s.Pager = nil
			if err := s.Execute(context.Background(), "SELECT id FROM t;", "table", &out); err != nil {
				t.Fatalf("second query failed: %v", err)
			}
			if !strings.Contains(out.String(), "rows)") {
				t.Fatalf("expected second query rows output, got %q", out.String())
			}
		})
	}
}

type closeErrRows struct {
	database.Rows
	closeErr error
	read     int
}

func (r *closeErrRows) Columns() ([]string, error) { return []string{"id"}, nil }
func (r *closeErrRows) Next() bool {
	if r.read >= 3 {
		return false
	}
	r.read++
	return true
}
func (r *closeErrRows) Row() (database.Row, error) {
	return database.NewRow([]string{"id"}, []any{r.read}), nil
}
func (r *closeErrRows) Err() error          { return nil }
func (r *closeErrRows) NextResultSet() bool { return false }
func (r *closeErrRows) Close() error        { return r.closeErr }

type closeErrConn struct {
	database.Connection
	rows database.Rows
}

func (c closeErrConn) Query(context.Context, string, ...any) (database.Rows, error) {
	return c.rows, nil
}
func (c closeErrConn) Exec(context.Context, string, ...any) error { return nil }
func (c closeErrConn) Close() error                               { return nil }

func TestTruncatedCloseRowsErrorReturned(t *testing.T) {
	backend, err := registry.Lookup("sqlite")
	if err != nil {
		t.Fatal(err)
	}
	wantErr := errors.New("close failed")
	s := &Session{
		Conn:    closeErrConn{rows: &closeErrRows{closeErr: wantErr}},
		Driver:  "sqlite",
		backend: backend,
		Timeout: time.Second,
		MaxRows: 1,
	}
	err = s.Execute(context.Background(), "SELECT 1;", "table", &bytes.Buffer{})
	if !errors.Is(err, wantErr) {
		t.Fatalf("expected %v, got %v", wantErr, err)
	}
}

func TestIsBrokenConnectionError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "bad conn", err: driver.ErrBadConn, want: true},
		{name: "wrapped bad conn", err: fmt.Errorf("wrap: %w", driver.ErrBadConn), want: true},
		{name: "conn done", err: sql.ErrConnDone, want: true},
		{name: "wrapped conn done", err: fmt.Errorf("wrap: %w", sql.ErrConnDone), want: true},
		{name: "deadline", err: context.DeadlineExceeded, want: false},
		{name: "other", err: errors.New("syntax error"), want: false},
		{name: "nil", err: nil, want: false},
	}
	for _, tc := range cases {
		if got := isBrokenConnectionError(tc.err); got != tc.want {
			t.Fatalf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestIsSafeAutoRetryQuery(t *testing.T) {
	mysqlBackend, err := registry.Lookup("mysql")
	if err != nil {
		t.Fatal(err)
	}
	pgBackend, err := registry.Lookup("postgres")
	if err != nil {
		t.Fatal(err)
	}
	mongoBackend, err := registry.Lookup("mongo")
	if err != nil {
		t.Fatal(err)
	}
	redisBackend, err := registry.Lookup("redis")
	if err != nil {
		t.Fatal(err)
	}
	esBackend, err := registry.Lookup("elasticsearch")
	if err != nil {
		t.Fatal(err)
	}
	neo4jBackend, err := registry.Lookup("neo4j")
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		query  string
		syntax database.Syntax
		want   bool
	}{
		{name: "select", query: "SELECT * FROM users;", syntax: mysqlBackend.Syntax(), want: true},
		{name: "commented select", query: "/* note */ -- c\nselect 1;", syntax: mysqlBackend.Syntax(), want: true},
		{name: "show", query: "SHOW TABLES;", syntax: mysqlBackend.Syntax(), want: true},
		{name: "describe", query: "DESCRIBE users;", syntax: mysqlBackend.Syntax(), want: true},
		{name: "desc", query: "DESC users;", syntax: mysqlBackend.Syntax(), want: true},
		{name: "explain", query: "EXPLAIN SELECT 1;", syntax: mysqlBackend.Syntax(), want: true},
		{name: "values", query: "VALUES (1, 2);", syntax: pgBackend.Syntax(), want: true},
		{name: "table", query: "TABLE users;", syntax: pgBackend.Syntax(), want: true},
		{name: "use", query: "USE app;", syntax: mysqlBackend.Syntax(), want: true},
		{name: "read cte", query: "WITH c AS (SELECT 1) SELECT * FROM c;", syntax: pgBackend.Syntax(), want: true},
		{name: "write cte delete", query: "WITH d AS (DELETE FROM t RETURNING *) SELECT * FROM d;", syntax: pgBackend.Syntax(), want: false},
		{name: "write cte insert", query: "WITH i AS (INSERT INTO t VALUES (1)) SELECT * FROM i;", syntax: pgBackend.Syntax(), want: false},
		{name: "insert", query: "INSERT INTO t VALUES (1);", syntax: mysqlBackend.Syntax(), want: false},
		{name: "update", query: "UPDATE t SET a=1;", syntax: mysqlBackend.Syntax(), want: false},
		{name: "delete", query: "DELETE FROM t;", syntax: mysqlBackend.Syntax(), want: false},
		{name: "create", query: "CREATE TABLE t (id INT);", syntax: mysqlBackend.Syntax(), want: false},
		{name: "drop", query: "DROP TABLE t;", syntax: mysqlBackend.Syntax(), want: false},
		{name: "alter", query: "ALTER TABLE t ADD COLUMN x INT;", syntax: mysqlBackend.Syntax(), want: false},
		{name: "call", query: "CALL my_proc();", syntax: mysqlBackend.Syntax(), want: false},
		{name: "exec", query: "EXEC my_proc;", syntax: mysqlBackend.Syntax(), want: false},
		{name: "begin", query: "BEGIN;", syntax: mysqlBackend.Syntax(), want: false},
		{name: "commit", query: "COMMIT;", syntax: mysqlBackend.Syntax(), want: false},
		{name: "rollback", query: "ROLLBACK;", syntax: mysqlBackend.Syntax(), want: false},
		{name: "set", query: "SET autocommit = 0;", syntax: mysqlBackend.Syntax(), want: false},
		{name: "mongo", query: `{"find":"users"}`, syntax: mongoBackend.Syntax(), want: false},
		{name: "redis", query: "GET k", syntax: redisBackend.Syntax(), want: false},
		{name: "es", query: "GET /_search", syntax: esBackend.Syntax(), want: false},
		{name: "neo4j", query: "MATCH (n) RETURN n;", syntax: neo4jBackend.Syntax(), want: false},
	}
	for _, tc := range cases {
		if got := isSafeAutoRetryQuery(tc.query, tc.syntax); got != tc.want {
			t.Fatalf("%s (%q): got %v, want %v", tc.name, tc.query, got, tc.want)
		}
	}
}

func TestTxTracker(t *testing.T) {
	mysqlBackend, err := registry.Lookup("mysql")
	if err != nil {
		t.Fatal(err)
	}
	syntax := mysqlBackend.Syntax()
	var tx txTracker

	if tx.active() {
		t.Fatal("expected new tracker inactive")
	}
	tx.observe("BEGIN;", syntax)
	if !tx.active() {
		t.Fatal("expected BEGIN to activate tracker")
	}
	tx.observe("COMMIT;", syntax)
	if tx.active() {
		t.Fatal("expected COMMIT to deactivate tracker")
	}

	tx.observe("START TRANSACTION;", syntax)
	if !tx.active() {
		t.Fatal("expected START TRANSACTION to activate tracker")
	}
	tx.observe("ROLLBACK TO SAVEPOINT sp1;", syntax)
	if !tx.active() {
		t.Fatal("expected ROLLBACK TO SAVEPOINT to keep tracker active")
	}
	tx.observe("ROLLBACK TO sp1;", syntax)
	if !tx.active() {
		t.Fatal("expected ROLLBACK TO to keep tracker active")
	}
	tx.observe("ROLLBACK;", syntax)
	if tx.active() {
		t.Fatal("expected ROLLBACK to deactivate tracker")
	}

	tx.observe("BEGIN;", syntax)
	tx.observe("END WORK;", syntax)
	if tx.active() {
		t.Fatal("expected END WORK to deactivate tracker")
	}

	tx.observe("SET autocommit = 0;", syntax)
	if !tx.active() {
		t.Fatal("expected SET autocommit = 0 to activate tracker")
	}
	tx.observe("SET SESSION autocommit = 1;", syntax)
	if tx.active() {
		t.Fatal("expected SET SESSION autocommit = 1 to deactivate tracker")
	}
	tx.observe("SET @@autocommit = OFF;", syntax)
	if !tx.active() {
		t.Fatal("expected SET @@autocommit = OFF to activate tracker")
	}
	tx.observe("SET autocommit = ON;", syntax)
	if tx.active() {
		t.Fatal("expected SET autocommit = ON to deactivate tracker")
	}

	tx.observe("BEGIN;", syntax)
	tx.observe("SET autocommit = 0;", syntax)
	tx.reset()
	if tx.active() {
		t.Fatal("expected reset to clear both flags")
	}
}

func TestSessionNilConnAfterFailedReconnect(t *testing.T) {
	ctx := context.Background()
	p := Profile{Name: "mem", Driver: "sqlite", DSN: ":memory:"}
	s, err := openSession(ctx, p, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	badProfile := Profile{Name: "bad", Driver: "no-such-driver", DSN: ":memory:"}
	if err := s.Reconnect(ctx, badProfile); err == nil {
		t.Fatal("expected Reconnect to fail")
	}
	if _, ok := s.Conn.(closedConnection); !ok {
		t.Fatalf("expected closedConnection after failed Reconnect, got %T", s.Conn)
	}
	if err := s.Execute(ctx, "SELECT 1;", "table", &bytes.Buffer{}); !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("Execute: expected sql.ErrConnDone, got %v", err)
	}
	if err := s.UseDatabase(ctx, "main"); err == nil {
		t.Fatal("UseDatabase: expected error, got nil")
	}
	if _, err := s.Databases(ctx); err == nil {
		t.Fatal("Databases: expected error, got nil")
	}
	if _, err := s.Tables(ctx); !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("Tables: expected sql.ErrConnDone, got %v", err)
	}
	mysqlBackend, err := registry.Lookup("mysql")
	if err != nil {
		t.Fatal(err)
	}
	mysqlClosed := &Session{Conn: closedConnection{}, Driver: "mysql", Timeout: time.Second, backend: mysqlBackend}
	if err := mysqlClosed.UseDatabase(ctx, "other"); !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("mysql UseDatabase: expected sql.ErrConnDone, got %v", err)
	}
}

type failingConn struct {
	err error
}

func (c failingConn) Query(context.Context, string, ...any) (database.Rows, error) {
	return nil, c.err
}
func (c failingConn) Exec(context.Context, string, ...any) error { return c.err }
func (c failingConn) Close() error                               { return nil }

func TestExecuteWithAutoReconnect(t *testing.T) {
	ctx := context.Background()
	p := Profile{Name: "mem", Driver: "sqlite", DSN: ":memory:"}
	backend, err := registry.Lookup("sqlite")
	if err != nil {
		t.Fatal(err)
	}

	for _, brokenErr := range []error{driver.ErrBadConn, sql.ErrConnDone} {
		t.Run("safe_read_auto_reconnect_"+brokenErr.Error(), func(t *testing.T) {
			s := &Session{
				Conn:    failingConn{err: brokenErr},
				Driver:  "sqlite",
				Timeout: 5 * time.Second,
				backend: backend,
			}
			defer s.Close()
			tx := &txTracker{}
			var out, errOut bytes.Buffer
			execErr, interrupted := executeWithAutoReconnect(ctx, s, p, tx, &errOut, "Running query", isSafeAutoRetryQuery("SELECT 1;", s.syntax()), func(qCtx context.Context) error {
				return s.Execute(qCtx, "SELECT 1;", "table", &out)
			})
			if interrupted || execErr != nil {
				t.Fatalf("expected auto-reconnect and retry to succeed, got interrupted=%v err=%v", interrupted, execErr)
			}
			if !strings.Contains(errOut.String(), "Connection lost; reconnected to mem") {
				t.Fatalf("expected reconnect notice, got %q", errOut.String())
			}
			if !strings.Contains(out.String(), "(1 rows)") {
				t.Fatalf("expected query result after retry, got %q", out.String())
			}
		})
	}

	t.Run("write_query_not_retried", func(t *testing.T) {
		s := &Session{
			Conn:    failingConn{err: driver.ErrBadConn},
			Driver:  "sqlite",
			Timeout: 5 * time.Second,
			backend: backend,
		}
		tx := &txTracker{}
		var errOut bytes.Buffer
		execErr, interrupted := executeWithAutoReconnect(ctx, s, p, tx, &errOut, "Running query", isSafeAutoRetryQuery("INSERT INTO t VALUES (1);", s.syntax()), func(qCtx context.Context) error {
			return s.Execute(qCtx, "INSERT INTO t VALUES (1);", "table", &bytes.Buffer{})
		})
		if interrupted || !errors.Is(execErr, driver.ErrBadConn) {
			t.Fatalf("expected driver.ErrBadConn without retry, got interrupted=%v err=%v", interrupted, execErr)
		}
		if strings.Contains(errOut.String(), "reconnected") {
			t.Fatalf("did not expect auto-reconnect for write query, got %q", errOut.String())
		}
		printBrokenConnectionHint(&errOut, execErr, tx.active())
		if !strings.Contains(errOut.String(), `Use \reconnect`) {
			t.Fatalf("expected \\reconnect hint, got %q", errOut.String())
		}
	})

	t.Run("in_tx_read_query_not_retried", func(t *testing.T) {
		s := &Session{
			Conn:    failingConn{err: driver.ErrBadConn},
			Driver:  "sqlite",
			Timeout: 5 * time.Second,
			backend: backend,
		}
		tx := &txTracker{inTx: true}
		var errOut bytes.Buffer
		execErr, interrupted := executeWithAutoReconnect(ctx, s, p, tx, &errOut, "Running query", isSafeAutoRetryQuery("SELECT 1;", s.syntax()), func(qCtx context.Context) error {
			return s.Execute(qCtx, "SELECT 1;", "table", &bytes.Buffer{})
		})
		if interrupted || !errors.Is(execErr, driver.ErrBadConn) {
			t.Fatalf("expected driver.ErrBadConn without retry in tx, got interrupted=%v err=%v", interrupted, execErr)
		}
		if strings.Contains(errOut.String(), "reconnected") {
			t.Fatalf("did not expect auto-reconnect while in transaction, got %q", errOut.String())
		}
		printBrokenConnectionHint(&errOut, execErr, tx.active())
		if !strings.Contains(errOut.String(), "rolled back") || !strings.Contains(errOut.String(), `\reconnect`) {
			t.Fatalf("expected transaction loss hint, got %q", errOut.String())
		}
	})

	t.Run("failed_auto_reconnect_reports_and_preserves_err", func(t *testing.T) {
		s := &Session{
			Conn:    failingConn{err: driver.ErrBadConn},
			Driver:  "sqlite",
			Timeout: 5 * time.Second,
			backend: backend,
		}
		tx := &txTracker{}
		badProfile := Profile{Name: "bad", Driver: "no-such-driver", DSN: ":memory:"}
		var errOut bytes.Buffer
		execErr, interrupted := executeWithAutoReconnect(ctx, s, badProfile, tx, &errOut, "Running query", true, func(qCtx context.Context) error {
			return s.Execute(qCtx, "SELECT 1;", "table", &bytes.Buffer{})
		})
		if interrupted || !errors.Is(execErr, driver.ErrBadConn) {
			t.Fatalf("expected original error driver.ErrBadConn, got interrupted=%v err=%v", interrupted, execErr)
		}
		if !strings.Contains(errOut.String(), "Auto-reconnect failed:") {
			t.Fatalf("expected Auto-reconnect failed message, got %q", errOut.String())
		}
	})
}

// A statement that can execute a write must not be replayed by reconnect or F5.
func TestWrappedDMLReplay(t *testing.T) {
	syntax := database.Syntax{NestedComments: true}
	for _, read := range []string{"EXPLAIN ANALYZE SELECT 'DELETE'", "WITH c AS (SELECT 1 /* UPDATE */) SELECT * FROM c"} {
		if !isSafeAutoRetryQuery(read, syntax) || !isRefreshableQuery(read, syntax) {
			t.Errorf("read replay blocked: %s", read)
		}
	}
	for _, write := range []string{"DELETE FROM t", "INSERT INTO t VALUES (1)", "UPDATE t SET x=1"} {
		for _, wrapper := range []string{"%s", "WITH c AS (SELECT 1) %s", "WITH c AS (%s RETURNING *) SELECT * FROM c", "EXPLAIN ANALYZE %s", "EXPLAIN (ANALYZE true) %s"} {
			q := fmt.Sprintf(wrapper, write)
			if isSafeAutoRetryQuery(q, syntax) || isRefreshableQuery(q, syntax) {
				t.Errorf("replay allowed: %s", q)
			}
		}
	}
}

func TestPagerRowLimitProperty(t *testing.T) {
	backend, err := registry.Lookup("mysql")
	if err != nil {
		t.Fatal(err)
	}
	for n := range 9 {
		for limit := range 10 {
			conn := &watcherConn{totalRows: n}
			var out bytes.Buffer
			called := false
			s := Session{Conn: conn, Driver: "mysql", backend: backend, Timeout: time.Second, MaxRows: limit, Pager: func(req pagerRequest) (bool, error) {
				called = true
				truncated := limit > 0 && limit < n
				want := n
				if truncated {
					want = limit
				}
				if !conn.closed || conn.dead.Load() || req.truncated != truncated || len(req.rows) != want || req.refresh == nil || req.table != "items" {
					t.Fatalf("n=%d limit=%d closed=%v dead=%v request=%+v", n, limit, conn.closed, conn.dead.Load(), req)
				}
				return true, nil
			}}
			if err := s.Execute(context.Background(), "SELECT id FROM items;", "table", &out); err != nil || !called {
				t.Fatalf("n=%d limit=%d called=%v err=%v", n, limit, called, err)
			}
		}
	}
}
