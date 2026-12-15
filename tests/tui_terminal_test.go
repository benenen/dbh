//go:build e2e && (linux || darwin)

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/creack/pty"
)

func TestTerminalFuzzyHistoryPickerAndPrefill(t *testing.T) {
	f := newFixture(t)
	f.sql("CREATE TABLE items(id INTEGER PRIMARY KEY, label TEXT); INSERT INTO items VALUES (1, 'alpha'), (2, 'beta');", "--no-history")

	// Seed multi-line and single-line history via normal interactive session.
	term := f.terminal()
	term.exchange("SELECT label\x1b\rFROM items\x1b\rWHERE id = 1;\r", "alpha")
	term.exchange("SELECT id FROM items WHERE id = 2;\r", `{"id":2}`)
	term.exit("\\q\r")

	// Re-open, press Ctrl-R, filter for "WHERE id = 1", press Enter to prefill
	// into readline, then press Enter to execute the recalled multi-line SQL.
	term = f.terminal()
	term.exchange("\x12", "SQL history")
	picker := term.exchange("WHERE id = 1", "(1/2)")
	contains(t, picker, "FROM items")
	// Enter selects and prefills readline without executing; second Enter runs it.
	term.exchange("\r", "WHERE id = 1;")
	result := term.exchange("\r", `{"label":"alpha"}`)
	contains(t, result, "1 rows returned")
	term.exit("\\q\r")
}

func TestTerminalLargeResultSetPager(t *testing.T) {
	f := newFixture(t)
	var b strings.Builder
	b.WriteString("CREATE TABLE nums(id INTEGER, note TEXT);")
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&b, "INSERT INTO nums VALUES (%d, 'row-%02d');", i, i)
	}
	f.sql(b.String(), "--no-history")

	term := f.terminal("--no-history")
	if err := pty.Setsize(term.master, &pty.Winsize{Rows: 20, Cols: 80}); err != nil {
		t.Fatal(err)
	}
	term.exchange("\\format table\r", "demo/main> ")

	// 40 rows exceeds 20-row terminal height: auto pager opens.
	pagerView := term.exchange("SELECT * FROM nums ORDER BY id;\r", "dbh results (40 rows")
	contains(t, pagerView, "• nums")
	contains(t, pagerView, "row-01")
	// Keep mouse selection native and let the terminal send arrow keys for wheel scrolling.
	contains(t, pagerView, "\x1b[?1007s\x1b[?1007h")
	excludes(t, pagerView, "\x1b[?1000h")
	excludes(t, pagerView, "\x1b[?1006h")
	bottomView := term.exchange("G", "▸ │ 40")
	contains(t, bottomView, "id")
	contains(t, bottomView, "note")
	term.exchange("\x1b[A", "▸ │ 39")
	term.exchange("\x1bOA", "▸ │ 38")
	scrolled := term.exchange("\x1b[5~", "row-3")
	excludes(t, scrolled, "row-40")
	afterQuit := term.exchange("q", "demo/main> ")
	contains(t, afterQuit, "\x1b[?1007r")
	contains(t, afterQuit, "(40 rows)")

	// \pager off prints directly without opening the pager.
	term.exchange("\\pager off\r", "demo/main> ")
	direct := term.exchange("SELECT * FROM nums WHERE id <= 30 ORDER BY id;\r", "(30 rows)")
	excludes(t, direct, "dbh results (30 rows")
	excludes(t, direct, "\x1b[?1007h")
	contains(t, direct, "row-30")

	// \pager on opens the pager even for a 1-row result.
	term.exchange("\\pager on\r", "demo/main> ")
	forced := term.exchange("SELECT * FROM nums WHERE id = 1;\r", "dbh results (1 rows")
	contains(t, forced, "row-01")
	contains(t, forced, "\x1b[?1007s\x1b[?1007h")
	excludes(t, forced, "\x1b[?1000h")
	excludes(t, forced, "\x1b[?1006h")
	contains(t, term.exchange("q", "demo/main> "), "\x1b[?1007r")

	term.exit("\\q\r")
}

