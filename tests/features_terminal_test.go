//go:build e2e && (linux || darwin)

package e2e

import (
	"strings"
	"testing"
)

func TestTerminalContextCompletionAndQuotedMetadata(t *testing.T) {
	f := newFixture(t)
	f.sql(`CREATE TABLE "order items" (id INTEGER, special_column TEXT); CREATE INDEX "order lookup" ON "order items"(id); CREATE TABLE users(user_name TEXT); INSERT INTO "order items" VALUES (7,'batch');`, "--no-history")
	term := f.terminal("--no-history")
	contains(t, term.transcript, "demo/main>")
	// Type characters and inspect candidates before selecting anything with Tab.
	output := term.exchange("SELECT * FROM ", "users")
	excludes(t, output, "SELECT\r\n")
	term.exchange("\x03", "demo/main> ")
	term.exchange("SELECT * FROM users u JOIN ", "users")
	term.exchange("\x03", "demo/main> ")
	term.exchange("SELECT * FROM users u WHERE u.", "u.user_name")
	term.exchange("\x03", "demo/main> ")
	term.exchange("SELECT * FROM ord", `"order items"`)
	term.exchange("\t\r")
	term.exchange(";\r", `"special_column":"batch"`)
	term.exchange("\\describe \"order items\"\r", `"name":"special_column"`)
	term.exchange("\\indexes \"order items\"\r", `"name":"order lookup"`)
	output = term.exchange("INSERT INTO users VALUES ('hello');\r", "1 rows affected")
	contains(t, output, "Time:")
	term.exit("\\q\r")
}

func TestTerminalHistoryRetention(t *testing.T) {
	f := newFixture(t)
	term := f.terminal("--history-limit", "2")
	for _, sql := range []string{"SELECT 1 AS value;", "SELECT 2 AS value;", "SELECT 1 AS value;", "SELECT 3 AS value;"} {
		term.exchange(sql+"\r", "Time:")
	}
	output := term.exchange("\\history\r", "2  SELECT 3 AS value;")
	contains(t, output, "1  SELECT 1 AS value;")
	excludes(t, output, "SELECT 2 AS value;")
	term.exit("\\q\r")
	equal(t, f.history(), []string{"SELECT 1 AS value;", "SELECT 3 AS value;"})
}

func TestTerminalListCommandSearch(t *testing.T) {
	f := newFixture(t)
	f.sql(`CREATE TABLE resource_asset_current(id INTEGER); CREATE TABLE resource_asset_history(id INTEGER); CREATE TABLE users(id INTEGER);`, "--no-history")

	term := f.terminal()
	term.exchange("SELECT * FROM resource_asset_current;\r", "Time:")
	term.exchange("SELECT * FROM users;\r", "Time:")

	out := term.exchange("\\tables asset\r", "resource_asset_history")
	_, afterExec, _ := strings.Cut(out, "\x1b[?2004l")
	contains(t, afterExec, "resource_asset_current")
	contains(t, afterExec, "resource_asset_history")
	excludes(t, afterExec, "users")

	out = term.exchange("\\tables resource_*_current\r", "resource_asset_current\r\n")
	_, afterExec, _ = strings.Cut(out, "\x1b[?2004l")
	contains(t, afterExec, "resource_asset_current")
	excludes(t, afterExec, "resource_asset_history")

	term.exchange("\\tables a b\r", "Usage: \\tables [PATTERN]")

	hist := term.exchange("\\history users\r", "2  SELECT * FROM users;")
	_, afterExec, _ = strings.Cut(hist, "\x1b[?2004l")
	excludes(t, afterExec, "resource_asset_current")

	term.exit("\\q\r")
}

