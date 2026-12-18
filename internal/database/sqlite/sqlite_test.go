package sqlite

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestIsRemoteURL(t *testing.T) {
	for _, dsn := range []string{
		"libsql://demo.turso.io",
		"LIBSQL+HTTPS://demo.turso.io?authToken=abc",
		"libsql+http://127.0.0.1:8080",
		"https://demo.turso.io",
		"http://127.0.0.1:8080",
	} {
		if !IsRemoteURL(dsn) {
			t.Errorf("IsRemoteURL(%q) = false, want true", dsn)
		}
	}
	for _, dsn := range []string{
		":memory:",
		"./demo.db",
		"file:test.db?mode=ro",
		"/tmp/test.sqlite",
	} {
		if IsRemoteURL(dsn) {
			t.Errorf("IsRemoteURL(%q) = true, want false", dsn)
		}
	}
}

func TestLocalSQLiteAndProxyRejection(t *testing.T) {
	d := Driver{}
	ctx := context.Background()

	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	if _, err := d.Open(ctx, ":memory:", dial); err == nil || !strings.Contains(err.Error(), "proxies are not supported") {
		t.Fatalf("expected proxy rejection for local sqlite, got %v", err)
	}

	conn, err := d.Open(ctx, ":memory:", nil)
	if err != nil {
		t.Fatalf("Open(:memory:): %v", err)
	}
	defer func() { _ = conn.Close() }()

	if err := conn.Exec(ctx, "CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL)"); err != nil {
		t.Fatalf("CREATE TABLE: %v", err)
	}
	tables, err := d.Tables(ctx, conn)
	if err != nil || !slices.Equal(tables, []string{"users"}) {
		t.Fatalf("Tables = (%v, %v), want [users]", tables, err)
	}
	ddl, err := d.DDL(ctx, conn, "users")
	if err != nil || !strings.Contains(ddl, "CREATE TABLE users") {
		t.Fatalf("DDL = (%q, %v)", ddl, err)
	}
}

