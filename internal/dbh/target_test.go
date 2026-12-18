package dbh

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestInferDriver(t *testing.T) {
	tests := []struct {
		target  string
		driver  string
		normDSN string
		wantOK  bool
		wantErr string
	}{
		{"postgres://user:pass@localhost:5432/app", "postgres", "postgres://user:pass@localhost:5432/app", true, ""},
		{"postgresql://localhost/app", "postgres", "postgresql://localhost/app", true, ""},
		{"cockroachdb://root@localhost:26257/defaultdb?sslmode=disable", "postgres", "postgres://root@localhost:26257/defaultdb?sslmode=disable", true, ""},
		{"timescaledb://ts:pass@localhost:5432/metrics", "postgres", "postgres://ts:pass@localhost:5432/metrics", true, ""},
		{"yugabytedb://yugabyte@localhost:5433/yugabyte", "postgres", "postgres://yugabyte@localhost:5433/yugabyte", true, ""},
		{"neon://user:pass@ep-cool.us-east-2.aws.neon.tech/neondb", "postgres", "postgres://user:pass@ep-cool.us-east-2.aws.neon.tech/neondb", true, ""},
		{"mysql://user:p%40ss@db.local:3307/app?parseTime=true", "mysql", "user:p@ss@tcp(db.local:3307)/app?parseTime=true", true, ""},
		{"mariadb://user:pass@db.local:3306/app", "mysql", "user:pass@tcp(db.local:3306)/app", true, ""},
		{"tidb://root@127.0.0.1:4000/test", "mysql", "root@tcp(127.0.0.1:4000)/test", true, ""},
		{"doris://root@127.0.0.1:9030/demo", "mysql", "root@tcp(127.0.0.1:9030)/demo", true, ""},
		{"mysql://root@localhost/app", "mysql", "root@tcp(localhost:3306)/app", true, ""},
		{"mysql://[::1]/app", "mysql", "tcp([::1]:3306)/app", true, ""},
		{"root:pass@tcp(127.0.0.1:3306)/app", "mysql", "root:pass@tcp(127.0.0.1:3306)/app", true, ""},
		{"sqlite:///tmp/demo.db", "sqlite", "/tmp/demo.db", true, ""},
		{"sqlite3://./demo.db", "sqlite", "./demo.db", true, ""},
		{"sqlite://:memory:", "sqlite", ":memory:", true, ""},
		{"libsql://demo-org.turso.io?authToken=tok", "sqlite", "libsql://demo-org.turso.io?authToken=tok", true, ""},
		{"libsql+http://127.0.0.1:8080", "sqlite", "libsql+http://127.0.0.1:8080", true, ""},
		{":memory:", "sqlite", ":memory:", true, ""},
		{"file:test.db?mode=ro", "sqlite", "file:test.db?mode=ro", true, ""},
		{"./data/app.db", "sqlite", "./data/app.db", true, ""},
		{"app.sqlite3", "sqlite", "app.sqlite3", true, ""},
		{"./state.bbolt", "bbolt", "bbolt://./state.bbolt", true, ""},
		{"bbolt:///tmp/state.db", "bbolt", "bbolt:///tmp/state.db", true, ""},
		{"sqlserver://sa:pass@localhost:1433?database=app", "mssql", "sqlserver://sa:pass@localhost:1433?database=app", true, ""},
		{"mssql://sa:pass@localhost:1433?database=app", "mssql", "sqlserver://sa:pass@localhost:1433?database=app", true, ""},
		{"oracle://user:pass@localhost:1521/ORCLPDB1", "oracle", "oracle://user:pass@localhost:1521/ORCLPDB1", true, ""},
		{"trino://user@localhost:8080?catalog=memory", "trino", "trino://user@localhost:8080?catalog=memory", true, ""},
		{"presto://user@localhost:8080?catalog=memory", "trino", "trino://user@localhost:8080?catalog=memory", true, ""},
		{"dm://SYSDBA:pass@localhost:5236", "dm", "dm://SYSDBA:pass@localhost:5236", true, ""},
		{"mongodb://localhost:27017/app", "mongo", "mongodb://localhost:27017/app", true, ""},
		{"mongodb+srv://cluster.example.com/app", "mongo", "mongodb+srv://cluster.example.com/app", true, ""},
		{"clickhouse://localhost:9000/default", "clickhouse", "clickhouse://localhost:9000/default", true, ""},
		{"redis://localhost:6379/0", "redis", "redis://localhost:6379/0", true, ""},
		{"rediss+cluster://localhost:6379", "redis", "rediss+cluster://localhost:6379", true, ""},
		{"valkey://localhost:6379/0", "redis", "redis://localhost:6379/0", true, ""},
		{"valkeys://localhost:6379/0", "redis", "rediss://localhost:6379/0", true, ""},
		{"valkey+cluster://10.0.0.1:6379,10.0.0.2:6379", "redis", "redis+cluster://10.0.0.1:6379,10.0.0.2:6379", true, ""},
		{"valkeys+cluster://10.0.0.1:6379", "redis", "rediss+cluster://10.0.0.1:6379", true, ""},
		{"valkey+sentinel://10.0.0.1:26379?master_name=m", "redis", "redis+sentinel://10.0.0.1:26379?master_name=m", true, ""},
		{"valkeys+sentinel://10.0.0.1:26379?master_name=m", "redis", "rediss+sentinel://10.0.0.1:26379?master_name=m", true, ""},
		{"dragonfly://localhost:6379", "redis", "redis://localhost:6379", true, ""},
		{"elasticsearch://localhost:9200", "elasticsearch", "http://localhost:9200", true, ""},
		{"opensearch://admin:pass@localhost:9200", "elasticsearch", "http://admin:pass@localhost:9200", true, ""},
		{"opensearch+https://admin:pass@localhost:9200?insecure=true", "elasticsearch", "https://admin:pass@localhost:9200?insecure=true", true, ""},
		{"cassandra://localhost:9042/app", "cassandra", "cassandra://localhost:9042/app", true, ""},
		{"scylla://localhost:9042/app", "cassandra", "cassandra://localhost:9042/app", true, ""},
		{"etcd://localhost:2379", "etcd", "etcd://localhost:2379", true, ""},
		{"openobserve://root@localhost:5080/default", "openobserve", "openobserve://root@localhost:5080/default", true, ""},
		{"http://localhost:9200", "", "", false, "ambiguous http(s):// URL"},
		{"https://localhost:6333", "", "", false, "ambiguous http(s):// URL"},
		{"unknown://localhost:1234", "", "", false, "unrecognized URL scheme"},
		{"saved-conn", "", "", false, ""},
	}
	for _, tc := range tests {
		t.Run(tc.target, func(t *testing.T) {
			driver, dsn, ok, err := inferDriver(tc.target)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if ok != tc.wantOK || driver != tc.driver || dsn != tc.normDSN {
				t.Fatalf("got (%q, %q, %v), want (%q, %q, %v)", driver, dsn, ok, tc.driver, tc.normDSN, tc.wantOK)
			}
		})
	}
}

