package database

import (
	"slices"
	"strings"
	"testing"
)

func FuzzSplitIdentifierPreservesQuotedParts(f *testing.F) {
	f.Add("data.set", "a.b", false)
	f.Add("quoted\"schema", "`a`.`b`", true)
	f.Add("有空格 ", "用户.信息", false)
	f.Fuzz(func(t *testing.T, schema, table string, backtick bool) {
		if len(schema)+len(table) > 256 {
			return
		}
		quote := `"`
		if backtick {
			quote = "`"
		}
		encode := func(part string) string {
			return quote + strings.ReplaceAll(part, quote, quote+quote) + quote
		}
		name := encode(schema) + "." + encode(table)
		if got := SplitIdentifier(name); !slices.Equal(got, []string{schema, table}) {
			t.Fatalf("SplitIdentifier(%q) = %q, want %q %q", name, got, schema, table)
		}
	})
}
