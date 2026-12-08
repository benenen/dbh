package dbh

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// Opt-in tests run only against databases explicitly supplied by the developer.
func TestExternalDrivers(t *testing.T) {
	for driver, env := range map[string]string{"postgres": "DBH_TEST_POSTGRES_DSN", "mysql": "DBH_TEST_MYSQL_DSN"} {
		t.Run(driver, func(t *testing.T) {
			dsn := os.Getenv(env)
			if dsn == "" {
				t.Skip("set " + env + " to run")
			}
			ctx := context.Background()
			s, err := openSession(ctx, Profile{Name: "integration", Driver: driver, DSN: dsn}, 10*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			name := fmt.Sprintf("dbh_test_%d", time.Now().UnixNano())
			var out bytes.Buffer
			columns := "id INTEGER PRIMARY KEY, name VARCHAR(50) NOT NULL DEFAULT 'one'"
			if driver == "mysql" {
				columns += " COMMENT 'Display name'"
			}
			if err := s.Run(ctx, "CREATE TABLE "+name+" ("+columns+")", "table", &out); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := s.Run(ctx, "DROP TABLE "+name, "table", &out); err != nil {
					t.Errorf("cleanup: %v", err)
				}
			}()
			if driver == "postgres" {
				if err := s.Run(ctx, "COMMENT ON COLUMN "+name+".name IS 'Display name'", "json", &out); err != nil {
					t.Fatal(err)
				}
			}
			index := name + "_name"
			if err := s.Run(ctx, "CREATE UNIQUE INDEX "+index+" ON "+name+" (name)", "json", &out); err != nil {
				t.Fatal(err)
			}
			sql := fmt.Sprintf("INSERT INTO %s VALUES(1,'one'); BEGIN; INSERT INTO %s VALUES(2,'two'); ROLLBACK; SELECT * FROM %s ORDER BY id;", name, name, name)
			out.Reset()
			if err := s.Run(ctx, sql, "json", &out); err != nil {
				t.Fatal(err)
			}
			if out.String() != "{\"id\":1,\"name\":\"one\"}\n" {
				t.Fatalf("unexpected output: %s", out.String())
			}
			tables, err := s.Tables(ctx)
			if err != nil {
				t.Fatal(err)
			}
			found := ""
			for _, table := range tables {
				if table == name || strings.HasSuffix(table, "."+name) {
					found = table
					break
				}
			}
			if found == "" {
				t.Fatal("table absent from metadata")
			}
			cols, err := s.Columns(ctx, found)
			if err != nil || len(cols) != 2 {
				t.Fatalf("%v %v", cols, err)
			}
			out.Reset()
			if err := s.Describe(ctx, found, "json", &out); err != nil {
				t.Fatal(err)
			}
			metadata := metadataRows(t, &out)
			if len(metadata) != 4 || metadata[0]["primary_key_position"] != float64(1) ||
				metadata[1]["comment"] != "Display name" || metadata[1]["nullable"] != "NO" || metadata[1]["default"] == nil {
				t.Fatalf("unexpected description: %#v", metadata)
			}
			foundIndex := false
			for _, row := range metadata[2:] {
				if row["name"] == index {
					foundIndex = true
				}
			}
			if !foundIndex {
				t.Fatalf("index missing: %#v", metadata)
			}
		})
	}
}

func TestExternalMetadataNames(t *testing.T) {
	for driver, env := range map[string]string{"postgres": "DBH_TEST_POSTGRES_DSN", "clickhouse": "DBH_TEST_CLICKHOUSE_DSN", "mysql": "DBH_TEST_MYSQL_DSN"} {
		t.Run(driver, func(t *testing.T) {
			dsn := os.Getenv(env)
			if dsn == "" {
				t.Skip("set " + env + " to run")
			}
			ctx := context.Background()
			s, err := openSession(ctx, Profile{Name: "integration", Driver: driver, DSN: dsn}, 10*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			name := fmt.Sprintf("Dbh_Test_%d", time.Now().UnixNano())
			quoted := `"` + name + `"`
			ddl, lookups := "CREATE TABLE "+quoted+" (id INTEGER, note TEXT)", []string{"public." + name, quoted}
			switch driver {
			case "clickhouse":
				ddl, lookups = "CREATE TABLE "+name+" (id UInt64, note LowCardinality(Nullable(String))) ENGINE=MergeTree ORDER BY id", []string{name}
			case "mysql":
				quoted = "`" + name + "`"
				ddl, lookups = "CREATE TABLE "+quoted+" (id INTEGER, note TEXT)", []string{quoted}
			}
			var out bytes.Buffer
			if err := s.Run(ctx, ddl, "json", &out); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := s.Run(ctx, "DROP TABLE "+quoted, "json", &out); err != nil {
					t.Errorf("cleanup: %v", err)
				}
			}()
			for _, table := range lookups {
				out.Reset()
				if err := s.Describe(ctx, table, "json", &out); err != nil {
					t.Fatalf("%s: %v", table, err)
				}
				rows := metadataRows(t, &out)
				if driver == "clickhouse" && (len(rows) < 2 || rows[1]["nullable"] != float64(1)) {
					t.Fatalf("nested Nullable: %#v", rows)
				}
			}
		})
	}
}

func TestMySQLTruncatedPagerDoesNotKillConnection(t *testing.T) {
	dsn := os.Getenv("DBH_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set DBH_TEST_MYSQL_DSN to run")
	}
	ctx := context.Background()
	s, err := openSession(ctx, Profile{Name: "mysql-pager", Driver: "mysql", DSN: dsn}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	s.Timeout = 300 * time.Millisecond
	s.MaxRows = 2
	var out, notice bytes.Buffer
	s.Notice = &notice
	s.Pager = func(pagerRequest) (bool, error) {
		time.Sleep(600 * time.Millisecond)
		return true, nil
	}

	err = s.Execute(ctx, "SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4 UNION ALL SELECT 5", "table", &out)
	if err != nil {
		t.Fatalf("first truncated query failed: %v", err)
	}
	if !strings.Contains(notice.String(), "Result truncated after 2 rows") {
		t.Fatalf("expected truncation notice, got %q", notice.String())
	}

	out.Reset()
	notice.Reset()
	s.Pager = nil
	if err := s.Execute(ctx, "SELECT 1", "table", &out); err != nil {
		t.Fatalf("follow-up query after slow pager failed: %v", err)
	}
	if !strings.Contains(out.String(), "(1 rows)") {
		t.Fatalf("expected follow-up query output, got %q", out.String())
	}
}
