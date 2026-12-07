package dbh

import (
	"fmt"
	"strings"
	"testing"
)

func BenchmarkSplitSQLCommentedDump(b *testing.B) {
	for _, commentBytes := range []int{0, 8 << 10} {
		b.Run(fmt.Sprintf("comment_bytes=%d", commentBytes), func(b *testing.B) {
			const statements = 40
			statement := "SELECT " + strings.Repeat("1 + ", 512) + "0"
			if commentBytes > 0 {
				statement = "/*" + strings.Repeat("x", commentBytes) + "*/\n" + statement
			}
			dump := strings.Repeat(statement+";\n", statements)
			b.SetBytes(int64(len(dump)))
			for b.Loop() {
				got, rest, err := splitSQL(dump, "sqlite")
				if err != nil || rest != "" || len(got) != statements || got[statements-1] != statement {
					b.Fatalf("split %d statements, remainder %d bytes, error %v", len(got), len(rest), err)
				}
			}
		})
	}
}

func BenchmarkSplitSQLIndented(b *testing.B) {
	for _, width := range []int{4, 4096} {
		b.Run(fmt.Sprintf("indent=%d", width), func(b *testing.B) {
			dump := strings.Repeat(strings.Repeat(" ", width)+"SELECT 1;\n", 20)
			b.SetBytes(int64(len(dump)))
			for b.Loop() {
				got, rest, err := splitSQL(dump, "sqlite")
				if err != nil || rest != "" || len(got) != 20 || got[19] != "SELECT 1" {
					b.Fatalf("split %d statements, remainder %d bytes, error %v", len(got), len(rest), err)
				}
			}
		})
	}
}
