package dbh

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/benenen/dbh/internal/database"
	"github.com/benenen/dbh/internal/database/registry"
	"github.com/rivo/uniseg"
)

func TestPagerSearchColumnWidths(t *testing.T) {
	var alphabet []rune
	for r := ' '; r <= '~'; r++ {
		alphabet = append(alphabet, r)
	}
	for r := '─'; r <= '╿'; r++ {
		alphabet = append(alphabet, r)
	}
	for _, a := range alphabet {
		for _, b := range alphabet {
			pair := string([]rune{a, b})
			if width := uniseg.StringWidth(pair); width != 2 {
				t.Fatalf("table characters %q occupy %d columns", pair, width)
			}
		}
	}
	for _, line := range []string{"│ A │ trace │", "│ 界 │ trace │", "│ 👪\ufe0e │ trace │", "│ e\u0301 │ trace │"} {
		m := newTablePagerModel(line, 1, 1)
		m.query = "TrAcE"
		m.recomputeMatches()
		prefix, _, _ := strings.Cut(line, "trace")
		start := uniseg.StringWidth(prefix)
		if len(m.matches) != 1 || m.matches[0] != (pagerMatch{line: 0, colStart: start, colEnd: start + 5}) {
			t.Fatalf("matches for %q = %+v, want one hit at column %d", line, m.matches, start)
		}
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestSpinnerDrawsAndClearsLine(t *testing.T) {
	var out syncBuffer
	stop := startSpinnerWithDelay(&out, "Running query", 5*time.Millisecond, 10*time.Millisecond)
	time.Sleep(40 * time.Millisecond)
	stop()
	stop() // idempotent

	got := out.String()
	if !strings.Contains(got, "Running query...") {
		t.Fatalf("expected spinner output, got %q", got)
	}
	if !strings.HasSuffix(got, "\r\x1b[2K") {
		t.Fatalf("expected clear-line sequence at end, got %q", got)
	}
}

func TestSpinnerNoOutputBeforeDelay(t *testing.T) {
	var out syncBuffer
	stop := startSpinnerWithDelay(&out, "Fast query", 500*time.Millisecond, 20*time.Millisecond)
	stop()
	if out.String() != "" {
		t.Fatalf("expected no output when stopped before delay, got %q", out.String())
	}
}

func TestFuzzyHistoryFilterAndPickerModel(t *testing.T) {
	entries := []string{
		"SELECT id, name\nFROM users\nWHERE active = 1;",
		"SELECT * FROM orders;",
		"SELECT email FROM users WHERE id = 42;",
	}
	got := filterHistory(entries, "users id")
	if len(got) != 2 {
		t.Fatalf("filterHistory = %v, want 2 matches", got)
	}
	if !strings.Contains(got[0], "id = 42") {
		t.Fatalf("first match = %q, want newer users query", got[0])
	}

	m := newHistoryPickerModel(entries, "")
	m.Resize(80, 24)
	view := m.Render()
	if !strings.Contains(view, "SQL history") || !strings.Contains(view, "SELECT email FROM users") {
		t.Fatalf("unexpected initial picker view:\n%s", view)
	}
	// Move down to the multi-line entry (index 2).
	m.HandleKey(tuiKey{kind: keyDown})
	m.HandleKey(tuiKey{kind: keyDown})
	view = m.Render()
	if !strings.Contains(view, "WHERE active = 1;") {
		t.Fatalf("preview missing multiline body:\n%s", view)
	}
	if !m.HandleKey(tuiKey{kind: keyEnter}) {
		t.Fatal("Enter must quit picker")
	}
	if !m.confirmed || m.selected != entries[0] {
		t.Fatalf("picked = (%v, %q), want %q", m.confirmed, m.selected, entries[0])
	}
}

func TestTablePagerModelScrollAndQuit(t *testing.T) {
	cols := []string{"id", "payload"}
	var rows [][]string
	for i := 0; i < 30; i++ {
		rows = append(rows, []string{"1", strings.Repeat("x", 120)})
	}
	if w := tableNaturalWidth(cols, rows); w < 120 {
		t.Fatalf("tableNaturalWidth = %d, want >= 120", w)
	}
	var buf bytes.Buffer
	if err := renderTable(&buf, cols, rows, tableNaturalWidth(cols, rows)); err != nil {
		t.Fatal(err)
	}
	m := newTablePagerModel(buf.String(), len(rows), len(cols))
	m.Resize(80, 20)
	view := m.Render()
	if !strings.Contains(view, "dbh results (30 rows × 2 cols)") {
		t.Fatalf("unexpected pager header:\n%s", view)
	}
	m.HandleKey(tuiKey{kind: keyRune, r: 'G'})
	if !strings.Contains(m.Render(), "100%") {
		t.Fatalf("expected 100%% after G:\n%s", m.Render())
	}
	m.HandleKey(tuiKey{kind: keyRight})
	if m.xOffset != 4 {
		t.Fatalf("xOffset = %d, want 4", m.xOffset)
	}
	if !m.HandleKey(tuiKey{kind: keyRune, r: 'q'}) {
		t.Fatal("q must quit pager")
	}
}

func TestShouldUsePagerForSize(t *testing.T) {
	narrowCols := []string{"id", "name"}
	narrowRows := [][]string{{"1", "alice"}, {"2", "bob"}}
	wideCols := []string{"c1", "c2", "c3", "c4", "c5", "c6", "c7", "c8", "c9", "c10"}
	wideRows := [][]string{
		{"value1", "value2", "value3", "value4", "value5", "value6", "value7", "value8", "value9", "value10"},
		{"value1", "value2", "value3", "value4", "value5", "value6", "value7", "value8", "value9", "value10"},
	}

	if !shouldUsePagerForSize("auto", 80, 24, wideCols, wideRows[:1]) {
		t.Fatal("expected auto pager for 1-row wide table")
	}
	if !shouldUsePagerForSize("auto", 80, 24, wideCols, wideRows) {
		t.Fatal("expected auto pager for 2-row wide table")
	}
	if !shouldUsePagerForSize("auto", 80, 24, narrowCols, narrowRows) {
		t.Fatal("expected auto pager for narrow 2-row table")
	}
	if shouldUsePagerForSize("auto", 80, 24, narrowCols, nil) {
		t.Fatal("did not expect auto pager for 0-row table")
	}
	tallRows := make([][]string, 15)
	for i := range tallRows {
		tallRows[i] = []string{"1", "row"}
	}
	if !shouldUsePagerForSize("auto", 80, 24, narrowCols, tallRows) {
		t.Fatal("expected auto pager for tall table")
	}
	if shouldUsePagerForSize("off", 80, 24, wideCols, wideRows) {
		t.Fatal("did not expect pager when mode is off")
	}
	if !shouldUsePagerForSize("on", 80, 24, narrowCols, nil) {
		t.Fatal("expected pager when mode is on")
	}
	if shouldUsePagerForSize("auto", 0, 24, narrowCols, narrowRows) || shouldUsePagerForSize("on", 80, 0, narrowCols, narrowRows) {
		t.Fatal("did not expect pager when terminal dimensions are non-positive")
	}
}

func TestShouldUsePagerFallbackForDumbAndNonTTY(t *testing.T) {
	cols := []string{"id", "name"}
	rows := [][]string{{"1", "alice"}}
	var buf bytes.Buffer
	if shouldUsePager("auto", &buf, cols, rows) {
		t.Fatal("did not expect pager for non-TTY writer")
	}
	if shouldUsePager("on", &buf, cols, rows) {
		t.Fatal("did not expect forced pager for non-TTY writer")
	}
	t.Setenv("TERM", "dumb")
	if _, _, ok := pagerTerminalSupported(os.Stdout); ok {
		t.Fatal("expected pagerTerminalSupported to return false when TERM=dumb")
	}
}

func TestTablePagerPlainRowSelection(t *testing.T) {
	cols := []string{"id", "name", "note"}
	rows := [][]string{
		{"1", "hello dbh", "ok"},
		{"2", "second row", "NULL"},
	}
	numberedCols, numberedRows := prependRowNumbers(cols, rows)
	var buf bytes.Buffer
	if err := renderTable(&buf, numberedCols, numberedRows, max(tableNaturalWidth(numberedCols, numberedRows), 80)); err != nil {
		t.Fatal(err)
	}
	m := newTablePagerModel(buf.String(), len(rows), len(cols))
	m.pinFirstColumn()
	m.setSourceData(cols, rows)
	var copied string
	m.copyFn = func(seq string) error {
		copied = seq
		return nil
	}
	m.Resize(100, 16)

	initial := m.Render()
	if !strings.Contains(initial, "▸ │ 1") {
		t.Fatalf("expected row 1 marker initially:\n%s", initial)
	}

	m.HandleKey(tuiKey{kind: keyDown})
	afterDown := m.Render()
	if !strings.Contains(afterDown, "▸ │ 2") || strings.Contains(afterDown, "▸ │ 1") {
		t.Fatalf("expected row 2 marker after Down:\n%s", afterDown)
	}

	m.HandleKey(tuiKey{kind: keyEnter})
	if !m.detailOpen {
		t.Fatal("expected Enter to open detail view for selected row")
	}
	detail := m.Render()
	if !strings.Contains(detail, "Row 2 (2/2)") || !strings.Contains(detail, "second row") {
		t.Fatalf("expected Row 2 detail view:\n%s", detail)
	}

	m.HandleKey(tuiKey{kind: keyEsc})
	if m.detailOpen || m.selected != 1 {
		t.Fatalf("expected Esc to return to list keeping row 2 selected, got detailOpen=%v selected=%d", m.detailOpen, m.selected)
	}

	m.HandleKey(tuiKey{kind: keyRune, r: 'y'})
	if !strings.HasPrefix(copied, "\x1b]52;c;") || !strings.Contains(m.statusMsg, "Copied row 2") {
		t.Fatalf("expected y to copy selected row 2, got copied=%q status=%q", copied, m.statusMsg)
	}

	m.HandleKey(tuiKey{kind: keyRune, r: 'k'})
	if m.selected != 0 {
		t.Fatalf("expected k to move selection back to row 1, got %d", m.selected)
	}
	m.HandleKey(tuiKey{kind: keyRune, r: 'G'})
	if m.selected != 1 {
		t.Fatalf("expected G to select last row, got %d", m.selected)
	}
	m.HandleKey(tuiKey{kind: keyRune, r: 'g'})
	if m.selected != 0 {
		t.Fatalf("expected g to select first row, got %d", m.selected)
	}
}

func TestSessionMaxPagerRowsAndCanceledContext(t *testing.T) {
	ctx := context.Background()
	s, err := openSession(ctx, Profile{Name: "mem", Driver: "sqlite", DSN: ":memory:"}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.Execute(ctx, "CREATE TABLE nums (n INT); INSERT INTO nums VALUES (1),(2),(3),(4),(5);", "table", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	pagerCalls := 0
	s.MaxPagerRows = 3
	s.BatchSize = 2
	s.Pager = func(pagerRequest) (bool, error) {
		pagerCalls++
		return true, nil
	}

	var notice bytes.Buffer
	s.Notice = &notice
	var out bytes.Buffer
	if err := s.Execute(ctx, "SELECT n FROM nums WHERE n <= 3;", "table", &out); err != nil {
		t.Fatal(err)
	}
	if pagerCalls != 1 {
		t.Fatalf("expected pager to be called once for <= MaxPagerRows, got %d", pagerCalls)
	}

	out.Reset()
	notice.Reset()
	if err := s.Execute(ctx, "SELECT n FROM nums;", "table", &out); err != nil {
		t.Fatal(err)
	}
	if pagerCalls != 1 {
		t.Fatalf("expected streaming fallback without calling pager when > MaxPagerRows, got %d", pagerCalls)
	}
	if !strings.Contains(notice.String(), "streaming output directly") || !strings.Contains(out.String(), "(5 rows)") {
		t.Fatalf("expected streaming notice and 5 rows output, got notice=%q out=%q", notice.String(), out.String())
	}

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.Execute(canceledCtx, "SELECT n FROM nums;", "table", &bytes.Buffer{}); err == nil {
		t.Fatal("expected canceled context to return error")
	}
}

func TestTablePagerPinnedHeaderOnVerticalAndHorizontalScroll(t *testing.T) {
	cols := []string{"first_col", "second_col", "third_col", "fourth_col"}
	rows := make([][]string, 40)
	for i := range rows {
		tag := string(rune('0'+i/10)) + string(rune('0'+i%10))
		rows[i] = []string{
			"r-" + tag,
			strings.Repeat("b", 12),
			strings.Repeat("c", 12),
			"row-" + tag,
		}
	}
	var buf bytes.Buffer
	if err := renderTable(&buf, cols, rows, tableNaturalWidth(cols, rows)); err != nil {
		t.Fatal(err)
	}
	m := newTablePagerModel(buf.String(), len(rows), len(cols))
	m.Resize(30, 12)

	// Scroll to bottom: header should stay pinned at the top while bottom row is visible.
	m.HandleKey(tuiKey{kind: keyRune, r: 'G'})
	view := m.Render()
	if !strings.Contains(view, "first_col") {
		t.Fatalf("expected pinned header first_col after scrolling to bottom:\n%s", view)
	}
	if !strings.Contains(view, "r-39") {
		t.Fatalf("expected bottom r-39 after scrolling to bottom:\n%s", view)
	}

	// Scroll horizontally to the right: pinned header should track xOffset too.
	for range 12 {
		m.HandleKey(tuiKey{kind: keyRight})
	}
	hView := m.Render()
	if !strings.Contains(hView, "fourth_col") || !strings.Contains(hView, "row-39") {
		t.Fatalf("expected pinned header fourth_col and row-39 after horizontal scroll:\n%s", hView)
	}
	if strings.Contains(hView, "first_col") {
		t.Fatalf("did not expect first_col after scrolling past it:\n%s", hView)
	}
}

func TestTablePagerPinnedNoColumn(t *testing.T) {
	cols := []string{"first_col", "second_col", "third_col", "fourth_col"}
	rows := make([][]string, 40)
	for i := range rows {
		tag := string(rune('0'+i/10)) + string(rune('0'+i%10))
		rows[i] = []string{
			"r-" + tag,
			strings.Repeat("b", 12),
			strings.Repeat("c", 12),
			"row-" + tag,
		}
	}
	numberedCols, numberedRows := prependRowNumbers(cols, rows)
	var buf bytes.Buffer
	if err := renderTable(&buf, numberedCols, numberedRows, tableNaturalWidth(numberedCols, numberedRows)); err != nil {
		t.Fatal(err)
	}
	m := newTablePagerModel(buf.String(), len(rows), len(cols))
	m.pinFirstColumn()
	m.Resize(34, 12)

	// Scroll to bottom and far right: No column and row number 40 stay pinned on the left.
	m.HandleKey(tuiKey{kind: keyRune, r: 'G'})
	for range 12 {
		m.HandleKey(tuiKey{kind: keyRight})
	}
	view := m.Render()
	if !strings.Contains(view, "No") || !strings.Contains(view, "40") {
		t.Fatalf("expected pinned No column and row number 40:\n%s", view)
	}
	if !strings.Contains(view, "fourth_col") || !strings.Contains(view, "row-39") {
		t.Fatalf("expected scrolled fourth_col and row-39 alongside pinned No column:\n%s", view)
	}
	if strings.Contains(view, "first_col") {
		t.Fatalf("did not expect first_col after horizontal scroll:\n%s", view)
	}
}

func TestParseTUIKeysAndWordDeletion(t *testing.T) {
	// An unknown CSI is ignored between the modified arrow and Ctrl-W.
	keys := parseTUIKeys([]byte("\x1b[1;5C\x1b[99~\x17"))
	if len(keys) != 2 || keys[0].kind != keyRight || keys[1].kind != keyCtrlW {
		t.Fatalf("unexpected keys: %+v", keys)
	}

	// History picker Ctrl-W deletes last word.
	hp := newHistoryPickerModel([]string{"SELECT * FROM users;", "SELECT * FROM orders;"}, "SELECT users")
	hp.HandleKey(tuiKey{kind: keyCtrlW})
	if string(hp.query) != "SELECT " {
		t.Fatalf("expected 'SELECT ' after Ctrl-W, got %q", string(hp.query))
	}
}

func TestTablePagerSearchEscClearAndNarrowClipping(t *testing.T) {
	cols := []string{"first_col", "second_col", "third_col"}
	rows := [][]string{{"alpha", "beta", "gamma"}}
	numberedCols, numberedRows := prependRowNumbers(cols, rows)
	var buf bytes.Buffer
	if err := renderTable(&buf, numberedCols, numberedRows, tableNaturalWidth(numberedCols, numberedRows)); err != nil {
		t.Fatal(err)
	}
	m := newTablePagerModel(buf.String(), len(rows), len(cols))
	m.pinFirstColumn()
	m.truncated = true
	m.Resize(48, 10)

	// Header must include truncated indicator when width allows.
	view := m.Render()
	if !strings.Contains(view, "truncated") {
		t.Fatalf("expected truncated indicator in header:\n%s", view)
	}
	m.Resize(36, 10)
	narrowView := m.Render()
	lines := strings.Split(narrowView, "\n")
	if len(lines) < 2 || strings.Contains(lines[0], "truncated") {
		t.Fatalf("expected narrow header to be clipped at width 36:\n%s", narrowView)
	}

	// Search + Ctrl-W + Enter + Esc clears search first before quitting on second Esc.
	m.HandleKey(tuiKey{kind: keyRune, r: '/'})
	for _, r := range "alpha beta" {
		m.HandleKey(tuiKey{kind: keyRune, r: r})
	}
	m.HandleKey(tuiKey{kind: keyCtrlW})
	if m.query != "alpha " {
		t.Fatalf("expected query 'alpha ' after Ctrl-W, got %q", m.query)
	}
	m.HandleKey(tuiKey{kind: keyEnter})
	if quit := m.HandleKey(tuiKey{kind: keyEsc}); quit || m.query != "" {
		t.Fatalf("first Esc should clear search without quitting (quit=%v, query=%q)", quit, m.query)
	}
	if quit := m.HandleKey(tuiKey{kind: keyEsc}); !quit {
		t.Fatal("second Esc with empty query should quit pager")
	}

	// 0 and $ horizontal jumps.
	m.HandleKey(tuiKey{kind: keyRune, r: '$'})
	if m.xOffset != m.maxXOffset() {
		t.Fatalf("expected xOffset=%d after $, got %d", m.maxXOffset(), m.xOffset)
	}
	m.HandleKey(tuiKey{kind: keyRune, r: '0'})
	if m.xOffset != 0 {
		t.Fatalf("expected xOffset=0 after 0, got %d", m.xOffset)
	}
}

func TestParseTUIKeysTabAndHistoryDelete(t *testing.T) {
	keys := parseTUIKeys([]byte("\t\x1b[Z\x04\x1b[15~\x1b[15;1~"))
	if len(keys) != 5 ||
		keys[0].kind != keyTab ||
		keys[1].kind != keyShiftTab ||
		keys[2].kind != keyCtrlD ||
		keys[3].kind != keyF5 ||
		keys[4].kind != keyF5 {
		t.Fatalf("unexpected keys: %+v", keys)
	}

	hp := newHistoryPickerModel([]string{"SELECT 1;", "SELECT 2;"}, "")
	hp.HandleKey(tuiKey{kind: keyCtrlD})
	if len(hp.all) != 1 || hp.all[0] != "SELECT 1;" || len(hp.deleted) != 1 || hp.deleted[0] != "SELECT 2;" {
		t.Fatalf("unexpected history delete state: all=%v deleted=%v", hp.all, hp.deleted)
	}
}

func TestTablePagerDetailFilterSaveCopyAndColJump(t *testing.T) {
	cols := []string{"name", "role", "note"}
	rows := [][]string{
		{"alice", "admin", "first note"},
		{"bob", "viewer", "second note"},
	}
	numberedCols, numberedRows := prependRowNumbers(cols, rows)
	var buf bytes.Buffer
	if err := renderTable(&buf, numberedCols, numberedRows, tableNaturalWidth(numberedCols, numberedRows)); err != nil {
		t.Fatal(err)
	}
	m := newTablePagerModel(buf.String(), len(rows), len(cols))
	m.pinFirstColumn()
	m.setSourceData(cols, rows)
	var copied string
	m.copyFn = func(seq string) error {
		copied = seq
		return nil
	}
	m.Resize(30, 12)

	// Tab / Shift-Tab column jumps.
	m.HandleKey(tuiKey{kind: keyTab})
	if m.xOffset == 0 {
		t.Fatal("expected Tab to jump to next column offset")
	}
	m.HandleKey(tuiKey{kind: keyShiftTab})
	if m.xOffset != 0 {
		t.Fatalf("expected Shift-Tab to jump back to 0, got %d", m.xOffset)
	}

	// Copy row (y).
	m.HandleKey(tuiKey{kind: keyRune, r: 'y'})
	if !strings.HasPrefix(copied, "\x1b]52;c;") || !strings.Contains(m.statusMsg, "Copied row 1") {
		t.Fatalf("unexpected copy state: copied=%q status=%q", copied, m.statusMsg)
	}

	// Detail view (Enter -> Right -> Esc).
	m.HandleKey(tuiKey{kind: keyEnter})
	if !m.detailOpen {
		t.Fatal("expected detail view to open on Enter")
	}
	detailView := m.Render()
	if !strings.Contains(detailView, "Row 1 (1/2)") || !strings.Contains(detailView, "alice") {
		t.Fatalf("unexpected detail view:\n%s", detailView)
	}
	m.HandleKey(tuiKey{kind: keyRight})
	if !strings.Contains(m.Render(), "bob") {
		t.Fatal("expected next row bob in detail view")
	}
	m.HandleKey(tuiKey{kind: keyEsc})
	if m.detailOpen {
		t.Fatal("expected Esc to close detail view")
	}

	// Filter (&bob + Enter).
	m.HandleKey(tuiKey{kind: keyRune, r: '&'})
	for _, r := range "bob" {
		m.HandleKey(tuiKey{kind: keyRune, r: r})
	}
	m.HandleKey(tuiKey{kind: keyEnter})
	if m.rows != 1 || len(m.filteredIdx) != 1 || m.filteredIdx[0] != 1 {
		t.Fatalf("expected filtered row bob (index 1), got rows=%d idx=%v", m.rows, m.filteredIdx)
	}

	// Save filtered rows to TSV/JSON/CSV.
	dir := t.TempDir()
	for _, ext := range []string{".csv", ".tsv", ".json"} {
		outPath := dir + "/out" + ext
		m.HandleKey(tuiKey{kind: keyRune, r: 's'})
		for _, r := range outPath {
			m.HandleKey(tuiKey{kind: keyRune, r: r})
		}
		m.HandleKey(tuiKey{kind: keyEnter})
		if !strings.Contains(m.statusMsg, "Saved 1 rows") {
			t.Fatalf("expected save confirmation for %s, got %q", ext, m.statusMsg)
		}
	}
}

func TestTablePagerSearchAndHorizontalJump(t *testing.T) {
	cols := []string{"c1", "c2", "c3", "c4", "c5", "c6", "c7", "c8"}
	rows := [][]string{
		{"alpha", "beta", "gamma", "delta", "epsilon", "zeta", "eta", "target_one"},
		{"alpha", "beta", "gamma", "delta", "epsilon", "zeta", "eta", "target_two"},
	}
	var buf bytes.Buffer
	if err := renderTable(&buf, cols, rows, tableNaturalWidth(cols, rows)); err != nil {
		t.Fatal(err)
	}
	m := newTablePagerModel(buf.String(), len(rows), len(cols))
	m.elapsed = 6038 * time.Microsecond
	m.hasElapsed = true
	m.Resize(80, 10)
	if header := m.Render(); !strings.Contains(header, "Time: 6.038ms; 2 rows returned") {
		t.Fatalf("expected elapsed time and row count in header:\n%s", header)
	}
	m.Resize(40, 10)

	// Enter search mode and type "TARGET".
	m.HandleKey(tuiKey{kind: keyRune, r: '/'})
	for _, r := range "TARGET" {
		m.HandleKey(tuiKey{kind: keyRune, r: r})
	}
	if len(m.matches) != 2 {
		t.Fatalf("matches = %d, want 2", len(m.matches))
	}
	if m.xOffset == 0 {
		t.Fatalf("expected horizontal scroll to reveal far-right match, got xOffset=0")
	}
	view := m.Render()
	if !strings.Contains(view, "(1/2)") || !strings.Contains(view, "\x1b[7;1mtarget\x1b[0m_one") {
		t.Fatalf("expected first match in view:\n%s", view)
	}

	// Confirm search and jump with n / N.
	m.HandleKey(tuiKey{kind: keyEnter})
	m.HandleKey(tuiKey{kind: keyRune, r: 'n'})
	if m.matchIdx != 1 || !strings.Contains(m.Render(), "(2/2)") {
		t.Fatalf("expected (2/2) after n:\n%s", m.Render())
	}
	m.HandleKey(tuiKey{kind: keyRune, r: 'N'})
	if m.matchIdx != 0 || !strings.Contains(m.Render(), "(1/2)") {
		t.Fatalf("expected wrap-around to (1/2) after N:\n%s", m.Render())
	}

	// Search with no matches and cancel with Esc without quitting.
	m.HandleKey(tuiKey{kind: keyRune, r: '/'})
	for _, r := range "nope" {
		m.HandleKey(tuiKey{kind: keyRune, r: r})
	}
	if !strings.Contains(m.Render(), "(no matches)") {
		t.Fatalf("expected no matches indicator:\n%s", m.Render())
	}
	if m.HandleKey(tuiKey{kind: keyEsc}) {
		t.Fatal("Esc in search mode must cancel search, not quit pager")
	}
	if m.searching || m.query != "" {
		t.Fatalf("expected cleared search state, got searching=%v query=%q", m.searching, m.query)
	}
}

func TestQueryTableName(t *testing.T) {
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

	cases := []struct {
		name   string
		query  string
		driver string
		want   string
	}{
		{name: "single table", query: "SELECT * FROM lm_experiment_resolve;", driver: "mysql", want: "lm_experiment_resolve"},
		{name: "schema qualified", query: "SELECT * FROM resource.lm_experiment_resolve;", driver: "mysql", want: "resource.lm_experiment_resolve"},
		{name: "backtick quoted", query: "SELECT * FROM `resource`.`lm_experiment_resolve`;", driver: "mysql", want: "resource.lm_experiment_resolve"},
		{name: "double quoted", query: `SELECT * FROM "public"."users";`, driver: "postgres", want: "public.users"},
		{name: "join", query: "SELECT * FROM users u JOIN orders o ON u.id = o.user_id;", driver: "mysql", want: "users, orders"},
		{name: "self join dedup", query: "SELECT * FROM users a JOIN users b ON a.id = b.manager_id;", driver: "mysql", want: "users"},
		{name: "comma join", query: "SELECT * FROM users u, orders o WHERE u.id = o.user_id;", driver: "mysql", want: "users, orders"},
		{name: "subquery from", query: "SELECT * FROM (SELECT id FROM inner_t) sub;", driver: "mysql", want: ""},
		{name: "many tables capped", query: "SELECT * FROM t1 JOIN t2 ON 1=1 JOIN t3 ON 1=1 JOIN t4 ON 1=1 JOIN t5 ON 1=1;", driver: "mysql", want: "t1, t2, t3, +2"},
		{name: "table stmt", query: "TABLE users;", driver: "postgres", want: "users"},
		{name: "insert returning", query: "INSERT INTO items VALUES (1) RETURNING *;", driver: "postgres", want: "items"},
		{name: "scalar select", query: "SELECT 1;", driver: "mysql", want: ""},
		{name: "mongo find", query: `{"find":"users","filter":{"active":true}}`, driver: "mongo", want: "users"},
	}

	syntaxes := map[string]database.Syntax{
		"mysql":    mysqlBackend.Syntax(),
		"postgres": pgBackend.Syntax(),
		"mongo":    mongoBackend.Syntax(),
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := queryTableName(tc.query, syntaxes[tc.driver]); got != tc.want {
				t.Fatalf("queryTableName(%q) = %q, want %q", tc.query, got, tc.want)
			}
		})
	}
}

func TestTablePagerHeaderShowsTableName(t *testing.T) {
	cols := []string{"id", "name", "role"}
	rows := [][]string{
		{"1", "alice", "admin"},
		{"2", "bob", "viewer"},
	}
	numberedCols, numberedRows := prependRowNumbers(cols, rows)
	var buf bytes.Buffer
	if err := renderTable(&buf, numberedCols, numberedRows, tableNaturalWidth(numberedCols, numberedRows)); err != nil {
		t.Fatal(err)
	}
	m := newTablePagerModel(buf.String(), len(rows), len(cols))
	m.pinFirstColumn()
	m.setSourceData(cols, rows)
	m.table = "lm_experiment_resolve"
	m.elapsed = 12 * time.Millisecond
	m.hasElapsed = true
	m.Resize(120, 12)

	view := m.Render()
	if !strings.Contains(view, "dbh results (2 rows × 3 cols) • lm_experiment_resolve • Time:") {
		t.Fatalf("expected table name in pager header:\n%s", view)
	}

	m.HandleKey(tuiKey{kind: keyEnter})
	detail := m.Render()
	if !strings.Contains(detail, "Row 1 (1/2) • lm_experiment_resolve • 3 cols") {
		t.Fatalf("expected table name in row detail header:\n%s", detail)
	}

	ctx := context.Background()
	s, err := openSession(ctx, Profile{Name: "mem", Driver: "sqlite", DSN: ":memory:"}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Execute(ctx, "CREATE TABLE nums (n INT); INSERT INTO nums VALUES (1),(2);", "table", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	gotTable := ""
	s.Pager = func(req pagerRequest) (bool, error) {
		gotTable = req.table
		return true, nil
	}
	if err := s.Execute(ctx, "SELECT n FROM nums;", "table", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if gotTable != "nums" {
		t.Fatalf("Session.Pager received table=%q, want %q", gotTable, "nums")
	}
}

func TestTablePagerRefreshF5(t *testing.T) {
	cols := []string{"id", "name"}
	initialRows := [][]string{{"1", "alpha"}, {"2", "beta"}}
	numberedCols, numberedRows := prependRowNumbers(cols, initialRows)
	var buf bytes.Buffer
	if err := renderTable(&buf, numberedCols, numberedRows, tableNaturalWidth(numberedCols, numberedRows)); err != nil {
		t.Fatal(err)
	}

	m := newTablePagerModel(buf.String(), len(initialRows), len(cols))
	m.pinFirstColumn()
	m.setSourceData(cols, initialRows)
	m.table = "items"
	m.Resize(100, 12)

	// No refreshFn reports unavailable cleanly.
	m.HandleKey(tuiKey{kind: keyF5})
	if !strings.Contains(m.statusMsg, "Refresh unavailable") {
		t.Fatalf("expected Refresh unavailable, got %q", m.statusMsg)
	}

	// Wire refreshFn returning updated rows.
	snap := pagerSnapshot{
		columns:   cols,
		rows:      [][]string{{"1", "alpha-v2"}, {"2", "beta"}, {"3", "gamma"}},
		elapsed:   5 * time.Millisecond,
		truncated: true,
	}
	var failErr error
	m.refreshFn = func() (pagerSnapshot, error) {
		if failErr != nil {
			return pagerSnapshot{}, failErr
		}
		return snap, nil
	}

	// Failure keeps existing rows and reports Refresh failed.
	failErr = errors.New("connection lost")
	m.HandleKey(tuiKey{kind: keyF5})
	if !strings.Contains(m.statusMsg, "Refresh failed: connection lost") || m.rows != 2 {
		t.Fatalf("expected failed refresh to keep 2 rows, got rows=%d status=%q", m.rows, m.statusMsg)
	}

	// Activate filter & search before F5; both must survive refresh.
	failErr = nil
	m.HandleKey(tuiKey{kind: keyRune, r: '&'})
	for _, r := range "alpha" {
		m.HandleKey(tuiKey{kind: keyRune, r: r})
	}
	m.HandleKey(tuiKey{kind: keyEnter})
	m.HandleKey(tuiKey{kind: keyRune, r: '/'})
	for _, r := range "v2" {
		m.HandleKey(tuiKey{kind: keyRune, r: r})
	}
	m.HandleKey(tuiKey{kind: keyEnter})
	if len(m.matches) != 0 {
		t.Fatalf("expected 0 matches before refresh, got %d", len(m.matches))
	}

	m.HandleKey(tuiKey{kind: keyF5})
	if m.rows != 1 || len(m.rawRows) != 3 || !m.truncated {
		t.Fatalf("unexpected refreshed filtered state: rows=%d raw=%d truncated=%v", m.rows, len(m.rawRows), m.truncated)
	}
	if len(m.matches) != 1 || !strings.Contains(m.statusMsg, "Refreshed (3 rows") {
		t.Fatalf("expected 1 search match and Refreshed status, got matches=%d status=%q", len(m.matches), m.statusMsg)
	}
	view := m.Render()
	if !strings.Contains(view, "dbh results (1 rows × 2 cols) • items") || !strings.Contains(view, "truncated") {
		t.Fatalf("unexpected refreshed view:\n%s", view)
	}

	// Clear filter, open detail view, refresh in detail view.
	m.HandleKey(tuiKey{kind: keyEsc}) // clears search
	m.HandleKey(tuiKey{kind: keyEsc}) // clears filter
	m.HandleKey(tuiKey{kind: keyEnter})
	if !m.detailOpen {
		t.Fatal("expected detail view open")
	}
	snap.rows = [][]string{{"1", "alpha-v3"}, {"2", "beta"}}
	snap.truncated = false
	m.HandleKey(tuiKey{kind: keyF5})
	detail := m.Render()
	if !strings.Contains(detail, "alpha-v3") || !strings.Contains(detail, "F5 refresh") {
		t.Fatalf("expected updated detail view with F5 hint:\n%s", detail)
	}

	// Refresh to empty rows closes detail view cleanly.
	snap.rows = nil
	m.HandleKey(tuiKey{kind: keyF5})
	if m.detailOpen || m.rows != 0 {
		t.Fatalf("expected detail view to close on empty refresh, detailOpen=%v rows=%d", m.detailOpen, m.rows)
	}
}

func TestSessionPagerRefreshAndWriteSafety(t *testing.T) {
	ctx := context.Background()
	s, err := openSession(ctx, Profile{Name: "mem", Driver: "sqlite", DSN: ":memory:"}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Execute(ctx, "CREATE TABLE items (id INT, name TEXT); INSERT INTO items VALUES (1, 'a'), (2, 'b');", "table", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	s.Stats = true
	s.Pager = func(req pagerRequest) (bool, error) {
		if req.refresh == nil {
			t.Fatal("expected non-nil refresh callback for SELECT")
		}
		if len(req.rows) != 2 {
			t.Fatalf("expected 2 initial rows, got %d", len(req.rows))
		}
		if err := s.Execute(ctx, "INSERT INTO items VALUES (3, 'c');", "table", &bytes.Buffer{}); err != nil {
			return false, err
		}
		snap, err := req.refresh()
		if err != nil {
			return false, err
		}
		if len(snap.rows) != 3 || snap.rows[2][1] != "c" {
			t.Fatalf("unexpected refreshed snapshot: %+v", snap)
		}
		return true, nil
	}
	if err := s.Execute(ctx, "SELECT id, name FROM items ORDER BY id;", "table", &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "(3 rows)") {
		t.Fatalf("expected post-pager output to reflect refreshed count (3 rows), got %q", out.String())
	}

	var writeRefreshNil bool
	s.Pager = func(req pagerRequest) (bool, error) {
		writeRefreshNil = req.refresh == nil
		return true, nil
	}
	if err := s.Execute(ctx, "INSERT INTO items VALUES (99, 'x') RETURNING id;", "table", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if !writeRefreshNil {
		t.Fatal("expected nil refresh callback for write statement with RETURNING")
	}
}

func TestTablePagerDetailJSONFieldCopyHelpAndSort(t *testing.T) {
	cols := []string{"id", "score", "payload"}
	rows := [][]string{
		{"10", "2.5", `{"user":{"name":"bob"},"active":true}`},
		{"2", "NULL", `plain text`},
		{"1", "10", `[1,2]`},
	}
	numberedCols, numberedRows := prependRowNumbers(cols, rows)
	var buf bytes.Buffer
	if err := renderTable(&buf, numberedCols, numberedRows, tableNaturalWidth(numberedCols, numberedRows)); err != nil {
		t.Fatal(err)
	}
	m := newTablePagerModel(buf.String(), len(rows), len(cols))
	m.pinFirstColumn()
	m.setSourceData(cols, rows)
	m.Resize(90, 26)
	var copied string
	m.copyFn = func(seq string) error {
		copied = seq
		return nil
	}

	// ? opens help overlay and any non-Ctrl-C key closes it.
	m.HandleKey(tuiKey{kind: keyRune, r: '?'})
	if !m.helpOpen {
		t.Fatal("expected ? to open help overlay")
	}
	helpRender := m.Render()
	if !strings.Contains(helpRender, "dbh pager shortcuts") || !strings.Contains(helpRender, "Quick-sort") {
		t.Fatalf("unexpected help render:\n%s", helpRender)
	}
	m.HandleKey(tuiKey{kind: keyEsc})
	if m.helpOpen {
		t.Fatal("expected Esc to close help overlay")
	}

	// Quick-sort (O) sorts numeric column 1 asc -> desc -> cleared.
	m.HandleKey(tuiKey{kind: keyRune, r: 'O'})
	if m.sortDir != 1 || m.sortCol != 0 || m.filteredIdx[0] != 2 || m.filteredIdx[2] != 0 {
		t.Fatalf("expected asc numeric sort on id (1,2,10), got dir=%d col=%d idx=%v", m.sortDir, m.sortCol, m.filteredIdx)
	}
	if !strings.Contains(m.Render(), "sort:id ↑") {
		t.Fatalf("expected sort:id ↑ in header:\n%s", m.Render())
	}
	m.HandleKey(tuiKey{kind: keyRune, r: 'O'})
	if m.sortDir != -1 || m.filteredIdx[0] != 0 || m.filteredIdx[2] != 2 {
		t.Fatalf("expected desc numeric sort on id (10,2,1), got dir=%d idx=%v", m.sortDir, m.filteredIdx)
	}
	m.HandleKey(tuiKey{kind: keyRune, r: 'O'})
	if m.sortDir != 0 || m.filteredIdx[0] != 0 || m.filteredIdx[1] != 1 {
		t.Fatalf("expected cleared sort, got dir=%d idx=%v", m.sortDir, m.filteredIdx)
	}

	// Sort prompt (o) on score column checks numeric ordering with NULL last; Esc clears sort.
	m.HandleKey(tuiKey{kind: keyRune, r: 'o'})
	for _, r := range "score" {
		m.HandleKey(tuiKey{kind: keyRune, r: r})
	}
	m.HandleKey(tuiKey{kind: keyEnter})
	if m.sortDir != 1 || m.sortCol != 1 || m.filteredIdx[0] != 0 || m.filteredIdx[1] != 2 || m.filteredIdx[2] != 1 {
		t.Fatalf("expected numeric score sort with NULL last (2.5, 10, NULL), got idx=%v", m.filteredIdx)
	}
	m.HandleKey(tuiKey{kind: keyEsc})
	if m.sortDir != 0 {
		t.Fatalf("expected Esc to clear active sort, got sortDir=%d", m.sortDir)
	}

	// Detail view: pretty JSON by default, p toggles raw JSON, Tab + c copies selected field.
	m.HandleKey(tuiKey{kind: keyEnter})
	pretty := m.Render()
	if !strings.Contains(pretty, `"name": "bob"`) || !strings.Contains(pretty, "▸ id") {
		t.Fatalf("expected pretty-printed JSON and selected field marker:\n%s", pretty)
	}
	m.HandleKey(tuiKey{kind: keyRune, r: 'p'})
	raw := m.Render()
	if !strings.Contains(raw, `{"user":{"name":"bob"},"active":true}`) {
		t.Fatalf("expected raw JSON after p toggle:\n%s", raw)
	}
	m.HandleKey(tuiKey{kind: keyTab})
	m.HandleKey(tuiKey{kind: keyTab})
	m.HandleKey(tuiKey{kind: keyRune, r: 'c'})
	if !strings.HasPrefix(copied, "\x1b]52;c;") || !strings.Contains(m.statusMsg, "Copied payload") {
		t.Fatalf("expected single-field copy for payload, got copied=%q status=%q", copied, m.statusMsg)
	}
}

func TestTablePagerStatusAutoClears(t *testing.T) {
	cols := []string{"id", "name"}
	rows := [][]string{{"1", "alpha"}, {"2", "beta"}}
	numberedCols, numberedRows := prependRowNumbers(cols, rows)
	var buf bytes.Buffer
	if err := renderTable(&buf, numberedCols, numberedRows, tableNaturalWidth(numberedCols, numberedRows)); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 15, 22, 0, 0, 0, time.UTC)
	now := t0
	ttl := 2 * time.Second

	m := newTablePagerModel(buf.String(), len(rows), len(cols))
	m.pinFirstColumn()
	m.setSourceData(cols, rows)
	m.Resize(120, 12)
	m.statusTTL = ttl
	m.nowFn = func() time.Time { return now }
	m.refreshFn = func() (pagerSnapshot, error) {
		return pagerSnapshot{
			columns: cols,
			rows:    rows,
			elapsed: 400 * time.Microsecond,
		}, nil
	}

	m.HandleKey(tuiKey{kind: keyF5})
	if !strings.Contains(m.statusMsg, "Refreshed") {
		t.Fatalf("expected Refreshed status after F5, got %q", m.statusMsg)
	}
	if view := m.Render(); !strings.Contains(view, "Refreshed") {
		t.Fatalf("expected Refreshed in rendered view:\n%s", view)
	}

	d, ok := m.NextExpiry(now)
	if !ok || d != ttl {
		t.Fatalf("NextExpiry(t0) = (%v, %v), want (%v, true)", d, ok, ttl)
	}

	now = t0.Add(ttl / 2)
	if m.Expire(now) {
		t.Fatal("status message expired before TTL")
	}

	// A second F5 extends the deadline from the new timestamp.
	m.HandleKey(tuiKey{kind: keyF5})
	if m.Expire(t0.Add(ttl)) {
		t.Fatal("status message did not extend deadline on second refresh")
	}

	now = t0.Add(ttl/2 + ttl)
	if !m.Expire(now) {
		t.Fatal("expected Expire to clear status message at deadline")
	}
	if m.statusMsg != "" {
		t.Fatalf("expected empty statusMsg after Expire, got %q", m.statusMsg)
	}
	if _, ok := m.NextExpiry(now); ok {
		t.Fatal("expected NextExpiry to return false after Expire")
	}
	view := m.Render()
	if !strings.Contains(view, "F5 refresh") || !strings.Contains(view, "↑↓ row") {
		t.Fatalf("expected shortcut bar restored after Expire:\n%s", view)
	}

	// Pressing another key while statusMsg is active clears it immediately.
	m.HandleKey(tuiKey{kind: keyF5})
	if m.statusMsg == "" {
		t.Fatal("expected active statusMsg after F5")
	}
	m.HandleKey(tuiKey{kind: keyDown})
	if m.statusMsg != "" {
		t.Fatalf("expected keypress to clear statusMsg, got %q", m.statusMsg)
	}
	if _, ok := m.NextExpiry(now); ok {
		t.Fatal("expected NextExpiry to return false after keypress cleared statusMsg")
	}
}