func TestSQLiteURLWithoutPathExplainsMemoryOption(t *testing.T) {
	for _, scheme := range []string{"sqlite", "sqlite3", "SQLITE", "Sqlite3"} {
		for _, padding := range []string{"", " \n", "\u00a0"} {
			target := padding + scheme + "://" + padding
			_, _, matched, err := inferDriver(target)
			if matched || err == nil || !strings.Contains(err.Error(), ":memory: for in-memory") || strings.HasSuffix(err.Error(), ".") {
				t.Fatalf("empty target %q matched=%v, error=%v", target, matched, err)
			}
		}
	}
}

func TestAdhocDisplayNameRedactsCredentials(t *testing.T) {
	cases := []struct {
		driver string
		dsn    string
		secret string
	}{
		{"postgres", "postgres://alice:s3cr3t@db.internal:5432/app?sslmode=require", "s3cr3t"},
		{"mysql", "alice:s3cr3t@tcp(db.internal:3306)/app", "s3cr3t"},
		{"sqlite", "/tmp/my weird/demo.db", ""},
		{"sqlite", ":memory:", ""},
		{"sqlite", "libsql://demo-org.turso.io?authToken=s3cr3t", "s3cr3t"},
	}
	for _, tc := range cases {
		name := adhocDisplayName(tc.driver, tc.dsn)
		if !validName.MatchString(name) {
			t.Fatalf("display name %q does not match validName", name)
		}
		if tc.secret != "" && strings.Contains(name, tc.secret) {
			t.Fatalf("display name %q leaked secret %q", name, tc.secret)
		}
	}
	if got := adhocDisplayName("sqlite", "libsql://demo-org.turso.io?authToken=s3cr3t"); got != "sqlite-demo-org.turso.io" {
		t.Fatalf("adhocDisplayName(libsql) = %q, want sqlite-demo-org.turso.io", got)
	}
}

