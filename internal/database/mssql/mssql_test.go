package mssql

import (
	"context"
	"testing"
)

func TestSyntaxAndSplit(t *testing.T) {
	d := Driver{}
	if !d.Syntax().BracketIdentifiers {
		t.Fatal("expected BracketIdentifiers to be true")
	}
	schema, name := splitTable("[dbo].[user_orders]")
	if schema != "dbo" || name != "user_orders" {
		t.Fatalf("splitTable = (%q, %q)", schema, name)
	}
	schema, name = splitTable("users")
	if schema != "" || name != "users" {
		t.Fatalf("splitTable = (%q, %q)", schema, name)
	}
}

func TestOpenInvalidDSN(t *testing.T) {
	if _, err := (Driver{}).Open(context.Background(), "://bad", nil); err == nil {
		t.Fatal("expected error for invalid DSN")
	}
}

func TestParseConfigOverridesDatabase(t *testing.T) {
	cases := []struct {
		name string
		dsn  string
	}{
		{"url", "sqlserver://sa:secret@localhost:1433?database=master"},
		{"ado", "server=localhost;user id=sa;password=secret;database=master"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, name := range []string{"dbh_test", "另一个库", "name with spaces", "a;b", ""} {
				cfg, err := parseConfig(tc.dsn, name)
				if err != nil {
					t.Fatalf("parseConfig: %v", err)
				}
				want := name
				if want == "" {
					want = "master"
				}
				if cfg.Database != want {
					t.Fatalf("Database = %q, want %q", cfg.Database, want)
				}
			}
		})
	}
}

func TestSwitchDatabaseRejectsEmptyName(t *testing.T) {
	if _, err := (Driver{}).SwitchDatabase(context.Background(), nil, "sqlserver://sa:secret@localhost:1433", "   ", nil); err == nil {
		t.Fatal("expected error for empty database name")
	}
}
