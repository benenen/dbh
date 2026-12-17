package dbh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/benenen/dbh/internal/database"
	"github.com/benenen/dbh/internal/database/registry"

	"github.com/reeflective/readline"
	"github.com/reeflective/readline/inputrc"
)

func historyPath(s Store, name string) string { return filepath.Join(s.Dir, "history", name+".jsonl") }
func decodeHistory(b []byte) (string, error) {
	var q string
	err := json.Unmarshal(b, &q)
	return q, err
}
func saveHistory(s Store, name, q string) error {
	return updateHistory(s, name, func(entries []string) []string {
		return retainHistory(append(entries, q), s.HistoryLimit)
	})
}

type completer struct {
	words, databases, tables, snippets []string
	columns                            map[string][]string
	snippetVars                        map[string][]string
	syntax                             database.Syntax
}

func (c *completer) refreshSnippets(store Store) {
	snippets, err := store.loadSnippets()
	if err != nil {
		c.snippets = nil
		c.snippetVars = nil
		return
	}
	names := make([]string, 0, len(snippets))
	vars := make(map[string][]string, len(snippets))
	for name, sn := range snippets {
		names = append(names, name)
		if v := snippetVarNames(sn.Query); len(v) > 0 {
			vars[name] = v
		}
	}
	sort.Strings(names)
	c.snippets = names
	c.snippetVars = vars
}

func (c *completer) snippetVarCandidates(name string, assigned []string, prefix string) ([]string, string) {
	if strings.Contains(prefix, "=") {
		return nil, ""
	}
	vars := c.snippetVars[name]
	if len(vars) == 0 {
		return nil, ""
	}
	used := make(map[string]bool, len(assigned))
	for _, item := range assigned {
		if k, _, ok := strings.Cut(item, "="); ok {
			used[k] = true
		}
	}
	var remaining []string
	for _, v := range vars {
		if !used[v] {
			remaining = append(remaining, v+"=")
		}
	}
	return matching(remaining, prefix), prefix
}

func cursorParenDepth(tokens []sqlToken) int {
	depth := 0
	for _, t := range tokens {
		if t.text == "(" {
			depth = t.depth + 1
		} else {
			depth = t.depth
		}
	}
	return depth
}

func mergeCandidateLists(lists ...[]string) []string {
	normalize := func(s string) string {
		if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '`' && s[len(s)-1] == '`')) {
			s = s[1 : len(s)-1]
		}
		return strings.ToLower(s)
	}
	seen := make(map[string]bool)
	var out []string
	for _, list := range lists {
		for _, item := range list {
			k := normalize(item)
			if !seen[k] {
				seen[k] = true
				out = append(out, item)
			}
		}
	}
	return out
}