func TestTerminalWideSmallResultOpensPager(t *testing.T) {
	f := newFixture(t)
	f.sql(`CREATE TABLE wide_items(
		col_01 TEXT, col_02 TEXT, col_03 TEXT, col_04 TEXT, col_05 TEXT,
		col_06 TEXT, col_07 TEXT, col_08 TEXT, col_09 TEXT, col_10 TEXT
	);
	INSERT INTO wide_items VALUES
		('alpha-1', 'beta-1', 'gamma-1', 'delta-1', 'epsilon-1', 'zeta-1', 'eta-1', 'theta-1', 'iota-1', 'kappa-1'),
		('alpha-2', 'beta-2', 'gamma-2', 'delta-2', 'epsilon-2', 'zeta-2', 'eta-2', 'theta-2', 'iota-2', 'kappa-2');`, "--no-history")

	term := f.terminal("--no-history")
	if err := pty.Setsize(term.master, &pty.Winsize{Rows: 20, Cols: 80}); err != nil {
		t.Fatal(err)
	}
	term.exchange("\\format table\r", "demo/main> ")

	// Default \pager auto opens the horizontal pager even for 2 wide rows.
	pagerView := term.exchange("SELECT * FROM wide_items LIMIT 2;\r", "dbh results (2 rows")
	contains(t, pagerView, "• wide_items")
	contains(t, pagerView, "Time:")
	contains(t, pagerView, "2 rows returned")
	contains(t, pagerView, "No")
	contains(t, pagerView, "alpha-1")
	searchView := term.exchange("/kappa-2\r", "(1/1)")
	contains(t, searchView, "No")
	contains(t, searchView, "kappa-2")
	afterQuit := term.exchange("q", "demo/main> ")
	contains(t, afterQuit, "(2 rows)")

	// \pager off prints the horizontal table directly without vertical cards.
	term.exchange("\\pager off\r", "demo/main> ")
	direct := term.exchange("SELECT * FROM wide_items LIMIT 2;\r", "(2 rows)")
	excludes(t, direct, "dbh results (2 rows")
	excludes(t, direct, "Row 1:")
	contains(t, direct, "alph")
	contains(t, direct, "a-1")

	term.exit("\\q\r")
}

func TestTerminalPagerAdvancedInteractions(t *testing.T) {
	f := newFixture(t)
	f.sql(`CREATE TABLE items(id INTEGER PRIMARY KEY, name TEXT, role TEXT);
		INSERT INTO items VALUES
			(1, 'alpha', 'admin'),
			(2, 'beta', 'editor'),
			(3, 'gamma', 'viewer'),
			(4, 'delta', 'guest'),
			(5, 'epsilon', 'ops');`, "--no-history")

	term := f.terminal("--no-history")
	if err := pty.Setsize(term.master, &pty.Winsize{Rows: 20, Cols: 80}); err != nil {
		t.Fatal(err)
	}
	term.exchange("\\format table\r", "demo/main> ")
	term.exchange("\\limit 3\r", "demo/main> ")
	term.exchange("\\pager on\r", "demo/main> ")

	pagerView := term.exchange("SELECT * FROM items ORDER BY id;\r", "truncated")
	contains(t, pagerView, "No")
	contains(t, pagerView, "alpha")

	// Enter opens single-row detail view; l moves to row 2 (beta); Esc returns to table.
	detail := term.exchange("\r", "Row 1 (1/3) • items")
	contains(t, detail, "alpha")
	detail2 := term.exchange("l", "Row 2 (2/3) • items")
	contains(t, detail2, "beta")
	term.exchange("\x1b", "dbh results (3 rows")

	// & filters rows, preserving original No=2; s saves filtered rows to CSV; y copies row 2.
	filtered := term.exchange("&beta\r", `filter:"beta"`)
	contains(t, filtered, "beta")
	csvPath := filepath.Join(t.TempDir(), "filtered.csv")
	saved := term.exchange("s"+csvPath+"\r", "Saved 1 rows")
	contains(t, saved, "Saved 1 rows to")
	rawCSV, err := os.ReadFile(csvPath)
	if err != nil {
		t.Fatal(err)
	}
	contains(t, string(rawCSV), "beta")
	excludes(t, string(rawCSV), "alpha")

	copied := term.exchange("y", "Copied row 2")
	contains(t, copied, "Copied row 2")

	// Esc clears filter; q exits pager back to shell prompt.
	cleared := term.exchange("\x1b", "alpha")
	contains(t, cleared, "gamma")
	term.exchange("q", "demo/main> ")
	term.exit("\\q\r")
}

