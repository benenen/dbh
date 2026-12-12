package dbh

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/benenen/dbh/internal/database"
)

func TestCompletionRanking(t *testing.T) {
	words := []string{"apple", "platform", "PLan", "sample", "用户名称", "名称"}
	for _, tt := range []struct {
		text string
		want []string
	}{
		{"pl", []string{"platform", "PLan", "apple", "sample"}},
		{"PL", []string{"platform", "PLan", "apple", "sample"}},
		{"名称", []string{"名称", "用户名称"}},
		{"", words},
		{"missing", []string{}},
	} {
		t.Run(tt.text, func(t *testing.T) {
			before := append([]string(nil), words...)
			if got := matching(words, tt.text); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
			if !reflect.DeepEqual(words, before) {
				t.Fatal("ranking mutated the schema")
			}
		})
	}
}

func TestCompletionCommandArgumentsAndCursor(t *testing.T) {
	c := &completer{words: []string{"SELECT", "table_column", "名称"}, tables: []string{"users"}}
	for _, tt := range []struct {
		input  string
		pos    int
		prefix string
		want   []string
	}{
		{`\format `, 8, "", []string{"table", "csv", "json", "tsv"}},
		{`\format T`, 9, "T", []string{"table", "tsv"}},
		{`\format SV`, 10, "SV", []string{"csv", "tsv"}},
		{"SELECT 1\n  \\format\tj", 20, "j", []string{"json"}},
		{`\format csv SELECT`, 17, "", nil},
		{`\describe users SE`, 17, "", nil},
		{`\ddl `, 5, "", []string{"users"}},
		{`\ddl us`, 7, "us", []string{"users"}},
		{`\help SE`, 8, "", nil},
		{"SELECT 名", 8, "名", []string{"名称"}},
		{"SELECT na", 2, "SE", []string{"SELECT"}},
		{"SELECT", -1, "", nil},
		{"SELECT", 7, "", nil},
		{"", 0, "", nil},
	} {
		t.Run(tt.input, func(t *testing.T) {
			got, prefix := c.candidates([]rune(tt.input), tt.pos)
			if !reflect.DeepEqual(got, tt.want) || prefix != tt.prefix {
				t.Fatalf("got %q / %q, want %q / %q", got, prefix, tt.want, tt.prefix)
			}
		})
	}
}