func (c *completer) candidates(line []rune, pos int) ([]string, string) {
	if pos < 0 || pos > len(line) {
		return nil, ""
	}
	currentLineFull := string(line[:pos])
	currentLineTrimmed := strings.TrimLeft(currentLineFull[strings.LastIndex(currentLineFull, "\n")+1:], " \t")
	if rest, found := strings.CutPrefix(currentLineTrimmed, `\snippet`); found && rest != "" && (rest[0] == ' ' || rest[0] == '\t') {
		arg := strings.TrimLeft(rest, " \t")
		if !strings.ContainsAny(arg, " \t") {
			return matching([]string{"list", "show", "save", "run", "rm"}, arg), arg
		}
		hasTrailingSpace := strings.HasSuffix(arg, " ") || strings.HasSuffix(arg, "\t")
		fields := strings.Fields(arg)
		if len(fields) == 1 || (len(fields) == 2 && !hasTrailingSpace) {
			sub := fields[0]
			if sub == "show" || sub == "run" || sub == "rm" || sub == "remove" {
				prefix := ""
				if len(fields) == 2 {
					prefix = fields[1]
				}
				return matching(c.snippets, prefix), prefix
			}
		}
		if len(fields) >= 2 && fields[0] == "run" && (len(fields) > 2 || hasTrailingSpace) {
			prefix := ""
			assigned := fields[2:]
			if !hasTrailingSpace {
				prefix = fields[len(fields)-1]
				assigned = fields[2 : len(fields)-1]
			}
			return c.snippetVarCandidates(fields[1], assigned, prefix)
		}
		return nil, ""
	}
	if rest, found := strings.CutPrefix(currentLineTrimmed, `\run`); found && rest != "" && (rest[0] == ' ' || rest[0] == '\t') {
		arg := strings.TrimLeft(rest, " \t")
		hasTrailingSpace := strings.HasSuffix(arg, " ") || strings.HasSuffix(arg, "\t")
		fields := strings.Fields(arg)
		if len(fields) == 0 || (len(fields) == 1 && !hasTrailingSpace) {
			return matching(c.snippets, arg), arg
		}
		prefix := ""
		assigned := fields[1:]
		if !hasTrailingSpace {
			prefix = fields[len(fields)-1]
			assigned = fields[1 : len(fields)-1]
		}
		return c.snippetVarCandidates(fields[0], assigned, prefix)
	}
	if rest, found := strings.CutPrefix(currentLineTrimmed, `\explain`); found && rest != "" && (rest[0] == ' ' || rest[0] == '\t') {
		arg := strings.TrimLeft(rest, " \t")
		if !strings.ContainsAny(arg, " \t") {
			if arg == "" {
				return []string{"analyze"}, ""
			}
			sqlWords, sqlPrefix := c.candidates([]rune(arg), len([]rune(arg)))
			if len(matching([]string{"analyze"}, arg)) > 0 {
				return mergeCandidateLists([]string{"analyze"}, sqlWords), arg
			}
			return sqlWords, sqlPrefix
		}
		fields := strings.Fields(arg)
		sqlPart := arg
		if len(fields) > 0 && strings.EqualFold(fields[0], "analyze") {
			sqlPart = strings.TrimLeft(arg[len(fields[0]):], " \t")
		}
		return c.candidates([]rune(sqlPart), len([]rune(sqlPart)))
	}
	if command, name, ok := commandArgument(line[:pos]); ok {
		// List all valid values as soon as the command argument starts.
		if command == `\i` || command == `\source` || command == `\o` || command == `\out` {
			return completeFilePath(name), name
		}
		names := c.tables
		switch command {
		case `\use`, `\database`:
			names = c.databases
		case `\format`:
			names = []string{"table", "csv", "json", "tsv"}
		case `\pager`:
			names = []string{"auto", "on", "off"}
		case `\truncate`:
			names = []string{"off", "0", "80", "200", "500"}
		case `\limit`:
			names = []string{"off", "0", "100", "500", "1000", "5000"}
		case `\timeout`:
			names = []string{"5s", "15s", "30s", "1m", "5m"}
		}
		return matching(names, name), name
	}
	// A shell command with no matching argument completer must not offer SQL words.
	currentLine := string(line[:pos])
	currentLine = strings.TrimLeft(currentLine[strings.LastIndex(currentLine, "\n")+1:], " \t")
	if strings.HasPrefix(currentLine, `\`) && strings.ContainsAny(currentLine, " \t") {
		return nil, ""
	}
	start := pos
	for start > 0 && (isIdentifier(line[start-1]) || line[start-1] == '\\' || ((c.syntax.HTTPCommands || c.syntax.LineCommands) && (line[start-1] == '/' || line[start-1] == '-'))) {
		start--
	}
	prefix := string(line[start:pos])
	jsonMode := c.syntax.JSONCommands && strings.HasPrefix(strings.TrimSpace(string(line)), "{")
	sqlMode := !jsonMode && !c.syntax.LineCommands && !c.syntax.HTTPCommands && !strings.HasPrefix(prefix, `\`)
	var before []sqlToken
	if sqlMode {
		before = contextTokens(string(line[:start]), c.syntax)
		if tableContext(before) {
			matches := matching(c.tables, prefix)
			for i := range matches {
				matches[i] = completionIdentifier(matches[i], c.syntax)
			}
			return matches, prefix
		}
		if dot := strings.LastIndex(prefix, "."); dot >= 0 {
			qualifier, fragment := prefix[:dot], prefix[dot+1:]
			cols := c.aliasColumns(string(line), qualifier, cursorParenDepth(before))
			matches := matching(cols, fragment)
			for i := range matches {
				matches[i] = qualifier + "." + completionIdentifier(matches[i], c.syntax)
			}
			return matches, prefix
		}
		if start > 0 && unicode.IsSpace(line[start-1]) {
			if ctxWords := clauseContinuationWords(before); len(ctxWords) > 0 {
				matches := matching(ctxWords, prefix)
				if prefix == "" || len(matches) > 0 {
					return matches, prefix
				}
			}
			if dirWords := orderByContextWords(before); len(dirWords) > 0 {
				matches := matching(dirWords, prefix)
				if prefix == "" || len(matches) > 0 {
					return matches, prefix
				}
			}
		}
	}
	if prefix == "" {
		return nil, ""
	}
	words := c.words
	if !strings.HasPrefix(prefix, `\`) {
		words = nil
		for _, word := range c.words {
			if !strings.HasPrefix(word, `\`) {
				words = append(words, word)
			}
		}
	}
	general := matching(words, prefix)
	if sqlMode {
		scopedMatches := matching(c.scopedColumns(string(line), cursorParenDepth(before)), prefix)
		if columnExpressionContext(before) {
			colMatches := matching(c.allColumns(), prefix)
			return mergeCandidateLists(scopedMatches, colMatches, general), prefix
		}
		if len(scopedMatches) > 0 {
			return mergeCandidateLists(scopedMatches, general), prefix
		}
	}
	return general, prefix
}

func matching(words []string, text string) []string {
	results := []string{}
	var contains []string
	match := strings.ToLower(text)
	for _, word := range words {
		lower := strings.ToLower(word)
		if strings.HasPrefix(lower, match) {
			results = append(results, word)
		} else if strings.Contains(lower, match) {
			contains = append(contains, word)
		}
	}
	return append(results, contains...)
}

func matchFilter(value, pattern string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return true
	}
	lowerValue := strings.ToLower(value)
	lowerPattern := strings.ToLower(pattern)
	if strings.ContainsAny(lowerPattern, "*?") {
		return wildcardMatch(lowerValue, lowerPattern)
	}
	return strings.Contains(lowerValue, lowerPattern)
}

// wildcardMatch matches s against pattern where '*' matches zero or more runes
// (including '/', '.', and newlines) and '?' matches any single rune.
func wildcardMatch(s, pattern string) bool {
	// A trailing literal must match at the end. Strip it once so a star
	// cannot force a retry of the entire suffix at every position.
	end := strings.LastIndexAny(pattern, "*?") + 1
	var ok bool
	s, ok = strings.CutSuffix(s, pattern[end:])
	if !ok {
		return false
	}
	pattern = pattern[:end]
	if pattern == "*" {
		return true
	}
	sr := []rune(s)
	pr := []rune(pattern)
	si, pi := 0, 0
	star, match := -1, 0
	for si < len(sr) {
		if pi < len(pr) && pr[pi] == '*' {
			star, match = pi, si
			pi++
		} else if pi < len(pr) && (pr[pi] == '?' || pr[pi] == sr[si]) {
			si++
			pi++
		} else if star != -1 {
			pi = star + 1
			match++
			si = match
		} else {
			return false
		}
	}
	for pi < len(pr) && pr[pi] == '*' {
		pi++
	}
	return pi == len(pr)
}

func filterList(items []string, pattern string) []string {
	if strings.TrimSpace(pattern) == "" {
		return items
	}
	var out []string
	for _, item := range items {
		if matchFilter(item, pattern) {
			out = append(out, item)
		}
	}
	return out
}

// commandArgument returns the first argument of a supported shell command on
// the current line.
func commandArgument(line []rune) (command, name string, ok bool) {
	text := string(line)
	text = strings.TrimLeft(text[strings.LastIndex(text, "\n")+1:], " \t")
	for _, command := range []string{`\use`, `\database`, `\tables`, `\describe`, `\indexes`, `\ddl`, `\format`, `\pager`, `\truncate`, `\limit`, `\timeout`, `\i`, `\source`, `\o`, `\out`} {
		rest, found := strings.CutPrefix(text, command)
		if !found || rest == "" || (rest[0] != ' ' && rest[0] != '\t') {
			continue
		}
		name := strings.TrimLeft(rest, " \t")
		if strings.ContainsAny(name, " \t") {
			return "", "", false
		}
		return command, name, true
	}
	return "", "", false
}

func completeFilePath(raw string) []string {
	sep := string(os.PathSeparator)
	dirPrefix, base := "", raw
	if idx := strings.LastIndexAny(raw, `/\`); idx >= 0 {
		dirPrefix, base = raw[:idx+1], raw[idx+1:]
	}
	readDir := dirPrefix
	switch {
	case readDir == "":
		readDir = "."
	case readDir == "~/" || readDir == `~\`:
		home, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		readDir = home
	case strings.HasPrefix(readDir, "~/") || strings.HasPrefix(readDir, `~\`):
		home, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		readDir = filepath.Join(home, readDir[2:])
	}
	entries, err := os.ReadDir(readDir)
	if err != nil {
		return nil
	}
	showHidden := strings.HasPrefix(base, ".")
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		if entry.IsDir() {
			name += sep
		}
		names = append(names, name)
	}
	matches := matching(names, base)
	if len(matches) > 200 {
		matches = matches[:200]
	}
	for i := range matches {
		matches[i] = dirPrefix + matches[i]
	}
	return matches
}

func unique(words []string) []string {
	sort.Strings(words)
	var result []string
	for _, w := range words {
		if len(result) == 0 || result[len(result)-1] != w {
			result = append(result, w)
		}
	}
	return result
}

func (c *completer) complete(line []rune, pos int) readline.Completions {
	words, prefix := c.candidates(line, pos)
	comps := readline.CompleteValues(words...).PreserveEscapes().NoFilter().NoSort()
	comps.PREFIX = prefix
	return comps
}

// completionAllowed uses the SQL scanner to suppress suggestions in literals and
// comments. A synthetic semicolon is consumed only outside a line comment.
func completionAllowed(input, driver string) bool {
	backend, err := registry.Lookup(driver)
	if err != nil {
		return false
	}
	if (backend.Syntax().JSONCommands && strings.HasPrefix(strings.TrimSpace(input), "{")) || backend.Syntax().HTTPCommands {
		return true
	}
	if backend.Syntax().LineCommands {
		_, _, err := splitSQL(input, driver)
		return err == nil
	}
	_, rest, err := splitSQL(input+";", driver)
	return err == nil && rest == ""
}

// The editor automatically saves each accepted input line. SQL history must instead
// contain complete statements, so Write is a no-op and the shell appends after parsing.
type sqlHistory struct{ entries []string }

func (h *sqlHistory) Write(string) (int, error) { return len(h.entries), nil }
func (h *sqlHistory) GetLine(pos int) (string, error) {
	if pos < 0 || pos >= len(h.entries) {
		return "", fmt.Errorf("history position out of range")
	}
	return h.entries[pos], nil
}
func (h *sqlHistory) Len() int  { return len(h.entries) }
func (h *sqlHistory) Dump() any { return h.entries }

var keywords = strings.Fields(`SELECT FROM WHERE INSERT INTO VALUES UPDATE SET DELETE CREATE TABLE ALTER DROP JOIN LEFT RIGHT INNER OUTER CROSS FULL NATURAL USING ON AS AND OR NOT NULL IS IN EXISTS LIKE ILIKE BETWEEN GROUP BY ORDER ASC DESC NULLS HAVING LIMIT OFFSET DISTINCT UNION ALL WITH RECURSIVE INTERSECT EXCEPT RETURNING EXPLAIN BEGIN COMMIT ROLLBACK CASE WHEN THEN ELSE END COUNT SUM AVG MIN MAX COALESCE CAST TRUE FALSE PRIMARY KEY REFERENCES INDEX VIEW DEFAULT UNIQUE CHECK CONSTRAINT FOREIGN CASCADE RESTRICT IF REPLACE TRUNCATE CONFLICT DO NOTHING FETCH FOR COLLATE OVER PARTITION WINDOW SHOW DESCRIBE PRAGMA`)

var shellCommands = []string{
	`\help`, `\q`, `\quit`, `\database`, `\use`, `\tables`, `\describe`, `\indexes`, `\ddl`,
	`\history`, `\refresh`, `\clear`, `\format`, `\pager`, `\truncate`, `\limit`, `\timeout`,
	`\reconnect`, `\o`, `\out`, `\i`, `\source`, `\e`, `\edit`, `\watch`, `\explain`, `\x`,
	`\run`, `\snippet`,
}

func suggestShellCommand(input string) string {
	if !strings.HasPrefix(input, `\`) || len(input) < 2 {
		return ""
	}
	lower := strings.ToLower(input)
	bestPrefix := ""
	for _, cmd := range shellCommands {
		if strings.HasPrefix(strings.ToLower(cmd), lower) {
			if bestPrefix == "" || len(cmd) < len(bestPrefix) || (len(cmd) == len(bestPrefix) && cmd < bestPrefix) {
				bestPrefix = cmd
			}
		}
	}
	if bestPrefix != "" {
		return bestPrefix
	}
	body := []rune(lower[1:])
	bestCmd := ""
	bestDist := 3
	for _, cmd := range shellCommands {
		target := []rune(strings.ToLower(cmd[1:]))
		dist := runeEditDistance(body, target)
		if dist <= 2 && dist < len(target) {
			if bestCmd == "" || dist < bestDist || (dist == bestDist && cmd < bestCmd) {
				bestCmd = cmd
				bestDist = dist
			}
		}
	}
	return bestCmd
}

func runeEditDistance(a, b []rune) int {
	if len(a) == 0 {
		return len(b)
	}
	if len(b) == 0 {
		return len(a)
	}
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		curr[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			curr[j] = min(prev[j]+1, min(curr[j-1]+1, prev[j-1]+cost))
		}
		prev, curr = curr, prev
	}
	return prev[len(b)]
}

func (c *completer) refresh(ctx context.Context, s *Session) error {
	c.syntax = s.backend.Syntax()
	c.columns = make(map[string][]string)
	words := append([]string{}, keywords...)
	if native := s.backend.Syntax().CompletionWords; len(native) > 0 {
		words = append([]string{}, native...)
	}
	words = append(words, shellCommands...)
	// SQLite has no database list; \use then offers no candidates.
	c.databases, _ = s.Databases(ctx)
	tables, err := s.Tables(ctx)
	if err != nil {
		c.words, c.tables = words, nil
		return err
	}
	var names []string
	// One query per table is slow on large schemas over high-latency links.
	var columns []string
	batched := false
	if backend, ok := s.backend.(database.TableColumns); ok {
		schemaCtx, cancel := context.WithTimeout(ctx, s.Timeout)
		schema, err := backend.TableColumns(schemaCtx, s.Conn)
		cancel()
		if err == nil {
			c.columns, batched = schema, true
			for _, cols := range schema {
				columns = append(columns, cols...)
			}
		}
	} else {
		var err error
		columns, batched, err = s.ColumnNames(ctx)
		batched = batched && err == nil
	}
	words = append(words, columns...)
	for _, table := range tables {
		names = append(names, table)
		if p := strings.SplitN(table, ".", 2); len(p) == 2 {
			names = append(names, p[1])
		}
		if batched {
			continue
		}
		cols, err := s.Columns(ctx, table)
		if err != nil {
			continue
		}
		c.columns[table] = cols
		words = append(words, cols...)
	}
	c.tables = unique(names)
	c.words = unique(append(words, names...))
	return nil
}

const shellHelp = `SQL ends with ; and may span multiple lines. Suggestions appear as you type.
Paste keeps the entire block editable; press Enter to execute complete SQL.
Alt-Enter inserts a newline. Up/Down move within multi-line input.
Tab or Down (suggestions on the last line) selects keywords/tables/columns; arrows
move in the menu, Enter confirms the candidate, Shift-Tab selects the previous.
Up/Down recall SQL; Ctrl-R searches history; Right accepts a history suggestion.
Ctrl-C clears input; Ctrl-D exits.
\help               Show help
\q                  Exit
\database [PATTERN] List databases, schemas, buckets, or keyspaces
\use DATABASE       Switch database (also accepts USE DATABASE;)
\tables [PATTERN]   List tables/views
\describe TABLE     Show column details and indexes
\indexes TABLE      List indexes
\ddl TABLE          Show CREATE DDL for a table or view
\history [PATTERN]  Show SQL history
\refresh            Refresh schema completion (use after DDL)
\clear              Clear pending query
\format [table|csv|json|tsv]  Show or change output format
\pager auto|on|off  Browse tables interactively (auto prefers pager, falls back if unsupported)
\truncate [N|off]   Limit cell display width (table defaults to 200)
\limit [N|off]      Limit rows returned per query (defaults to 1000; 0/off for unlimited)
\timeout [DUR]      Show or set query timeout (e.g. 30s, 5m)
\reconnect          Reconnect the current session and restore database
\o [FILE]           Redirect query output to FILE (no arg restores stdout)
\i FILE             Execute SQL/commands from FILE in current session
\e                  Edit pending or last query in $EDITOR
\watch [SEC]        Repeat last query every SEC seconds (default 2s; Ctrl-C stops)
\explain [analyze] SQL  Show query execution plan
\x                  Toggle expanded vertical table display
\run SNIPPET [k=v]  Execute a saved snippet (with optional {{k}} vars)
\snippet [CMD]      Manage snippets (list, show, save, run, rm)
`

const defaultShellMaxRows = 1000

func acceptSQLInput(line, driver string) bool {
	return acceptSQLInputWithDelimiter(line, driver, ";")
}

func acceptSQLInputWithDelimiter(line, driver, delimiter string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || (strings.HasPrefix(trimmed, `\`) && !strings.Contains(trimmed, "\n")) {
		return true
	}
	if fields := strings.Fields(trimmed); len(fields) == 2 && strings.EqualFold(fields[0], "DELIMITER") && !strings.Contains(trimmed, "\n") {
		return true
	}
	if backend, err := registry.Lookup(driver); err == nil {
		if backend.Syntax().JSONCommands && json.Valid([]byte(trimmed)) {
			return true
		}
		if backend.Syntax().HTTPCommands && acceptHTTPInput(trimmed) {
			return true
		}
	}
	statements, rest, _, err := splitSQLWithDelimiter(line, driver, delimiter)
	if backend, lookupErr := registry.Lookup(driver); lookupErr == nil && backend.Syntax().LineCommands {
		// Enter runs every complete line, unless a quoted argument is still open.
		return err == nil
	}
	return err == nil && len(statements) > 0 && stripComments(rest, driver) == ""
}

func acceptHTTPInput(trimmed string) bool {
	if strings.HasSuffix(trimmed, ";") {
		return true
	}
	fields := strings.Fields(trimmed)
	if len(fields) < 2 {
		return false
	}
	switch strings.ToUpper(fields[0]) {
	case "GET", "POST", "PUT", "DELETE", "HEAD", "PATCH":
	default:
		return false
	}
	rest := strings.TrimSpace(trimmed[len(fields[0]):])
	// Find end of path token.
	idx := strings.IndexAny(rest, " \t\r\n")
	if idx < 0 {
		return true
	}
	body := strings.TrimSpace(rest[idx:])
	return body == "" || json.Valid([]byte(body))
}

func shell(ctx context.Context, s *Session, p Profile, store Store, format string, noHistory bool, out, errOut io.Writer) error {
	s.AuditStore = &store
	s.Stats = true
	s.Notice = errOut
	sessionDelimiter := ";"
	tx := &txTracker{}
	c := &completer{}
	if err := c.refresh(ctx, s); err != nil {
		_, _ = fmt.Fprintln(errOut, "Schema completion unavailable:", err)
	}
	c.refreshSnippets(store)
	entries := []string{}
	if !noHistory {
		if err := store.prepare(); err != nil {
			return err
		}
		var err error
		entries, err = readHistory(store, p.Name)
		if err != nil {
			return err
		}
	}
	history := &sqlHistory{entries: entries}
	rl := readline.NewShell()
	rl.Config.Vars["enable-bracketed-paste"] = true
	rl.Config.Vars["multiline-column"] = true
	rl.Config.Vars["autocomplete"] = true
	rl.Config.Vars["completion-ignore-case"] = true
	rl.Config.Vars["history-autosuggest"] = !noHistory
	rl.Config.Vars["cursor-position-probe"] = false
	var lastQuery string
	var outFile *os.File
	var outFilePath string
	defer func() {
		if outFile != nil {
			_ = outFile.Close()
		}
	}()
	activeOut := func() io.Writer {
		if outFile != nil {
			return outFile
		}
		return out
	}
	pagerMode := "auto"
	updatePager := func() {
		if pagerMode == "off" {
			s.Pager = nil
			return
		}
		s.Pager = func(req pagerRequest) (bool, error) {
			if !shouldUsePager(pagerMode, activeOut(), req.columns, req.rows) {
				return false, nil
			}
			if req.refresh != nil {
				baseRefresh := req.refresh
				req.refresh = func() (pagerSnapshot, error) {
					snap, err := baseRefresh()
					if err != nil && isBrokenConnectionError(err) && !tx.active() {
						if recErr := s.Reconnect(ctx, p); recErr == nil {
							tx.reset()
							return baseRefresh()
						}
					}
					return snap, err
				}
			}
			if err := runTablePager(req); err != nil {
				if errors.Is(err, errPagerUnsupported) {
					return false, nil
				}
				return false, err
			}
			return true, nil
		}
	}
	updatePager()
	pendingSearchLine := ""
	rl.Keymap.Register(map[string]func(){
		"dbh-newline": func() {
			rl.Line().Insert(rl.Cursor().Pos(), '\n')
			rl.Cursor().Inc()
		},
		// Enter in the menu confirms the candidate; a second Enter accepts the line.
		"dbh-accept-candidate": rl.AcceptCompletion,
		// Down selects visible candidates on the last line; elsewhere it keeps
		// moving within multi-line input.
		"dbh-down": func() {
			line, pos := *rl.Line(), rl.Cursor().Pos()
			if rl.CompletionsVisible() && !strings.ContainsRune(string(line[min(pos, len(line)):]), '\n') {
				rl.Keymap.Commands()["menu-complete"]()
				return
			}
			rl.Keymap.Commands()["down-line-or-history"]()
		},
		"dbh-interrupt": func() {
			// Drop virtual completion/search buffers before accepting the interrupt.
			rl.Keymap.Commands()["abort"]()
			rl.Display.AcceptLine()
			rl.History.Accept(false, false, readline.ErrInterrupt)
		},
		"dbh-fuzzy-history": func() {
			pendingSearchLine = string(*rl.Line())
			rl.Keymap.Commands()["abort"]()
			rl.Display.AcceptLine()
			rl.History.Accept(false, false, errFuzzyHistory)
		},
	})
	for _, keymap := range []string{"emacs", "menu-select", "isearch"} {
		if err := rl.Config.Bind(keymap, "\x03", "dbh-interrupt", false); err != nil {
			return err
		}
	}
	for _, keymap := range []string{"emacs", "menu-select"} {
		if err := rl.Config.Bind(keymap, "\x12", "dbh-fuzzy-history", false); err != nil {
			return err
		}
	}
	// The default "complete" command hides the menu after Tab; menu-complete
	// keeps as-you-type candidates visible for subsequent SQL words.
	if err := rl.Config.Bind("emacs", "\t", "menu-complete", false); err != nil {
		return err
	}
	if err := rl.Config.Bind("emacs", "\x1b[Z", "menu-complete-backward", false); err != nil {
		return err
	}
	if err := rl.Config.Bind("menu-select", "\r", "dbh-accept-candidate", false); err != nil {
		return err
	}
	for _, keymap := range []string{"emacs", "menu-select"} {
		// Both forms normalize to ESC+Enter. Override the meta form too,
		// otherwise the default self-insert binding takes precedence.
		for _, key := range []string{"\x1b\r", string(inputrc.Enmeta('\r'))} {
			if err := rl.Config.Bind(keymap, key, "dbh-newline", false); err != nil {
				return err
			}
		}
	}
	for key, action := range map[string]string{
		inputrc.Unescape(`\M-[A`): "up-line-or-history",
		inputrc.Unescape(`\M-[B`): "dbh-down",
	} {
		if err := rl.Config.Bind("emacs", key, action, false); err != nil {
			return err
		}
	}
	rl.History.Add("SQL history", history)
	resume := ""
	rl.AcceptMultiline = func(line []rune) bool {
		text := string(line)
		start := strings.LastIndex(text, "\n") + 1
		last := strings.TrimSpace(text[start:])
		if strings.HasPrefix(last, `\`) {
			// Commands can inspect the session while preserving unfinished SQL.
			// Do not interpret a command inside a literal or block comment.
			if _, _, err := splitSQL(text[:start], s.Driver); err == nil {
				resume = text[:start]
				if last == `\clear` || last == `\q` || last == `\quit` {
					resume = ""
				}
				rl.Line().Set([]rune(last)...)
				return true
			}
		}
		return acceptSQLInputWithDelimiter(text, s.Driver, sessionDelimiter)
	}
	color := os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
	if color && !s.backend.Syntax().JSONCommands && !s.backend.Syntax().LineCommands && !s.backend.Syntax().HTTPCommands {
		rl.SyntaxHighlighter = func(line []rune) string {
			return highlightSQL(line, s.backend.Syntax())
		}
	}
	rl.Prompt.Primary(func() string {
		label := p.Name
		if s.CurrentDatabase != "" {
			label += "/" + s.CurrentDatabase
		}
		var badges string
		if p.ReadOnly {
			badges += "[RO]"
		}
		if strings.EqualFold(p.Env, "prod") {
			badges += "[PROD]"
		}
		if tx.active() {
			badges += "[TX]"
		}
		if outFilePath != "" {
			badges += "[>" + filepath.Base(outFilePath) + "]"
		}
		if badges != "" {
			label += " " + badges
		}
		if color {
			if strings.EqualFold(p.Env, "prod") {
				return "\x1b[31m" + label + "> \x1b[0m"
			}
			return "\x1b[36m" + label + "> \x1b[0m"
		}
		return label + "> "
	})
	rl.Prompt.Secondary(func() string {
		promptText := secondaryPrompt(string(*rl.Line()), s.Driver)
		if color {
			return "\x1b[90m" + promptText + "\x1b[0m"
		}
		return promptText
	})
	rl.Completer = func(line []rune, pos int) readline.Completions {
		if pos < 0 || pos > len(line) {
			return readline.Completions{}
		}
		if !completionAllowed(string(line[:pos]), s.Driver) {
			return readline.Completions{}
		}
		return c.complete(line, pos)
	}
	_, _ = fmt.Fprintln(out, "Connected to", p.Name, "("+p.Driver+"). Type \\help for help.")
	if s.MaxRows > 0 {
		_, _ = fmt.Fprintf(out, "Row limit: %d (use \\limit off for unlimited).\n", s.MaxRows)
	}
	for {
		line, err := rl.Readline()
		if errors.Is(err, errFuzzyHistory) {
			selected, ok, deleted, pickErr := pickHistory(history.entries, pendingSearchLine)
			if pickErr != nil {
				_, _ = fmt.Fprintln(errOut, "History search:", pickErr)
			}
			if len(deleted) > 0 {
				delSet := make(map[string]bool, len(deleted))
				for _, d := range deleted {
					delSet[d] = true
				}
				history.entries = removeHistoryEntries(history.entries, delSet)
				if !noHistory {
					if histErr := updateHistory(store, p.Name, func(entries []string) []string {
						return removeHistoryEntries(entries, delSet)
					}); histErr != nil {
						_, _ = fmt.Fprintln(errOut, "History:", histErr)
					}
				}
			}
			restore := pendingSearchLine
			if ok {
				restore = selected
			}
			pendingSearchLine = ""
			if restore != "" {
				rl.Line().Set([]rune(restore)...)
				rl.History.Accept(true, false, nil)
			}
			continue
		}
		if errors.Is(err, readline.ErrInterrupt) {
			continue
		}
		if errors.Is(err, io.EOF) {
			if strings.TrimSpace(line) != "" {
				_, _ = fmt.Fprintln(errOut, "Discarded unfinished SQL.")
			}
			if tx.active() {
				_, _ = fmt.Fprintln(errOut, "Warning: exiting with an active uncommitted transaction (changes may be rolled back).")
			}
			return nil
		}
		if err != nil {
			return err
		}
		line = cleanInput(line)
		if strings.HasPrefix(line, `\`) {
			fields := strings.Fields(line)
			switch fields[0] {
			case `\q`, `\quit`:
				if tx.active() {
					_, _ = fmt.Fprintln(errOut, "Warning: exiting with an active uncommitted transaction (changes may be rolled back).")
				}
				return nil
			case `\help`:
				help := shellHelp
				if s.backend.Syntax().HelpText != "" {
					help = s.backend.Syntax().HelpText + shellHelp[strings.Index(shellHelp, `\help`):]
				}
				_, _ = fmt.Fprint(out, help)
			case `\clear`:
			case `\use`:
				name, err := parseDatabaseName(strings.TrimSpace(line[len(fields[0]):]), s.backend.Syntax())
				if err != nil {
					_, _ = fmt.Fprintln(errOut, `Usage: \use DATABASE`)
					break
				}
				useErr, interrupted := executeWithAutoReconnect(ctx, s, p, tx, errOut, "Switching database", true, func(qCtx context.Context) error {
					return s.UseDatabase(qCtx, name)
				})
				if interrupted {
					_, _ = fmt.Fprintln(errOut, "Canceled.")
					break
				}
				if useErr != nil {
					_, _ = fmt.Fprintln(errOut, useErr)
					printBrokenConnectionHint(errOut, useErr, tx.active())
					break
				}
				_, _ = fmt.Fprintln(out, "Database changed to", name)
				refErr, refInterrupted := executeWithAutoReconnect(ctx, s, p, tx, errOut, "Refreshing schema", true, func(qCtx context.Context) error {
					return c.refresh(qCtx, s)
				})
				if refInterrupted {
					_, _ = fmt.Fprintln(errOut, "Schema refresh canceled.")
				} else if refErr != nil {
					_, _ = fmt.Fprintln(errOut, "Schema completion unavailable:", refErr)
					printBrokenConnectionHint(errOut, refErr, tx.active())
				}
			case `\refresh`:
				refErr, interrupted := executeWithAutoReconnect(ctx, s, p, tx, errOut, "Refreshing schema", true, func(qCtx context.Context) error {
					return c.refresh(qCtx, s)
				})
				if interrupted {
					_, _ = fmt.Fprintln(errOut, "Canceled.")
					break
				}
				if refErr != nil {
					_, _ = fmt.Fprintln(errOut, refErr)
					printBrokenConnectionHint(errOut, refErr, tx.active())
				}
				c.refreshSnippets(store)
			case `\database`, `\tables`:
				if len(fields) > 2 {
					_, _ = fmt.Fprintf(errOut, "Usage: %s [PATTERN]\n", fields[0])
					break
				}
				pattern := ""
				if len(fields) == 2 {
					pattern = fields[1]
				}
				var names []string
				metaErr, interrupted := executeWithAutoReconnect(ctx, s, p, tx, errOut, "Loading metadata", true, func(qCtx context.Context) error {
					var err error
					if fields[0] == `\database` {
						names, err = s.Databases(qCtx)
					} else {
						names, err = s.Tables(qCtx)
					}
					return err
				})
				if interrupted {
					_, _ = fmt.Fprintln(errOut, "Canceled.")
					break
				}
				if metaErr != nil {
					_, _ = fmt.Fprintln(errOut, metaErr)
					printBrokenConnectionHint(errOut, metaErr, tx.active())
				} else {
					for _, n := range filterList(names, pattern) {
						_, _ = fmt.Fprintln(out, n)
					}
				}
			case `\describe`, `\indexes`, `\ddl`:
				table := strings.TrimSpace(line[len(fields[0]):])
				if table == "" {
					_, _ = fmt.Fprintf(errOut, "Usage: %s TABLE\n", fields[0])
					break
				}
				metaErr, interrupted := executeWithAutoReconnect(ctx, s, p, tx, errOut, "Loading metadata", true, func(qCtx context.Context) error {
					switch fields[0] {
					case `\describe`:
						return s.Describe(qCtx, table, format, out)
					case `\ddl`:
						return s.DDL(qCtx, table, "raw", out)
					default:
						return s.Indexes(qCtx, table, format, out)
					}
				})
				if interrupted {
					_, _ = fmt.Fprintln(errOut, "Canceled.")
				} else if metaErr != nil {
					_, _ = fmt.Fprintln(errOut, metaErr)
					printBrokenConnectionHint(errOut, metaErr, tx.active())
				}
			case `\history`:
				pattern := strings.TrimSpace(line[len(fields[0]):])
				for i, q := range history.entries {
					if matchFilter(q, pattern) {
						_, _ = fmt.Fprintf(out, "%d  %s\n", i+1, q)
					}
				}
			case `\format`:
				if len(fields) == 1 {
					_, _ = fmt.Fprintln(out, "Format:", format)
				} else if len(fields) != 2 || !validFormat(fields[1]) {
					_, _ = fmt.Fprintln(errOut, `Usage: \format [table|csv|json|tsv]`)
				} else {
					format = fields[1]
				}
			case `\pager`:
				if len(fields) == 1 {
					_, _ = fmt.Fprintln(out, "Pager:", pagerMode)
				} else if len(fields) != 2 || !validPagerMode(fields[1]) {
					_, _ = fmt.Fprintln(errOut, `Usage: \pager auto|on|off`)
				} else {
					pagerMode = fields[1]
					updatePager()
				}
			case `\truncate`:
				if len(fields) == 1 {
					w := s.effectiveMaxCellWidth(format)
					if w == 0 {
						_, _ = fmt.Fprintln(out, "Truncate: off")
					} else {
						_, _ = fmt.Fprintf(out, "Truncate: %d\n", w)
					}
				} else if len(fields) != 2 {
					_, _ = fmt.Fprintln(errOut, `Usage: \truncate [N|off]`)
				} else if fields[1] == "off" || fields[1] == "0" {
					s.MaxCellWidth = 0
					s.MaxCellWidthSet = true
				} else if n, convErr := strconv.Atoi(fields[1]); convErr != nil || n < 0 {
					_, _ = fmt.Fprintln(errOut, `Usage: \truncate [N|off]`)
				} else {
					s.MaxCellWidth = n
					s.MaxCellWidthSet = true
				}
			case `\limit`:
				if len(fields) == 1 {
					if s.MaxRows <= 0 {
						_, _ = fmt.Fprintln(out, "Limit: off")
					} else {
						_, _ = fmt.Fprintf(out, "Limit: %d\n", s.MaxRows)
					}
				} else if len(fields) != 2 {
					_, _ = fmt.Fprintln(errOut, `Usage: \limit [N|off]`)
				} else if fields[1] == "off" || fields[1] == "0" {
					s.MaxRows = 0
				} else if n, convErr := strconv.Atoi(fields[1]); convErr != nil || n < 0 {
					_, _ = fmt.Fprintln(errOut, `Usage: \limit [N|off]`)
				} else {
					s.MaxRows = n
				}
			case `\x`:
				s.Expanded = !s.Expanded
				if s.Expanded {
					_, _ = fmt.Fprintln(out, "Expanded display is on.")
				} else {
					_, _ = fmt.Fprintln(out, "Expanded display is off.")
				}
			case `\run`:
				if len(fields) < 2 {
					_, _ = fmt.Fprintln(errOut, `Usage: \run SNIPPET [key=value ...]`)
					break
				}
				vars, varErr := parseShellVarAssignments(fields[2:])
				if varErr != nil {
					_, _ = fmt.Fprintln(errOut, varErr)
					break
				}
				snippets, snErr := store.loadSnippets()
				if snErr != nil {
					_, _ = fmt.Fprintln(errOut, snErr)
					break
				}
				sn, ok := snippets[fields[1]]
				if !ok {
					_, _ = fmt.Fprintf(errOut, "snippet %q does not exist\n", fields[1])
					break
				}
				rendered, tplErr := renderSnippetTemplate(sn.Query, vars)
				if tplErr != nil {
					_, _ = fmt.Fprintln(errOut, tplErr)
					break
				}
				stopSpinner := startSpinner(errOut, "Running query")
				s.BeforeOutput = stopSpinner
				execErr, interrupted := runInterruptible(ctx, func(qCtx context.Context) error {
					return s.Run(qCtx, rendered, format, activeOut())
				})
				stopSpinner()
				s.BeforeOutput = nil
				if interrupted {
					_, _ = fmt.Fprintln(errOut, "Query canceled.")
					break
				}
				if execErr != nil {
					label := "SQL error:"
					if syntax := s.backend.Syntax(); syntax.JSONCommands || syntax.LineCommands || syntax.HTTPCommands {
						label = "Command error:"
					}
					_, _ = fmt.Fprintln(errOut, label, execErr)
					printBrokenConnectionHint(errOut, execErr, tx.active())
				}
			case `\snippet`:
				sub := "list"
				if len(fields) >= 2 {
					sub = strings.ToLower(fields[1])
				}
				switch sub {
				case "list", "ls":
					snippets, snErr := store.loadSnippets()
					if snErr != nil {
						_, _ = fmt.Fprintln(errOut, snErr)
						break
					}
					if len(snippets) == 0 {
						_, _ = fmt.Fprintln(out, "No saved snippets.")
						break
					}
					var snNames []string
					for name := range snippets {
						snNames = append(snNames, name)
					}
					sort.Strings(snNames)
					for _, name := range snNames {
						sn := snippets[name]
						preview := strings.Join(strings.Fields(sn.Query), " ")
						if len(preview) > 60 {
							preview = preview[:57] + "..."
						}
						if sn.Description != "" {
							_, _ = fmt.Fprintf(out, "%s\t(%s)\t%s\n", sn.Name, sn.Description, preview)
						} else {
							_, _ = fmt.Fprintf(out, "%s\t%s\n", sn.Name, preview)
						}
					}
				case "show":
					if len(fields) != 3 {
						_, _ = fmt.Fprintln(errOut, `Usage: \snippet show NAME`)
						break
					}
					snippets, snErr := store.loadSnippets()
					if snErr != nil {
						_, _ = fmt.Fprintln(errOut, snErr)
						break
					}
					sn, ok := snippets[fields[2]]
					if !ok {
						_, _ = fmt.Fprintf(errOut, "snippet %q does not exist\n", fields[2])
						break
					}
					_, _ = fmt.Fprintln(out, sn.Query)
				case "save":
					if len(fields) < 3 {
						_, _ = fmt.Fprintln(errOut, `Usage: \snippet save NAME [DESCRIPTION...]`)
						break
					}
					name := fields[2]
					if !validName.MatchString(name) {
						_, _ = fmt.Fprintln(errOut, "name must contain letters, digits, dots, underscores or hyphens and start with a letter or digit")
						break
					}
					if strings.TrimSpace(lastQuery) == "" {
						_, _ = fmt.Fprintln(errOut, "no previous query to save")
						break
					}
					desc := ""
					if len(fields) > 3 {
						desc = strings.Join(fields[3:], " ")
					}
					if err := store.updateSnippets(func(m map[string]Snippet) error {
						m[name] = Snippet{Name: name, Query: strings.TrimSpace(lastQuery), Description: desc}
						return nil
					}); err != nil {
						_, _ = fmt.Fprintln(errOut, err)
						break
					}
					c.refreshSnippets(store)
					_, _ = fmt.Fprintf(out, "Saved snippet %s\n", name)
				case "rm", "remove":
					if len(fields) != 3 {
						_, _ = fmt.Fprintln(errOut, `Usage: \snippet rm NAME`)
						break
					}
					if err := store.updateSnippets(func(m map[string]Snippet) error {
						if _, ok := m[fields[2]]; !ok {
							return fmt.Errorf("snippet %q does not exist", fields[2])
						}
						delete(m, fields[2])
						return nil
					}); err != nil {
						_, _ = fmt.Fprintln(errOut, err)
						break
					}
					c.refreshSnippets(store)
					_, _ = fmt.Fprintf(out, "Removed snippet %s\n", fields[2])
				case "run":
					if len(fields) < 3 {
						_, _ = fmt.Fprintln(errOut, `Usage: \snippet run NAME [key=value ...]`)
						break
					}
					vars, varErr := parseShellVarAssignments(fields[3:])
					if varErr != nil {
						_, _ = fmt.Fprintln(errOut, varErr)
						break
					}
					snippets, snErr := store.loadSnippets()
					if snErr != nil {
						_, _ = fmt.Fprintln(errOut, snErr)
						break
					}
					sn, ok := snippets[fields[2]]
					if !ok {
						_, _ = fmt.Fprintf(errOut, "snippet %q does not exist\n", fields[2])
						break
					}
					rendered, tplErr := renderSnippetTemplate(sn.Query, vars)
					if tplErr != nil {
						_, _ = fmt.Fprintln(errOut, tplErr)
						break
					}
					stopSpinner := startSpinner(errOut, "Running query")
					s.BeforeOutput = stopSpinner
					execErr, interrupted := runInterruptible(ctx, func(qCtx context.Context) error {
						return s.Run(qCtx, rendered, format, activeOut())
					})
					stopSpinner()
					s.BeforeOutput = nil
					if interrupted {
						_, _ = fmt.Fprintln(errOut, "Query canceled.")
						break
					}
					if execErr != nil {
						label := "SQL error:"
						if syntax := s.backend.Syntax(); syntax.JSONCommands || syntax.LineCommands || syntax.HTTPCommands {
							label = "Command error:"
						}
						_, _ = fmt.Fprintln(errOut, label, execErr)
						printBrokenConnectionHint(errOut, execErr, tx.active())
					}
				default:
					_, _ = fmt.Fprintln(errOut, `Usage: \snippet [list|show|save|run|rm] ...`)
				}
			case `\reconnect`:
				stopSpinner := startSpinner(errOut, "Reconnecting")
				recErr, interrupted := runInterruptible(ctx, func(qCtx context.Context) error {
					return s.Reconnect(qCtx, p)
				})
				stopSpinner()
				if interrupted {
					_, _ = fmt.Fprintln(errOut, "Canceled.")
					break
				}
				if recErr != nil {
					_, _ = fmt.Fprintln(errOut, recErr)
					break
				}
				tx.reset()
				_, _ = fmt.Fprintln(out, "Reconnected to", p.Name)
				if err := c.refresh(ctx, s); err != nil {
					_, _ = fmt.Fprintln(errOut, "Schema completion unavailable:", err)
				}
			case `\timeout`:
				if len(fields) == 1 {
					_, _ = fmt.Fprintln(out, "Timeout:", s.Timeout)
				} else if len(fields) != 2 {
					_, _ = fmt.Fprintln(errOut, `Usage: \timeout [DURATION]`)
				} else if d, dErr := time.ParseDuration(fields[1]); dErr != nil || d <= 0 {
					_, _ = fmt.Fprintln(errOut, `Usage: \timeout [DURATION] (e.g. 30s, 5m)`)
				} else {
					s.Timeout = d
					_, _ = fmt.Fprintln(out, "Timeout:", s.Timeout)
				}
			case `\o`, `\out`:
				if len(fields) == 1 {
					if outFile != nil {
						_ = outFile.Close()
						outFile = nil
						_, _ = fmt.Fprintln(out, "Output restored to terminal (closed", outFilePath+")")
						outFilePath = ""
					} else {
						_, _ = fmt.Fprintln(out, "Output: terminal")
					}
				} else {
					targetPath := strings.TrimSpace(line[len(fields[0]):])
					f, openErr := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
					if openErr != nil {
						_, _ = fmt.Fprintln(errOut, openErr)
						break
					}
					if outFile != nil {
						_ = outFile.Close()
					}
					outFile = f
					outFilePath = targetPath
					_, _ = fmt.Fprintln(out, "Output redirected to", outFilePath)
				}
			case `\i`, `\source`:
				srcPath := strings.TrimSpace(line[len(fields[0]):])
				if srcPath == "" {
					_, _ = fmt.Fprintf(errOut, "Usage: %s FILE\n", fields[0])
					break
				}
				raw, readErr := os.ReadFile(srcPath)
				if readErr != nil {
					_, _ = fmt.Fprintln(errOut, readErr)
					break
				}
				stmts, rem, splitErr := splitSQL(string(raw), s.Driver)
				if splitErr != nil {
					_, _ = fmt.Fprintln(errOut, splitErr)
					break
				}
				if strings.TrimSpace(rem) != "" {
					stmts = append(stmts, rem)
				}
				needsRefresh := false
				for _, stmt := range stmts {
					prevDB := s.CurrentDatabase
					stopSpinner := startSpinner(errOut, "Running query")
					s.BeforeOutput = stopSpinner
					execErr, interrupted := runInterruptible(ctx, func(qCtx context.Context) error {
						return s.Execute(qCtx, stmt, format, activeOut())
					})
					stopSpinner()
					s.BeforeOutput = nil
					if interrupted {
						_, _ = fmt.Fprintln(errOut, "Query canceled.")
						break
					}
					if execErr != nil {
						_, _ = fmt.Fprintln(errOut, "SQL error:", execErr)
						printBrokenConnectionHint(errOut, execErr, tx.active())
						break
					}
					tx.observe(stmt, s.syntax())
					if _, use, _ := parseUseDatabase(stmt, s.backend.Syntax()); use || s.CurrentDatabase != prevDB || isDDLStatement(stmt, s.backend.Syntax()) {
						needsRefresh = true
					}
				}
				if needsRefresh {
					if err := c.refresh(ctx, s); err != nil {
						_, _ = fmt.Fprintln(errOut, "Schema completion unavailable:", err)
					}
				}
			case `\e`, `\edit`:
				seed := strings.TrimSpace(resume)
				if seed == "" {
					seed = lastQuery
				}
				edited, edErr := openExternalEditor(seed)
				if edErr != nil {
					_, _ = fmt.Fprintln(errOut, "Editor:", edErr)
					break
				}
				resume = edited
			case `\watch`:
				if strings.TrimSpace(lastQuery) == "" {
					_, _ = fmt.Fprintln(errOut, "No previous query to watch.")
					break
				}
				interval := 2 * time.Second
				if len(fields) == 2 {
					if d, dErr := time.ParseDuration(fields[1]); dErr == nil && d > 0 {
						interval = d
					} else if sec, sErr := strconv.ParseFloat(fields[1], 64); sErr == nil && sec > 0 {
						interval = time.Duration(sec * float64(time.Second))
					} else {
						_, _ = fmt.Fprintln(errOut, `Usage: \watch [SECONDS|DURATION]`)
						break
					}
				} else if len(fields) > 2 {
					_, _ = fmt.Fprintln(errOut, `Usage: \watch [SECONDS|DURATION]`)
					break
				}
				runWatch(ctx, s, lastQuery, format, interval, activeOut(), errOut)
			case `\explain`:
				rest := strings.TrimSpace(line[len(fields[0]):])
				analyze := false
				if len(fields) >= 2 && strings.EqualFold(fields[1], "analyze") {
					analyze = true
					rest = strings.TrimSpace(rest[len(fields[1]):])
				}
				rest = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), ";"))
				if rest == "" {
					_, _ = fmt.Fprintln(errOut, `Usage: \explain [analyze] QUERY`)
					break
				}
				if analyze && s.ReadOnly && !s.AllowWrite && isWriteStatement(rest, s.backend.Syntax()) {
					_, _ = fmt.Fprintln(errOut, "EXPLAIN ANALYZE on a write statement is blocked on read-only connections")
					break
				}
				explainQueries, expErr := buildExplainQueries(s.Driver, rest, analyze)
				if expErr != nil {
					_, _ = fmt.Fprintln(errOut, expErr)
					break
				}
				for _, eq := range explainQueries {
					execErr, interrupted := executeWithAutoReconnect(ctx, s, p, tx, errOut, "Running explain", !analyze, func(qCtx context.Context) error {
						return s.Execute(qCtx, eq, format, activeOut())
					})
					if interrupted {
						_, _ = fmt.Fprintln(errOut, "Query canceled.")
						break
					}
					if execErr != nil {
						_, _ = fmt.Fprintln(errOut, "SQL error:", execErr)
						printBrokenConnectionHint(errOut, execErr, tx.active())
						break
					}
				}
			default:
				if suggestion := suggestShellCommand(fields[0]); suggestion != "" {
					_, _ = fmt.Fprintf(errOut, "Unknown command %s. Did you mean %s? Type \\help.\n", fields[0], suggestion)
				} else {
					_, _ = fmt.Fprintln(errOut, "Unknown command. Type \\help.")
				}
			}
			if resume != "" {
				rl.Line().Set([]rune(resume)...)
				rl.History.Accept(true, false, nil)
				resume = ""
			}
			continue
		}
		if line == "" {
			continue
		}
		statements, rest, nextDelim, _ := splitSQLWithDelimiter(line, s.Driver, sessionDelimiter)
		sessionDelimiter = nextDelim
		if syntax := s.backend.Syntax(); (syntax.JSONCommands || syntax.LineCommands || syntax.HTTPCommands) && strings.TrimSpace(rest) != "" {
			statements = append(statements, rest)
		}
		for _, q := range statements {
			if !noHistory {
				entry := terminate(q, s.Driver)
				if err := saveHistory(store, p.Name, entry); err != nil {
					_, _ = fmt.Fprintln(errOut, "History:", err)
				}
				history.entries = retainHistory(append(history.entries, entry), store.HistoryLimit)
			}
			prevDB := s.CurrentDatabase
			lastQuery = q
			execErr, interrupted := executeWithAutoReconnect(ctx, s, p, tx, errOut, "Running query", isSafeAutoRetryQuery(q, s.syntax()), func(qCtx context.Context) error {
				return s.Execute(qCtx, q, format, activeOut())
			})
			if interrupted {
				_, _ = fmt.Fprintln(errOut, "Query canceled.")
				break
			}
			if execErr != nil {
				label := "SQL error:"
				if syntax := s.backend.Syntax(); syntax.JSONCommands || syntax.LineCommands || syntax.HTTPCommands {
					label = "Command error:"
				}
				_, _ = fmt.Fprintln(errOut, label, execErr)
				printBrokenConnectionHint(errOut, execErr, tx.active())
				break
			}
			tx.observe(q, s.syntax())
			if _, use, _ := parseUseDatabase(q, s.backend.Syntax()); use || s.CurrentDatabase != prevDB || isDDLStatement(q, s.backend.Syntax()) {
				if err := c.refresh(ctx, s); err != nil {
					_, _ = fmt.Fprintln(errOut, "Schema completion unavailable:", err)
				}
			}
		}
	}
}

func runInterruptible(ctx context.Context, fn func(context.Context) error) (error, bool) {
	qCtx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	err := fn(qCtx)
	if qCtx.Err() != nil && ctx.Err() == nil {
		return err, true
	}
	return err, false
}

func removeHistoryEntries(entries []string, delSet map[string]bool) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if !delSet[e] {
			out = append(out, e)
		}
	}
	return out
}

func openExternalEditor(seed string) (string, error) {
	editor := strings.TrimSpace(os.Getenv("VISUAL"))
	if editor == "" {
		editor = strings.TrimSpace(os.Getenv("EDITOR"))
	}
	if editor == "" {
		editor = "vi"
	}
	tmp, err := os.CreateTemp("", "dbh-edit-*.sql")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if seed != "" {
		if _, err := tmp.WriteString(seed + "\n"); err != nil {
			_ = tmp.Close()
			return "", err
		}
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	parts := strings.Fields(editor)
	cmd := exec.Command(parts[0], append(parts[1:], tmpPath)...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return "", err
	}
	edited, err := os.ReadFile(tmpPath)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(edited)), nil
}

func runWatch(ctx context.Context, s *Session, query, format string, interval time.Duration, out, errOut io.Writer) {
	watchCtx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	origPager := s.Pager
	s.Pager = nil
	defer func() { s.Pager = origPager }()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		_, _ = fmt.Fprintf(out, "\x1b[H\x1b[2JEvery %s: %s (%s) — press Ctrl-C to stop\n\n",
			interval, summarizeHistoryLine(query, 60), time.Now().Format("15:04:05"))
		if err := s.Execute(watchCtx, query, format, out); err != nil {
			if watchCtx.Err() != nil {
				_, _ = fmt.Fprintln(errOut, "\nWatch stopped.")
				return
			}
			_, _ = fmt.Fprintln(errOut, "Error:", err)
			printBrokenConnectionHint(errOut, err, false)
		}
		select {
		case <-watchCtx.Done():
			_, _ = fmt.Fprintln(errOut, "\nWatch stopped.")
			return
		case <-ticker.C:
		}
	}
}