func TestTerminalMetaCommandsAndHistoryDelete(t *testing.T) {
	f := newFixture(t)
	f.seed()

	term := f.terminal()
	contains(t, term.exchange("\\timeout 15s\r", "Timeout: 15s"), "15s")

	dir := t.TempDir()
	outPath := filepath.Join(dir, "out.txt")
	term.exchange("\\o "+outPath+"\r", "[>out.txt]> ")
	term.exchange("SELECT name FROM users ORDER BY id;\r", "[>out.txt]> ")
	term.exchange("\\o\r", "demo/main> ")
	rawOut, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	contains(t, string(rawOut), "Alice")

	scriptPath := filepath.Join(dir, "script.sql")
	if err := os.WriteFile(scriptPath, []byte("SELECT 99 AS from_script;\n"), 0600); err != nil {
		t.Fatal(err)
	}
	scriptOut := term.exchange("\\i "+scriptPath+"\r", "99")
	contains(t, scriptOut, "from_script")

	explainOut := term.exchange("\\explain SELECT * FROM users;\r", "SCAN users")
	contains(t, explainOut, "SCAN users")

	reconnectOut := term.exchange("\\reconnect\r", "Reconnected to demo")
	contains(t, reconnectOut, "demo")

	// Context-aware secondary prompt for unclosed single quote.
	sec := term.exchange("SELECT 'open\r", "'> ")
	contains(t, sec, "'> ")
	closed := term.exchange("';\r", "open")
	contains(t, closed, "open")

	// Ctrl-R + Ctrl-D deletes the newest matching history entry.
	term.exchange("SELECT 111 AS keep_me;\r", "111")
	term.exchange("SELECT 222 AS delete_me;\r", "222")
	term.exchange("\x12", "SQL history")
	term.exchange("\x04", "keep_me")
	term.exchange("\x1b", "demo/main> ")
	hist := term.exchange("\\history\r", "keep_me")
	contains(t, hist, "keep_me")
	excludes(t, hist, "delete_me")

	term.exit("\\q\r")
}

func TestTerminalPagerF5Refresh(t *testing.T) {
	f := newFixture(t)
	f.sql(`CREATE TABLE items(id INTEGER PRIMARY KEY, name TEXT);
		INSERT INTO items VALUES (1, 'alpha'), (2, 'beta');`, "--no-history")

	term := f.terminal("--no-history")
	if err := pty.Setsize(term.master, &pty.Winsize{Rows: 20, Cols: 100}); err != nil {
		t.Fatal(err)
	}
	term.exchange("\\format table\r", "demo/main> ")
	term.exchange("\\pager on\r", "demo/main> ")

	pagerView := term.exchange("SELECT * FROM items ORDER BY id;\r", "dbh results (2 rows")
	contains(t, pagerView, "• items")
	contains(t, pagerView, "alpha")
	contains(t, pagerView, "F5 refresh")

	// Insert a new row from outside the interactive session while the pager is open.
	f.sql("INSERT INTO items VALUES (3, 'gamma');", "--no-history")

	refreshed := term.exchange("\x1b[15~", "gamma")
	contains(t, refreshed, "dbh results (3 rows")
	contains(t, refreshed, "• items")
	contains(t, refreshed, "Refreshed (3 rows")

	restored := term.exchange("", "F5 refresh")
	contains(t, restored, "F5 refresh")
	excludes(t, restored, "Refreshed (3 rows")

	afterQuit := term.exchange("q", "demo/main> ")
	contains(t, afterQuit, "(3 rows)")

	term.exit("\\q\r")
}