func TestTerminalOrderByCompletion(t *testing.T) {
	f := newFixture(t)
	f.sql(`CREATE TABLE users(id INTEGER, name TEXT); INSERT INTO users VALUES (1, 'B'), (1, 'A'), (2, 'C');`, "--no-history")

	term := f.terminal("--no-history")
	// Single ORDER BY column followed by a space offers ASC and DESC before Tab.
	term.exchange("SELECT name FROM users ORDER BY id")
	out := term.exchange(" ", "DESC")
	contains(t, out, "ASC")
	out = term.exchange("d", "DESC")
	contains(t, out, "DESC")
	term.exchange("\t")

	// Composite ORDER BY: after ", name ", ASC and DESC appear again before Tab.
	term.exchange(", name")
	out = term.exchange(" ", "DESC")
	contains(t, out, "ASC")
	term.exchange("a", "ASC")
	term.exchange("\t")
	out = term.exchange(";\r", `{"name":"C"}`)
	cIdx := strings.Index(out, `{"name":"C"}`)
	aIdx := strings.Index(out, `{"name":"A"}`)
	bIdx := strings.Index(out, `{"name":"B"}`)
	if cIdx < 0 || aIdx < 0 || bIdx < 0 || !(cIdx < aIdx && aIdx < bIdx) {
		t.Fatalf("expected id DESC, name ASC order (C, A, B), got %q", out)
	}

	// Trailing space right after a comma must not suggest ASC/DESC prematurely.
	term.exchange("SELECT name FROM users ORDER BY id DESC,")
	out = term.exchange(" ")
	excludes(t, out, "ASC")
	excludes(t, out, "DESC\r\n")
	term.exchange("\x03", "demo/main> ")

	// Non-direction prefix still falls through to following clauses like LIMIT.
	term.exchange("SELECT name FROM users ORDER BY id ")
	term.exchange("l", "LIMIT")
	term.exchange("\x03", "demo/main> ")

	term.exit("\\q\r")
}

func TestTerminalInteractiveUXImprovements(t *testing.T) {
	f := newFixture(t)
	f.sql(`CREATE TABLE users(id INTEGER PRIMARY KEY, user_email TEXT);
		CREATE TABLE docs(id INTEGER, payload TEXT);
		INSERT INTO users VALUES (1, 'a@example.com'), (2, 'b@example.com');
		INSERT INTO docs VALUES (10, '{"k":"val_ten"}'), (2, '{"k":"val_two"}');`, "--no-history")

	term := f.terminal("--no-history")

	// 1. Live completion for UPDATE, clause continuation, \explain, and scoped column priority.
	term.exchange("UPDATE ")
	contains(t, term.exchange("us", "users"), "users")
	term.exchange("\x03", "demo/main> ")

	term.exchange("SELECT * FROM users ORDER")
	contains(t, term.exchange(" ", "BY"), "BY")
	term.exchange("\x03", "demo/main> ")

	term.exchange("\\explain SELECT * FROM ")
	contains(t, term.exchange("us", "users"), "users")
	term.exchange("\x03", "demo/main> ")

	// 2. DDL auto-refresh makes new table/column available without \refresh.
	term.exchange("CREATE TABLE fresh_notes(note_body TEXT);\r", "Time:")
	term.exchange("SELECT * FROM ")
	contains(t, term.exchange("fresh", "fresh_notes"), "fresh_notes")
	term.exchange("\x03", "demo/main> ")
	term.exchange("SELECT * FROM fresh_notes WHERE ")
	contains(t, term.exchange("note_", "note_body"), "note_body")
	term.exchange("\x03", "demo/main> ")

	// 3. [TX] prompt badge, \format display without args, and unknown command suggestion.
	term.exchange("BEGIN;\r", "[TX]> ")
	term.exchange("ROLLBACK;\r", "demo/main> ")
	contains(t, term.exchange("\\format\r", "Format: json"), "Format: json")
	contains(t, term.exchange("\\desc\r", "Did you mean \\describe?"), "Did you mean \\describe?")

	// 4. Pager ? help overlay, O sort, and detail JSON pretty-print + c field copy.
	term.exchange("\\format table\r", "demo/main> ")
	term.exchange("\\pager on\r", "demo/main> ")
	term.exchange("SELECT id, payload FROM docs ORDER BY id DESC;\r", "dbh results (2 rows")
	contains(t, term.exchange("?", "dbh pager shortcuts"), "Quick-sort")
	term.exchange("\x1b", "dbh results (2 rows")
	contains(t, term.exchange("O", "sort:id ↑"), "sort:id")
	detail := term.exchange("\r", `"k": "val_two"`)
	contains(t, detail, "▸ id")
	term.exchange("\t")
	contains(t, term.exchange("c", "Copied payload"), "Copied payload")
	term.exchange("\x1b", "dbh results (2 rows")
	term.exchange("q", "demo/main> ")

	term.exit("\\q\r")
}
