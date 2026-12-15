package dbh

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestJSONPagerTree(t *testing.T) {
	const raw = `{"a": {"x":1e500,"x":9007199254740993}, "b": [true, null, "中文"]}`
	m := newTablePagerModel("", 1, 1)
	m.setSourceData([]string{"value"}, [][]string{{raw}})
	m.HandleKey(tuiKey{kind: keyEnter})
	if !m.detailOpen || m.viewer != nil {
		t.Fatal("expected row detail before opening JSON")
	}
	m.HandleKey(tuiKey{kind: keyRune, r: 'v'})
	m.Resize(70, 14)
	press := func(r rune) { m.HandleKey(tuiKey{kind: keyRune, r: r}) }
	check := func(text string) {
		t.Helper()
		if view := m.Render(); !strings.Contains(view, text) {
			t.Fatalf("missing %q in %s", text, view)
		}
	}
	check(`"x": 1e500`)
	check(`"x": 9007199254740993`)
	m.HandleKey(tuiKey{kind: keyDown})
	press(' ')
	check(`▶ "a": { 2 fields }`)
	check(`"中文"`)
	var copied string
	m.copyFn = func(s string) error { copied = s; return nil }
	press('c')
	if !strings.Contains(copied, base64.StdEncoding.EncodeToString([]byte(`{"x":1e500,"x":9007199254740993}`))) {
		t.Fatalf("copy: %q", copied)
	}
	m.HandleKey(tuiKey{kind: keyRight})
	check("9007199254740993")
	m.HandleKey(tuiKey{kind: keyLeft})
	check(`▶ "a"`)
	press('C')
	check("▶ { 2 fields }")
	press('E')
	check("9007199254740993")
	press('p')
	check(raw)
	press('p')
	check(`"中文"`)
	m.Resize(12, 4)
	m.HandleKey(tuiKey{kind: keyEnd})
	_ = m.Render()
	m.HandleKey(tuiKey{kind: keyEsc})
	if m.viewer != nil || !m.detailOpen {
		t.Fatal("expected row detail after closing single-column tree")
	}
	m.HandleKey(tuiKey{kind: keyEsc})
	if m.detailOpen {
		t.Fatal("expected table after closing row detail")
	}
}

func TestJSONPagerFields(t *testing.T) {
	long := `{"a":"` + strings.Repeat("x", 300) + `"}`
	short, _ := formatCellValue(long, 200)
	original := []string{short, "[1,2]"}
	row := pagerFields(original, []any{long, "[1,2]"}, 200)
	if original[0] != short || row[0] != long {
		t.Fatal("expected full JSON only in pager")
	}
	if !shouldUsePagerForSize("auto", 100, 30, []string{"x"}, [][]string{{"[]"}}) || shouldUsePagerForSize("off", 100, 30, []string{"x"}, [][]string{{"[]"}}) || jsonContainer("{bad}") {
		t.Fatal("invalid pager detection")
	}
	m := newTablePagerModel("", 2, 2)
	m.setSourceData([]string{"one", "two"}, [][]string{row, {"{}", "[3]"}})
	m.rebuildFilteredTable()
	if !strings.Contains(m.Render(), "[ 2 items ]") {
		t.Fatal(m.Render())
	}
	m.openDetail(0)
	m.HandleKey(tuiKey{kind: keyEnter})
	m.HandleKey(tuiKey{kind: keyDown})
	m.HandleKey(tuiKey{kind: keyEnter})
	m.HandleKey(tuiKey{kind: keyRight})
	if strings.Contains(m.Render(), "▶") {
		t.Fatal("fold leaked across rows")
	}
	m.HandleKey(tuiKey{kind: keyLeft})
	if strings.Count(m.Render(), "▶") != 2 {
		t.Fatal(m.Render())
	}
	m.HandleKey(tuiKey{kind: keyRune, r: 'v'})
	m.refreshFn = func() (pagerSnapshot, error) {
		return pagerSnapshot{columns: []string{"one"}, rows: [][]string{{"plain"}}}, nil
	}
	m.HandleKey(tuiKey{kind: keyF5})
	if m.viewer != nil || !strings.Contains(m.Render(), "plain") {
		t.Fatal(m.Render())
	}
}