func TestTerminalJSONPager(t *testing.T) {
	f := newFixture(t)
	term := f.terminal("--no-history")
	if err := pty.Setsize(term.master, &pty.Winsize{Rows: 24, Cols: 100}); err != nil {
		t.Fatal(err)
	}
	term.exchange("\\format table\r", "demo/main> ")
	view := term.exchange(`SELECT '{"long":"`+strings.Repeat("z", 220)+`","data":[1,2]}' AS value;`+"\r", "dbh results (1 rows")
	contains(t, view, "{ 2 fields }")
	term.exchange("\r", "▸ value")
	view = term.exchange("v", "JSON • Row 1/1")
	contains(t, view, `"data": [`)
	term.exchange("C", "{ 2 fields }")
	term.exchange("E", `"data": [`)
	term.exchange("\x1b", "▸ value")
	term.exchange("\x1b", "dbh results (1 rows")
	term.exchange("q", "demo/main> ")
	term.exchange(`SELECT 1 AS id, '[1,2]' AS payload;`+"\r", "dbh results (1 rows")
	term.exchange("q", "demo/main> ")
	view = term.exchange(`SELECT 1 AS id, '{"k":2}' AS payload, printf('%120d', 1) AS wide UNION ALL SELECT 2, '{"k":3}', 'two';`+"\r", "dbh results (2 rows")
	contains(t, view, "▸ │ 1")
	excludes(t, view, "\x1b[7m")
	view = term.exchange("\x1b[B", "▸ │ 2")
	excludes(t, view, "▸ │ 1")
	term.exchange("\x1b[C", "▸ │ 2")
	term.exchange("\r", `"k": 3`)
	term.exchange("\t", "▸ payload")
	term.exchange(" ", "▶ { 1 field }")
	term.exchange("v", "JSON • Row 2/2")
	term.exchange("\x1b", "▶ { 1 field }")
	term.exchange("\x1b", "dbh results (2 rows")
	term.exchange("q", "demo/main> ")
	term.exit("\\q\r")
}

func TestTerminalAutoPagerRowSelectionAndFallback(t *testing.T) {
	f := newFixture(t)
	f.sql(`CREATE TABLE dbh_demo(id INTEGER PRIMARY KEY, name TEXT, note TEXT);
		INSERT INTO dbh_demo VALUES (1, 'hello dbh', '连接正常'), (2, 'second row', NULL);`, "--no-history")

	// 1. Default \pager auto opens interactive list even for 2 narrow plain rows,
	//    allows ↑↓ row selection with ▸ marker, and opens selected row detail on Enter.
	term := f.terminal("--no-history")
	if err := pty.Setsize(term.master, &pty.Winsize{Rows: 24, Cols: 100}); err != nil {
		t.Fatal(err)
	}
	term.exchange("\\format table\r", "demo/main> ")
	pagerView := term.exchange("SELECT * FROM dbh_demo ORDER BY id;\r", "dbh results (2 rows")
	contains(t, pagerView, "▸ │ 1")
	contains(t, pagerView, "hello dbh")

	selected2 := term.exchange("\x1b[B", "▸ │ 2")
	contains(t, selected2, "▸ │ 2")
	excludes(t, selected2, "▸ │ 1")

	detail := term.exchange("\r", "Row 2 (2/2)")
	contains(t, detail, "second row")
	back := term.exchange("\x1b", "▸ │ 2")
	contains(t, back, "dbh results (2 rows")
	term.exchange("q", "demo/main> ")

	// 2. Output redirection (\o FILE) falls back to writing static table without opening pager.
	outPath := filepath.Join(t.TempDir(), "redirect.txt")
	term.exchange("\\o "+outPath+"\r", "[>redirect.txt]> ")
	term.exchange("SELECT * FROM dbh_demo ORDER BY id;\r", "[>redirect.txt]> ")
	term.exchange("\\o\r", "demo/main> ")
	rawOut, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	contains(t, string(rawOut), "hello dbh")
	contains(t, string(rawOut), "(2 rows)")
	excludes(t, string(rawOut), "dbh results (2 rows")

	term.exit("\\q\r")

	// 3. TERM=dumb automatically falls back to static table without entering alt-screen.
	fDumb := newFixture(t)
	fDumb.sql(`CREATE TABLE dbh_demo(id INTEGER PRIMARY KEY, name TEXT, note TEXT);
		INSERT INTO dbh_demo VALUES (1, 'hello dbh', 'ok'), (2, 'second row', NULL);`, "--no-history")
	fDumb.env["TERM"] = "dumb"
	dumbTerm := fDumb.terminal("--no-history")
	dumbTerm.exchange("\\format table\r", "demo/main> ")
	staticOut := dumbTerm.exchange("SELECT * FROM dbh_demo ORDER BY id;\r", "(2 rows)")
	contains(t, staticOut, "┌")
	contains(t, staticOut, "hello dbh")
	excludes(t, staticOut, "\x1b[?1049h")
	excludes(t, staticOut, "dbh results (2 rows")
	dumbTerm.exit("\\q\r")
}
