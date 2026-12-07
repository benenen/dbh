package dbh

import (
	"slices"
	"strings"
	"testing"

	"github.com/benenen/dbh/internal/database/registry"
)

func FuzzSplitSQLPreservesLexicalUnits(f *testing.F) {
	for _, seed := range []string{"", ";;", "line one\nline two;", "é界🙂", "\t#;"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, generated string) {
		const alphabet = "x;# \n\té界"
		letters := []rune(alphabet)
		var payload strings.Builder
		for _, r := range generated {
			payload.WriteRune(letters[int(r)%len(letters)])
			if payload.Len() >= 128 {
				break
			}
		}
		checkSQLLexicalUnits(t, payload.String())
	})
}

func TestSQLLexerModesAreExclusive(t *testing.T) {
	tokens := []string{"--", "#", "//", "/*", "*/", "\n", "'", "E'", "\"", "`", "[", "]", "$$", "\\", ";"}
	for _, driver := range []string{"mysql", "postgres", "sqlite", "clickhouse", "mssql"} {
		backend, err := registry.Lookup(driver)
		if err != nil {
			t.Fatal(err)
		}
		syntax := backend.Syntax()
		for _, a := range tokens {
			for _, b := range tokens {
				for _, c := range tokens {
					input := a + b + c
					var lex sqlLexState
					for i := 0; i < len(input); i++ {
						last, consumed := lex.consume(input, i, syntax)
						modes := 0
						for _, active := range []bool{lex.quote != 0, lex.dollar != "", lex.block > 0, lex.line} {
							if active {
								modes++
							}
						}
						if modes > 1 || lex.block < 0 || last < i || last > len(input) || (!consumed && (last != i || modes != 0)) {
							t.Fatalf("%s at %d of %q: state %+v, last %d, consumed %v", driver, i, input, lex, last, consumed)
						}
						i = last
					}
				}
			}
		}
	}
}

func TestSQLLexicalUnitsBounded(t *testing.T) {
	// Enumerate every payload of length up to four in this alphabet. The
	// surrounding syntax fixes which semicolons are actual statement breaks.
	for words := []string{""}; len(words[0]) <= 4; {
		var next []string
		for _, word := range words {
			checkSQLLexicalUnits(t, word)
			for _, char := range "x;\n" {
				next = append(next, word+string(char))
			}
		}
		words = next
	}
}

func checkSQLLexicalUnits(t *testing.T, payload string) {
	t.Helper()
	tests := []struct {
		driver, prefix, open, close, suffix, prompt string
	}{
		{"mysql", "", "/*!50000 SELECT ", " */", "", "/*> "},
		{"mysql", "SELECT ", "'", "'", "", "'> "},
		{"postgres", "", "/* outer /* inner ", " */ ; */", "\nSELECT 1", "/*> "},
		{"clickhouse", "", "/* outer /* inner ", " */ ; */", "\nSELECT 1", "/*> "},
		{"postgres", "SELECT ", "$tag$", "$tag$", "", "$$> "},
		{"postgres", "SELECT ", "E'", "'", "", "'> "},
		{"sqlite", "SELECT ", "[", "]", "", "]> "},
		{"redis", "SET key ", "\"", "\"", "", "\"> "},
	}
	for _, tt := range tests {
		head, separator := "SELECT 0", ";"
		if tt.driver == "redis" {
			head, separator = "PING", "\n"
		}
		open := tt.prefix + tt.open + payload
		closed := open + tt.close + tt.suffix
		done, rest, err := splitSQL(head+separator+open, tt.driver)
		if err == nil || !slices.Equal(done, []string{head}) || rest != strings.TrimSpace(open) {
			t.Fatalf("%s: unclosed %q split into %q + %q, error %v", tt.driver, open, done, rest, err)
		}
		if prompt := secondaryPrompt(open, tt.driver); prompt != tt.prompt {
			t.Fatalf("%s: prompt for %q is %q, want %q", tt.driver, open, prompt, tt.prompt)
		}
		done, rest, err = splitSQL(head+separator+closed+separator, tt.driver)
		if err != nil || !slices.Equal(done, []string{head, closed}) || rest != "" {
			t.Fatalf("%s: closed %q split into %q + %q, error %v", tt.driver, closed, done, rest, err)
		}
	}
}

func TestDelimiterDirectiveAfterComments(t *testing.T) {
	const last = "SELECT 3"
	for _, indent := range []string{"", " \t", "\u00a0", "\r", "  \r\t", strings.Repeat(" \t", 2048) + "\u00a0"} {
		for _, newDelim := range []string{"@", "//", "$$"} {
			directive := indent + "dElImItEr " + newDelim
			input := "/* HEADER */\n" + directive + "\nSELECT ';';" + newDelim +
				"\nDELIMITER ;\n" + last + ";"
			got, rest, delimiter, err := splitSQLWithDelimiter(input, "mysql", ";")
			if err != nil || rest != "" || delimiter != ";" || !slices.Equal(got, []string{"SELECT ';';", last}) {
				t.Fatalf("split after %q into %q + %q, delimiter %q, error %v", directive, got, rest, delimiter, err)
			}
		}
	}
}