func TestResolveTargetSavedVsAdhoc(t *testing.T) {
	dir := t.TempDir()
	st := Store{Dir: dir, HistoryLimit: 100}
	savedDB := filepath.Join(dir, "saved.db")
	if err := st.Put(Profile{Name: "my.db", Driver: "sqlite", DSN: savedDB}, true); err != nil {
		t.Fatal(err)
	}

	// Saved profile wins even when name looks like a .db file.
	p, isAdhoc, err := resolveTarget(st, "my.db", adhocOptions{})
	if err != nil {
		t.Fatalf("resolveTarget saved: %v", err)
	}
	if isAdhoc || p.DSN != savedDB {
		t.Fatalf("expected saved profile, got isAdhoc=%v p=%+v", isAdhoc, p)
	}

	// Reject ad-hoc-only flags with saved profile.
	if _, _, err := resolveTarget(st, "my.db", adhocOptions{Driver: "sqlite"}); err == nil {
		t.Fatal("expected error when combining saved profile with --driver")
	}

	// Reject --dsn combined with positional NAME.
	if _, _, err := resolveTarget(st, "my.db", adhocOptions{DSN: ":memory:"}); err == nil {
		t.Fatal("expected error when combining --dsn with positional NAME")
	}

	// Ad-hoc exec via file path does not write connections.json or history files.
	adhocDB := filepath.Join(dir, "adhoc.db")
	cmd := NewCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--config-dir", dir, "exec", adhocDB, "CREATE TABLE t (id INT); INSERT INTO t VALUES (1); SELECT id FROM t;", "--format", "tsv"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("adhoc exec failed: %v\noutput: %s", err, out.String())
	}
	if !strings.Contains(out.String(), "id\n1\n") {
		t.Fatalf("unexpected exec output: %q", out.String())
	}

	// Check ad-hoc --dsn on metadata and check commands.
	for _, args := range [][]string{
		{"--config-dir", dir, "tables", "--dsn", adhocDB, "--format", "tsv"},
		{"--config-dir", dir, "describe", "--dsn", adhocDB, "t"},
		{"--config-dir", dir, "check", "--dsn", adhocDB},
	} {
		out.Reset()
		cmd = NewCommand()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("%v failed: %v\n%s", args, err, out.String())
		}
	}
}

func TestDriverAliasNormalization(t *testing.T) {
	dir := t.TempDir()
	st := Store{Dir: dir, HistoryLimit: 100}

	var out bytes.Buffer
	cmd := NewCommand()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--config-dir", dir, "new", "maria", "--driver", "mariadb", "--dsn", "mariadb://user:pass@localhost:3306/app"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("new with alias failed: %v\n%s", err, out.String())
	}

	p, err := st.Get("maria")
	if err != nil {
		t.Fatalf("st.Get: %v", err)
	}
	if p.Driver != "mysql" {
		t.Fatalf("stored driver = %q, want mysql", p.Driver)
	}

	out.Reset()
	cmd = NewCommand()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--config-dir", dir, "ls", "--driver", "mariadb", "--format", "tsv"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("ls with alias failed: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "maria\tmysql") {
		t.Fatalf("ls output = %q, want maria\\tmysql", out.String())
	}

	drv, norm, err := resolveAdhocDriver("opensearch://localhost:9200", "opensearch")
	if err != nil {
		t.Fatalf("resolveAdhocDriver: %v", err)
	}
	if drv != "elasticsearch" || norm != "http://localhost:9200" {
		t.Fatalf("resolveAdhocDriver = (%q, %q), want (elasticsearch, http://localhost:9200)", drv, norm)
	}
}