func TestLibSQLDriver(t *testing.T) {
	var authHeader string
	var batons []string
	var closed atomic.Bool
	var lastArgs []hranaValue

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		if r.URL.Path == "/unauthorized/v2/pipeline" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"invalid token"}`)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v2/pipeline" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req hranaPipelineRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		batons = append(batons, req.Baton)
		w.Header().Set("Content-Type", "application/json")

		if len(req.Requests) > 0 && req.Requests[0].Type == "close" {
			closed.Store(true)
			_, _ = io.WriteString(w, `{"baton":"","results":[{"type":"ok"}]}`)
			return
		}
		stmt := req.Requests[0].Stmt
		lastArgs = stmt.Args

		switch {
		case stmt.SQL == "SELECT 1":
			_, _ = io.WriteString(w, `{"baton":"b-1","results":[{"type":"ok","response":{"type":"execute","result":{"cols":[{"name":"1"}],"rows":[[{"type":"integer","value":"1"}]]}}}]}`)
		case strings.Contains(stmt.SQL, "sqlite_master"):
			_, _ = io.WriteString(w, `{"baton":"b-2","results":[{"type":"ok","response":{"type":"execute","result":{"cols":[{"name":"name"}],"rows":[[{"type":"text","value":"users"}]]}}}]}`)
		case strings.Contains(stmt.SQL, "pragma_table_info"):
			_, _ = io.WriteString(w, `{"baton":"b-3","results":[{"type":"ok","response":{"type":"execute","result":{"cols":[{"name":"name"}],"rows":[[{"type":"text","value":"id"}],[{"type":"text","value":"name"}]]}}}]}`)
		case strings.Contains(stmt.SQL, "pragma_table_list"):
			_, _ = io.WriteString(w, `{"baton":"b-4","results":[{"type":"ok","response":{"type":"execute","result":{"cols":[{"name":"schema"}],"rows":[[{"type":"text","value":"main"}]]}}}]}`)
		case strings.Contains(stmt.SQL, "sqlite_schema") && strings.Contains(stmt.SQL, "'table'"):
			_, _ = io.WriteString(w, `{"baton":"b-5","results":[{"type":"ok","response":{"type":"execute","result":{"cols":[{"name":"sql"}],"rows":[[{"type":"text","value":"CREATE TABLE users (id INT, name TEXT)"}]]}}}]}`)
		case strings.Contains(stmt.SQL, "sqlite_schema") && strings.Contains(stmt.SQL, "'index'"):
			_, _ = io.WriteString(w, `{"baton":"b-6","results":[{"type":"ok","response":{"type":"execute","result":{"cols":[{"name":"sql"}],"rows":[]}}}]}`)
		case strings.HasPrefix(stmt.SQL, "SELECT ?"):
			blob := base64.StdEncoding.EncodeToString([]byte("hi"))
			_, _ = io.WriteString(w, `{"baton":"b-7","results":[{"type":"ok","response":{"type":"execute","result":{"cols":[{"name":"n"},{"name":"i"},{"name":"f"},{"name":"t"},{"name":"b"}],"rows":[[{"type":"null"},{"type":"integer","value":"42"},{"type":"float","value":3.5},{"type":"text","value":"ok"},{"type":"blob","base64":"`+blob+`"}]]}}}]}`)
		case stmt.SQL == "BROKEN SQL":
			_, _ = io.WriteString(w, `{"baton":"b-8","results":[{"type":"error","error":{"code":"SQL_INPUT_ERROR","message":"syntax error"}}]}`)
		default:
			_, _ = io.WriteString(w, `{"baton":"b-x","results":[{"type":"ok","response":{"type":"execute","result":{"cols":[],"rows":[]}}}]}`)
		}
	}))
	defer srv.Close()

	var dialed atomic.Bool
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialed.Store(true)
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}

	d := Driver{}
	ctx := context.Background()
	hostPort := strings.TrimPrefix(srv.URL, "http://")

	// 1. Open via libsql://...?tls=false&authToken=tok123
	conn, err := d.Open(ctx, "libsql://"+hostPort+"?tls=false&authToken=tok123", dial)
	if err != nil {
		t.Fatalf("Open(libsql://): %v", err)
	}
	if !dialed.Load() {
		t.Fatal("expected custom dial to be used for remote libSQL")
	}
	if authHeader != "Bearer tok123" {
		t.Fatalf("Authorization = %q, want Bearer tok123", authHeader)
	}

	// 2. Parameter encoding & all 5 Hrana types decoding
	rows, err := conn.Query(ctx, "SELECT ?, ?, ?, ?, ?, ?", nil, 42, 3.5, true, "ok", []byte("hi"))
	if err != nil {
		t.Fatalf("Query with params: %v", err)
	}
	if len(lastArgs) != 6 ||
		lastArgs[0].Type != "null" ||
		lastArgs[1].Type != "integer" || lastArgs[1].Value != "42" ||
		lastArgs[2].Type != "float" ||
		lastArgs[3].Type != "integer" || lastArgs[3].Value != "1" ||
		lastArgs[4].Type != "text" || lastArgs[4].Value != "ok" ||
		lastArgs[5].Type != "blob" {
		t.Fatalf("encoded args = %+v", lastArgs)
	}
	if !rows.Next() {
		t.Fatal("expected 1 row")
	}
	row, err := rows.Row()
	if err != nil {
		t.Fatalf("Row: %v", err)
	}
	if row.Values[0] != nil ||
		row.Values[1] != int64(42) ||
		row.Values[2] != 3.5 ||
		row.Values[3] != "ok" ||
		!bytes.Equal(row.Values[4].([]byte), []byte("hi")) {
		t.Fatalf("decoded row values = %#v", row.Values)
	}
	_ = rows.Close()

	// 3. Metadata over libSQL
	tables, err := d.Tables(ctx, conn)
	if err != nil || !slices.Equal(tables, []string{"users"}) {
		t.Fatalf("Tables = (%v, %v)", tables, err)
	}
	cols, err := d.Columns(ctx, conn, "users")
	if err != nil || !slices.Equal(cols, []string{"id", "name"}) {
		t.Fatalf("Columns = (%v, %v)", cols, err)
	}
	ddl, err := d.DDL(ctx, conn, "users")
	if err != nil || !strings.Contains(ddl, "CREATE TABLE users") {
		t.Fatalf("DDL = (%q, %v)", ddl, err)
	}

	// 4. Hrana error result
	if _, err := conn.Query(ctx, "BROKEN SQL"); err == nil || !strings.Contains(err.Error(), "syntax error") {
		t.Fatalf("expected Hrana error, got %v", err)
	}

	// 5. Close sends Hrana close request with baton
	if err := conn.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !closed.Load() {
		t.Fatal("expected Hrana close request on conn.Close()")
	}
	if len(batons) < 3 || batons[0] != "" || batons[1] != "b-1" {
		t.Fatalf("unexpected baton sequence: %v", batons)
	}

	// 6. HTTP 401 failure on libsql+http://
	if _, err := d.Open(ctx, "libsql+http://"+hostPort+"/unauthorized", nil); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected HTTP 401 error, got %v", err)
	}
}