func TestCompletionLexicalContext(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres", "mysql", "clickhouse", "mssql", "oracle", "trino", "dm"} {
		for _, tt := range []struct {
			input string
			want  bool
		}{
			{"sel", true}, {"SELECT 1; sel", true}, {"SELECT '--' AS sel", true},
			{"-- sel", false}, {"SELECT 1; -- sel", false}, {"-- sel\nsel", true},
			{"SELECT 'sel", false}, {"SELECT 'it''s sel", false},
			{"SELECT /* sel", false}, {"SELECT /* sel */ sel", true},
			{"SELECT \"sel", false}, {"SELECT `sel", false},
			{`\format j`, true},
		} {
			t.Run(driver+"/"+tt.input, func(t *testing.T) {
				if got := completionAllowed(tt.input, driver); got != tt.want {
					t.Fatalf("got %v, want %v", got, tt.want)
				}
			})
		}
	}
	for _, tt := range []struct {
		driver, input string
		want          bool
	}{
		{"mysql", "SELECT 1 # sel", false}, {"mysql", "# sel\nsel", true},
		{"mysql", "SELECT 1--sel", true}, {"postgres", "SELECT 1--sel", false},
		{"postgres", "SELECT $$ sel", false}, {"postgres", "SELECT $tag$ sel", false},
		{"postgres", "SELECT $$x$$ AS sel", true},
		{"postgres", "/* outer /* inner */ sel", false},
		{"sqlite", "SELECT [sel", false},
		{"redis", "GET sel", true}, {"redis", "GET 'sel", false},
		{"redis", "GET #sel", true}, {"mongo", `{"find":"sel`, true}, {"elasticsearch", `GET /_cat/sel`, true}, {"milvus", `POST collections/sel`, true}, {"qdrant", `GET /collections/sel`, true},
		{"etcd", "GET sel", true}, {"bbolt", "BUCKETS sel", true}, {"openobserve", "SELECT sel", true},
		{"mssql", "SELECT [sel", false},
		{"missing", "sel", false},
	} {
		t.Run(tt.driver+"/"+tt.input, func(t *testing.T) {
			if got := completionAllowed(tt.input, tt.driver); got != tt.want {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func FuzzCompletionCandidates(f *testing.F) {
	for _, input := range []string{"SELECT 名", `\format j`, "-- sel", "", "SELECT 'x"} {
		f.Add(input, 2)
	}
	c := &completer{words: []string{"SELECT", "名称"}}
	f.Fuzz(func(t *testing.T, input string, pos int) {
		line := []rune(input)
		_, prefix := c.candidates(line, pos)
		if (pos < 0 || pos > len(line)) && prefix != "" {
			t.Fatal("invalid cursor returned a prefix")
		}
		for _, driver := range []string{"sqlite", "postgres", "mysql", "clickhouse", "redis", "mongo", "mssql", "oracle", "trino", "dm", "elasticsearch", "milvus", "qdrant", "neo4j", "influxdb", "tdengine", "cassandra", "etcd", "bbolt", "openobserve"} {
			completionAllowed(input, driver)
		}
	})
}

func BenchmarkCompletionMatching(b *testing.B) {
	words := make([]string, 10000)
	for i := range words {
		words[i] = "customer_order_history"
	}
	b.ReportAllocs()
	for b.Loop() {
		matching(words, "order")
	}
}

func TestSQLCompletionContext(t *testing.T) {
	c := &completer{words: []string{"SELECT", "UPDATE", "users", "name"}, tables: []string{"orders", "users"}, columns: map[string][]string{"users": {"id", "name"}, "orders": {"order_id"}}}
	for _, tt := range []struct {
		sql  string
		pos  int
		want []string
	}{
		{"SELECT * FROM ", -1, []string{"orders", "users"}},
		{"SELECT * FROM us", -1, []string{"users"}},
		{"SELECT * FROM users u JOIN ", -1, []string{"orders", "users"}},
		{"SELECT * FROM users, ", -1, []string{"orders", "users"}},
		{"SELECT u. FROM users AS u", 9, []string{"u.id", "u.name"}},
		{"SELECT u.na FROM users u", 11, []string{"u.name"}},
		{"SELECT * FROM users u JOIN orders o ON o.", -1, []string{"o.order_id"}},
		{"SELECT 'FROM orders o' AS text FROM users u WHERE o.", -1, []string{}},
		{"SELECT * FROM users u /* JOIN orders o */ WHERE u.", -1, []string{"u.id", "u.name"}},
		{"SELECT * FROM users WHERE id IN (SELECT o. FROM orders o)", len("SELECT * FROM users WHERE id IN (SELECT o."), []string{"o.order_id"}},
	} {
		pos := tt.pos
		if pos < 0 {
			pos = len([]rune(tt.sql))
		}
		got, _ := c.candidates([]rune(tt.sql), pos)
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%q at %d: %q, want %q", tt.sql, pos, got, tt.want)
		}
	}
}

func TestCompletionQuotesSpecialIdentifiers(t *testing.T) {
	c := &completer{tables: []string{"order items", "order"}}
	got, _ := c.candidates([]rune("SELECT * FROM ord"), len("SELECT * FROM ord"))
	if !reflect.DeepEqual(got, []string{`"order items"`, `"order"`}) {
		t.Fatalf("unsafe identifiers: %q", got)
	}
}

func TestCompletionPathsAndSnippets(t *testing.T) {
	httpCompleter := &completer{
		words:  []string{"GET", "POST", "/collections", "points/scroll", "_cat/indices"},
		syntax: database.Syntax{HTTPCommands: true},
	}
	if got, prefix := httpCompleter.candidates([]rune("GET /col"), len("GET /col")); !reflect.DeepEqual(got, []string{"/collections"}) || prefix != "/col" {
		t.Fatalf("http path completion: got=%v prefix=%q", got, prefix)
	}
	if got, prefix := httpCompleter.candidates([]rune("POST points/"), len("POST points/")); !reflect.DeepEqual(got, []string{"points/scroll"}) || prefix != "points/" {
		t.Fatalf("http subpath completion: got=%v prefix=%q", got, prefix)
	}

	lineCompleter := &completer{
		words:    []string{"GET", "PUT", "/app/name"},
		snippets: []string{"daily_report", "user_by_id"},
		syntax:   database.Syntax{LineCommands: true},
	}
	if got, prefix := lineCompleter.candidates([]rune("GET /app/"), len("GET /app/")); !reflect.DeepEqual(got, []string{"/app/name"}) || prefix != "/app/" {
		t.Fatalf("line path completion: got=%v prefix=%q", got, prefix)
	}
	if got, prefix := lineCompleter.candidates([]rune(`\run user`), len(`\run user`)); !reflect.DeepEqual(got, []string{"user_by_id"}) || prefix != "user" {
		t.Fatalf("snippet completion: got=%v prefix=%q", got, prefix)
	}
	if got, prefix := lineCompleter.candidates([]rune(`\limit 5`), len(`\limit 5`)); !reflect.DeepEqual(got, []string{"500", "5000"}) || prefix != "5" {
		t.Fatalf("limit completion: got=%v prefix=%q", got, prefix)
	}
}

func TestMatchFilterAndListFiltering(t *testing.T) {
	items := []string{
		"resource_asset_current",
		"resource_asset_history",
		"users",
		"dbo.order[1]",
		"用户表",
	}
	if got := filterList(items, ""); !reflect.DeepEqual(got, items) {
		t.Fatalf("empty filter = %v, want %v", got, items)
	}
	if got := filterList(items, "ASSET"); !reflect.DeepEqual(got, []string{"resource_asset_current", "resource_asset_history"}) {
		t.Fatalf("substring filter = %v", got)
	}
	if got := filterList(items, "resource_*_current"); !reflect.DeepEqual(got, []string{"resource_asset_current"}) {
		t.Fatalf("wildcard * filter = %v", got)
	}
	if got := filterList(items, "user?"); !reflect.DeepEqual(got, []string{"users"}) {
		t.Fatalf("wildcard ? filter = %v", got)
	}
	if !matchFilter("dbo.order[1]", "*order[1]") {
		t.Fatal("expected wildcard match with brackets and dots")
	}
	if !matchFilter("SELECT *\nFROM users;", "*from*users*") {
		t.Fatal("expected wildcard match across newlines")
	}
	if !matchFilter("用户表", "用户") {
		t.Fatal("expected Unicode substring match")
	}

	c := completer{
		databases: []string{"analytics", "app_db"},
		tables:    []string{"resource_asset_current", "users"},
	}
	if got, prefix := c.candidates([]rune(`\tables res`), len(`\tables res`)); prefix != "res" || !reflect.DeepEqual(got, []string{"resource_asset_current"}) {
		t.Fatalf("\\tables candidates = (%v, %q)", got, prefix)
	}
	if got, prefix := c.candidates([]rune(`\database app`), len(`\database app`)); prefix != "app" || !reflect.DeepEqual(got, []string{"app_db"}) {
		t.Fatalf("\\database candidates = (%v, %q)", got, prefix)
	}
}

func TestOrderByCompletionContext(t *testing.T) {
	c := &completer{
		words:   []string{"SELECT", "FROM", "WHERE", "ORDER", "BY", "ASC", "DESC", "NULLS", "LIMIT", "OFFSET", "users", "id", "name", "created_at"},
		tables:  []string{"users", "orders"},
		columns: map[string][]string{"users": {"id", "name", "created_at"}, "orders": {"order_id", "user_id"}},
	}

	for _, tt := range []struct {
		sql    string
		pos    int
		want   []string
		prefix string
	}{
		// Single ORDER BY
		{"SELECT * FROM users ORDER BY id ", -1, []string{"ASC", "DESC"}, ""},
		{"SELECT * FROM users order by id a", -1, []string{"ASC"}, "a"},
		{"SELECT * FROM users ORDER BY id d", -1, []string{"DESC"}, "d"},
		{"SELECT * FROM users ORDER BY id de", -1, []string{"DESC"}, "de"},
		{"SELECT * FROM users u ORDER BY u.id ", -1, []string{"ASC", "DESC"}, ""},
		{`SELECT * FROM users ORDER BY "order items" `, -1, []string{"ASC", "DESC"}, ""},
		{`SELECT * FROM users ORDER BY "desc" `, -1, []string{"ASC", "DESC"}, ""},
		{"SELECT * FROM users ORDER BY 1 ", -1, []string{"ASC", "DESC"}, ""},
		{"SELECT * FROM users ORDER BY LOWER(name) ", -1, []string{"ASC", "DESC"}, ""},
		{"SELECT * FROM users ORDER BY CASE WHEN a THEN 1 ELSE 2 END ", -1, []string{"ASC", "DESC"}, ""},
		{"SELECT * FROM users ORDER BY a IS NOT NULL ", -1, []string{"ASC", "DESC"}, ""},
		{"SELECT * FROM users ORDER BY a COLLATE NOCASE ", -1, []string{"ASC", "DESC"}, ""},
		{"SELECT * FROM users ORDER BY first ", -1, []string{"ASC", "DESC"}, ""},

		// Composite ORDER BY
		{"SELECT * FROM users ORDER BY id, name ", -1, []string{"ASC", "DESC"}, ""},
		{"SELECT * FROM users ORDER BY id ASC, name ", -1, []string{"ASC", "DESC"}, ""},
		{"SELECT * FROM users ORDER BY id DESC, name ", -1, []string{"ASC", "DESC"}, ""},
		{"SELECT * FROM users ORDER BY id ASC, name d", -1, []string{"DESC"}, "d"},
		{"SELECT * FROM users ORDER BY id DESC, name a", -1, []string{"ASC"}, "a"},
		{"SELECT * FROM users ORDER BY id, name DESC, created_at ", -1, []string{"ASC", "DESC"}, ""},
		{"SELECT * FROM users ORDER BY id,name ", -1, []string{"ASC", "DESC"}, ""},
		{"SELECT * FROM users ORDER BY COALESCE(a, b), c ", -1, []string{"ASC", "DESC"}, ""},
		{"SELECT * FROM users u ORDER BY u.id DESC, u.name ", -1, []string{"ASC", "DESC"}, ""},
		{"SELECT * FROM users u ORDER BY u.id DESC, u.", -1, []string{"u.id", "u.name", "u.created_at"}, "u."},
		{"SELECT * FROM users ORDER BY a DESC NULLS LAST, b ", -1, []string{"ASC", "DESC"}, ""},
		{"SELECT * FROM users ORDER BY id , name DESC", len("SELECT * FROM users ORDER BY id "), []string{"ASC", "DESC"}, ""},
		{"SELECT * FROM users u\nORDER BY u.id DESC,\n  u.name ", -1, []string{"ASC", "DESC"}, ""},

		// NULLS FIRST / LAST
		{"SELECT * FROM users ORDER BY id NULLS ", -1, []string{"FIRST", "LAST"}, ""},
		{"SELECT * FROM users ORDER BY id DESC NULLS ", -1, []string{"FIRST", "LAST"}, ""},
		{"SELECT * FROM users ORDER BY id DESC NULLS l", -1, []string{"LAST"}, "l"},
		{"SELECT * FROM users ORDER BY id DESC NULLS LAST ", -1, nil, ""},

		// Window functions and subqueries
		{"SELECT ROW_NUMBER() OVER (PARTITION BY dept ORDER BY salary ", -1, []string{"ASC", "DESC"}, ""},
		{"SELECT ROW_NUMBER() OVER (ORDER BY dept ASC, salary ", -1, []string{"ASC", "DESC"}, ""},
		{"SELECT * FROM users WHERE id IN (SELECT user_id FROM orders ORDER BY created_at ", -1, []string{"ASC", "DESC"}, ""},

		// Negative / boundary cases
		{"SELECT * FROM users ORDER BY ", -1, nil, ""},
		{"SELECT * FROM users ORDER BY id, ", -1, nil, ""},
		{"SELECT * FROM users ORDER BY id DESC, ", -1, nil, ""},
		{"SELECT * FROM users ORDER BY id ASC ", -1, nil, ""},
		{"SELECT * FROM users ORDER BY id DESC ", -1, nil, ""},
		{"SELECT * FROM users ORDER BY id, name DESC ", -1, nil, ""},
		{"SELECT * FROM users ORDER BY LOWER(name)", -1, nil, ""},
		{`SELECT * FROM users ORDER BY "name"`, -1, nil, ""},
		{"SELECT * FROM users ORDER BY id + ", -1, nil, ""},
		{"SELECT * FROM users ORDER BY id IS ", -1, []string{"NULL", "NOT", "TRUE", "FALSE"}, ""},
		{"SELECT * FROM users ORDER BY id IS NOT ", -1, []string{"NULL", "TRUE", "FALSE"}, ""},
		{"SELECT * FROM users ORDER BY id COLLATE ", -1, nil, ""},
		{"SELECT * FROM users ORDER BY CASE WHEN id ", -1, nil, ""},
		{"SELECT * FROM users ORDER BY COALESCE(a, b ", -1, nil, ""},
		{"SELECT * FROM users ORDER BY (id ", -1, nil, ""},
		{"SELECT * FROM users GROUP BY id ", -1, nil, ""},
		{"SELECT * FROM users GROUP BY a, b ", -1, nil, ""},
		{"SELECT * FROM users ORDER BY id LIMIT 10 ", -1, nil, ""},
		{"SELECT * FROM users ORDER BY id OFFSET 5 ", -1, nil, ""},
		{"SELECT * FROM users ORDER BY id; SELECT name ", -1, nil, ""},
		{"SELECT * FROM (SELECT * FROM users ORDER BY id) t ", -1, nil, ""},
		{"SELECT (SELECT * FROM a ORDER BY x), (SELECT y ", -1, nil, ""},
		{"SELECT 'ORDER BY id' AS x ", -1, nil, ""},
		{"SELECT * FROM users /* ORDER BY id */ WHERE a ", -1, nil, ""},
	} {
		pos := tt.pos
		if pos < 0 {
			pos = len([]rune(tt.sql))
		}
		got, prefix := c.candidates([]rune(tt.sql), pos)
		if !reflect.DeepEqual(got, tt.want) || prefix != tt.prefix {
			t.Errorf("%q at %d: got (%q, %q), want (%q, %q)", tt.sql, pos, got, prefix, tt.want, tt.prefix)
		}
	}

	// Fallthrough to following SQL clauses when prefix doesn't match ASC/DESC.
	for _, tt := range []struct {
		sql  string
		want string
	}{
		{"SELECT * FROM users ORDER BY id l", "LIMIT"},
		{"SELECT * FROM users ORDER BY id ASC, name off", "OFFSET"},
		{"SELECT * FROM users ORDER BY id DESC nu", "NULLS"},
	} {
		got, _ := c.candidates([]rune(tt.sql), len([]rune(tt.sql)))
		found := false
		for _, w := range got {
			if w == tt.want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%q: expected %q in fallthrough candidates %q", tt.sql, tt.want, got)
		}
	}
}

func TestCompletionErgonomicsAndContext(t *testing.T) {
	c := &completer{
		words:    []string{"SELECT", "FROM", "WHERE", "UPDATE", "SET", "ORDER", "BY", "JOIN", "CREATE", "NATURAL", "users", "orders", "alpha_col", "name", "user_email", "order_total"},
		tables:   []string{"users", "orders"},
		snippets: []string{"find_user"},
		snippetVars: map[string][]string{
			"find_user": {"min_id", "status"},
		},
		columns: map[string][]string{
			"users":  {"user_email", "id", "name"},
			"orders": {"order_total", "user_id"},
		},
	}

	// Column/expression position prioritizes schema columns ahead of keywords (e.g. name before NATURAL).
	got, _ := c.candidates([]rune("SELECT na"), len("SELECT na"))
	if len(got) == 0 || got[0] != "name" {
		t.Fatalf("expected column name ahead of NATURAL at SELECT na, got %q", got)
	}
	got, _ = c.candidates([]rune("sel"), len("sel"))
	if len(got) == 0 || got[0] != "SELECT" {
		t.Fatalf("expected SELECT first at statement start, got %q", got)
	}

	// Scoped column priority without aliases.
	got, prefix := c.candidates([]rune("SELECT * FROM users WHERE user"), len("SELECT * FROM users WHERE user"))
	if prefix != "user" || len(got) < 2 || got[0] != "user_email" {
		t.Fatalf("expected scoped column user_email first, got (%q, %q)", got, prefix)
	}
	got, _ = c.candidates([]rune("UPDATE orders SET o"), len("UPDATE orders SET o"))
	if len(got) == 0 || got[0] != "order_total" {
		t.Fatalf("expected UPDATE scoped column order_total first, got %q", got)
	}
	// Multi-table JOIN scopes both tables' columns ahead of unrelated globals.
	got, _ = c.candidates([]rune("SELECT * FROM users JOIN orders ON u"), len("SELECT * FROM users JOIN orders ON u"))
	if len(got) < 2 || got[0] != "user_email" || got[1] != "user_id" {
		t.Fatalf("expected joined table columns first, got %q", got)
	}
	// Cursor before FROM still sees trailing FROM table columns.
	got, _ = c.candidates([]rune("SELECT user FROM users"), len("SELECT user"))
	if len(got) == 0 || got[0] != "user_email" {
		t.Fatalf("expected forward FROM table column priority, got %q", got)
	}

	// Expanded tableContext and clause continuations.
	for _, tt := range []struct {
		sql    string
		want   []string
		prefix string
	}{
		{"UPDATE ", []string{"users", "orders"}, ""},
		{"INSERT INTO or", []string{"orders"}, "or"},
		{"ALTER TABLE us", []string{"users"}, "us"},
		{"DROP TABLE IF EXISTS us", []string{"users"}, "us"},
		{"TRUNCATE us", []string{"users"}, "us"},
		{"DESC ", []string{"users", "orders"}, ""},
		{"ALTER TABLE ", []string{"users", "orders"}, ""},
		{"CREATE TABLE ", nil, ""},
		{"SELECT * FROM users GROUP ", []string{"BY"}, ""},
		{"SELECT * FROM users ORDER ", []string{"BY"}, ""},
		{"SELECT * FROM users LEFT ", []string{"JOIN", "OUTER"}, ""},
		{"SELECT * FROM users LEFT OUTER ", []string{"JOIN"}, ""},
		{"SELECT * FROM users CROSS ", []string{"JOIN"}, ""},
		{"SELECT * FROM users WHERE id IS ", []string{"NULL", "NOT", "TRUE", "FALSE"}, ""},
		{"SELECT * FROM users WHERE id IS NOT ", []string{"NULL", "TRUE", "FALSE"}, ""},
		{`\explain `, []string{"analyze"}, ""},
		{`\explain SELECT * FROM us`, []string{"users"}, "us"},
		{`\explain analyze UPDATE or`, []string{"orders"}, "or"},
		{`\run find_user `, []string{"min_id=", "status="}, ""},
		{`\run find_user min_id=1 `, []string{"status="}, ""},
		{`\run find_user min_id=1 st`, []string{"status="}, "st"},
		{`\snippet run find_user `, []string{"min_id=", "status="}, ""},
	} {
		g, p := c.candidates([]rune(tt.sql), len([]rune(tt.sql)))
		if !reflect.DeepEqual(g, tt.want) || p != tt.prefix {
			t.Errorf("%q: got (%q, %q), want (%q, %q)", tt.sql, g, p, tt.want, tt.prefix)
		}
	}

	// File path completion for \i / \o.
	tmp := t.TempDir()
	if err := os.Mkdir(filepath.Join(tmp, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "seed.sql"), []byte("SELECT 1;"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, ".hidden"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := `\i ` + tmp + string(os.PathSeparator)
	got, prefix = c.candidates([]rune(cmd), len([]rune(cmd)))
	wantPaths := []string{
		filepath.Join(tmp, "seed.sql"),
		filepath.Join(tmp, "subdir") + string(os.PathSeparator),
	}
	if !reflect.DeepEqual(got, wantPaths) || prefix != tmp+string(os.PathSeparator) {
		t.Fatalf("path completion got (%q, %q), want (%q, %q)", got, prefix, wantPaths, tmp+string(os.PathSeparator))
	}

	// DDL detection and command typo suggestion.
	for _, ddl := range []string{"CREATE TABLE t(id INT)", "  /* c */ alter table t add x int", "DROP VIEW v"} {
		if !isDDLStatement(ddl, database.Syntax{}) {
			t.Fatalf("expected DDL for %q", ddl)
		}
	}
	for _, nonDDL := range []string{"SELECT * FROM t", "INSERT INTO t VALUES (1)", "BEGIN"} {
		if isDDLStatement(nonDDL, database.Syntax{}) {
			t.Fatalf("did not expect DDL for %q", nonDDL)
		}
	}
	for _, tt := range []struct {
		in   string
		want string
	}{
		{`\desc`, `\describe`},
		{`\tab`, `\tables`},
		{`\formt`, `\format`},
		{`\limti`, `\limit`},
		{`\zzzzzzz`, ""},
	} {
		if got := suggestShellCommand(tt.in); got != tt.want {
			t.Errorf("suggestShellCommand(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestOrderByPrefixProperty(t *testing.T) {
	c := &completer{}
	for _, expr := range []string{"id", "u.id", "lower(name)", "coalesce(a,b)", `"desc"`, "42"} {
		for _, prior := range []string{"", "a DESC, ", "a ASC NULLS FIRST, b, "} {
			for _, pair := range [][]string{{"ASC", "DESC"}, {"FIRST", "LAST"}} {
				base := "SELECT * FROM users u ORDER BY " + prior + expr + " "
				if pair[0] == "FIRST" {
					base += "DESC NULLS "
				}
				for _, word := range pair {
					for i := 0; i < len(word); i++ {
						prefix := strings.ToLower(word[:i])
						input := []rune(base + prefix)
						got, p := c.candidates(input, len(input))
						want := []string{word}
						if i == 0 {
							want = pair
						}
						if p != prefix || !reflect.DeepEqual(got, want) {
							t.Fatalf("%q: got %q %q, want %q %q", string(input), got, p, want, prefix)
						}
					}
				}
			}
		}
	}
}
