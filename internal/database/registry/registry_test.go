package registry

import (
	"slices"
	"strings"
	"testing"
)

func TestCanonical(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"mysql", "mysql"},
		{"MariaDB", "mysql"},
		{"  TiDB  ", "mysql"},
		{"doris", "mysql"},
		{"starrocks", "mysql"},
		{"oceanbase", "mysql"},
		{"singlestore", "mysql"},
		{"postgresql", "postgres"},
		{"pg", "postgres"},
		{"cockroach", "postgres"},
		{"cockroachdb", "postgres"},
		{"timescaledb", "postgres"},
		{"yugabyte", "postgres"},
		{"yugabytedb", "postgres"},
		{"greenplum", "postgres"},
		{"citus", "postgres"},
		{"neon", "postgres"},
		{"questdb", "postgres"},
		{"valkey", "redis"},
		{"dragonfly", "redis"},
		{"keydb", "redis"},
		{"garnet", "redis"},
		{"es", "elasticsearch"},
		{"opensearch", "elasticsearch"},
		{"sqlite3", "sqlite"},
		{"libsql", "sqlite"},
		{"turso", "sqlite"},
		{"scylla", "cassandra"},
		{"scylladb", "cassandra"},
		{"presto", "trino"},
		{"sqlserver", "mssql"},
		{"mongodb", "mongo"},
		{"unknown", "unknown"},
	}
	for _, tc := range tests {
		if got := Canonical(tc.in); got != tc.want {
			t.Errorf("Canonical(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestLookupAliasesAndDriversStability(t *testing.T) {
	list := Drivers()
	if len(list) != 20 {
		t.Fatalf("len(Drivers()) = %d, want 20", len(list))
	}
	if slices.Contains(list, "mariadb") || slices.Contains(list, "opensearch") {
		t.Fatalf("Drivers() should only contain canonical names, got %v", list)
	}

	for _, name := range []string{"mariadb", "  CockroachDB ", "VALKEY", "opensearch", "turso", "presto", "scylladb", "sqlserver", "mongodb"} {
		drv, err := Lookup(name)
		if err != nil || drv == nil {
			t.Fatalf("Lookup(%q) = (%v, %v), want non-nil driver", name, drv, err)
		}
	}

	_, err := Lookup("nope-db")
	if err == nil || !strings.Contains(err.Error(), `unsupported driver "nope-db"`) {
		t.Fatalf("Lookup(unknown) err = %v", err)
	}
}
