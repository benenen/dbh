package dbh

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/benenen/dbh/internal/database"
)

type sqlToken struct {
	text   string
	depth  int
	quoted bool
}

// contextTokens skips comments and literals so their keywords cannot change SQL context.
// It accepts unfinished input because completion runs before a statement is complete.
func contextTokens(input string, syntax database.Syntax) []sqlToken {
	r := []rune(input)
	var result []sqlToken
	depth := 0
	for i := 0; i < len(r); {
		ch := r[i]
		if unicode.IsSpace(ch) {
			i++
			continue
		}
		if (ch == '-' && i+1 < len(r) && r[i+1] == '-' && (!syntax.DashCommentNeedsSpace || i+2 == len(r) || unicode.IsSpace(r[i+2]))) || (ch == '#' && syntax.HashComments) {
			for i < len(r) && r[i] != '\n' {
				i++
			}
			continue
		}
		if ch == '/' && i+1 < len(r) && r[i+1] == '*' {
			nesting := 1
			i += 2
			for i < len(r) && nesting > 0 {
				if i+1 < len(r) && r[i] == '*' && r[i+1] == '/' {
					nesting--
					i += 2
				} else if syntax.NestedComments && i+1 < len(r) && r[i] == '/' && r[i+1] == '*' {
					nesting++
					i += 2
				} else {
					i++
				}
			}
			continue
		}
		if ch == '$' && syntax.DollarQuotes {
			j := i + 1
			for j < len(r) && (unicode.IsLetter(r[j]) || r[j] == '_' || (j > i+1 && unicode.IsDigit(r[j]))) {
				j++
			}
			if j < len(r) && r[j] == '$' {
				tag := string(r[i : j+1])
				rest := string(r[j+1:])
				end := strings.Index(rest, tag)
				if end < 0 {
					break
				}
				i = j + 1 + len([]rune(rest[:end])) + len([]rune(tag))
				result = append(result, sqlToken{depth: depth, quoted: true})
				continue
			}
		}
		if ch == '\'' || ch == '"' || ch == '`' || (ch == '[' && syntax.BracketIdentifiers) {
			end := ch
			if ch == '[' {
				end = ']'
			}
			escape := syntax.BackslashEscapes || (ch == '\'' && syntax.EscapeStringPrefix && i > 0 && (r[i-1] == 'E' || r[i-1] == 'e'))
			var value strings.Builder
			i++
			for i < len(r) {
				if r[i] == '\\' && escape && end != ']' && (end != '`' || syntax.BacktickEscapes) && i+1 < len(r) {
					value.WriteRune(r[i+1])
					i += 2
					continue
				}
				if r[i] == end {
					if i+1 < len(r) && r[i+1] == end {
						value.WriteRune(end)
						i += 2
						continue
					}
					i++
					break
				}
				value.WriteRune(r[i])
				i++
			}
			text := value.String()
			if ch == '\'' {
				text = ""
			}
			result = append(result, sqlToken{text: text, depth: depth, quoted: true})
			continue
		}
		if ch == ')' {
			depth--
			if depth < 0 {
				depth = 0
			}
		}
		if unicode.IsLetter(ch) || unicode.IsDigit(ch) || ch == '_' || ch == '$' {
			start := i
			i++
			for i < len(r) && (unicode.IsLetter(r[i]) || unicode.IsDigit(r[i]) || r[i] == '_' || r[i] == '$') {
				i++
			}
			result = append(result, sqlToken{text: string(r[start:i]), depth: depth})
			continue
		}
		result = append(result, sqlToken{text: string(ch), depth: depth})
		if ch == '(' {
			depth++
		}
		i++
	}
	return result
}

func tokenIs(t sqlToken, word string) bool { return !t.quoted && strings.EqualFold(t.text, word) }

func prevTokenSameDepth(tokens []sqlToken, idx, depth int) (sqlToken, int, bool) {
	for j := idx - 1; j >= 0; j-- {
		if tokens[j].depth < depth {
			return sqlToken{}, -1, false
		}
		if tokens[j].depth == depth {
			return tokens[j], j, true
		}
	}
	return sqlToken{}, -1, false
}

func tableContext(tokens []sqlToken) bool {
	if len(tokens) == 0 {
		return false
	}
	last := tokens[len(tokens)-1]
	if tokenIs(last, "FROM") || tokenIs(last, "JOIN") || tokenIs(last, "UPDATE") || tokenIs(last, "INTO") || tokenIs(last, "TRUNCATE") {
		return true
	}
	if tokenIs(last, "DESCRIBE") || tokenIs(last, "DESC") {
		return len(tokens) == 1 || (!tokens[len(tokens)-2].quoted && tokens[len(tokens)-2].text == ";")
	}
	if tokenIs(last, "TABLE") {
		if prev, _, ok := prevTokenSameDepth(tokens, len(tokens)-1, last.depth); ok {
			return tokenIs(prev, "ALTER") || tokenIs(prev, "DROP") || tokenIs(prev, "TRUNCATE")
		}
		return false
	}
	if tokenIs(last, "EXISTS") {
		if tIf, idxIf, ok := prevTokenSameDepth(tokens, len(tokens)-1, last.depth); ok && tokenIs(tIf, "IF") {
			if tTbl, idxTbl, ok := prevTokenSameDepth(tokens, idxIf, last.depth); ok && tokenIs(tTbl, "TABLE") {
				if tVerb, _, ok := prevTokenSameDepth(tokens, idxTbl, last.depth); ok {
					return tokenIs(tVerb, "DROP") || tokenIs(tVerb, "ALTER")
				}
			}
		}
		return false
	}
	if last.text != "," {
		return false
	}
	for i := len(tokens) - 2; i >= 0; i-- {
		t := tokens[i]
		if t.depth != last.depth {
			continue
		}
		if tokenIs(t, "FROM") {
			return true
		}
		for _, end := range []string{"SELECT", "WHERE", "ON", "GROUP", "ORDER", "SET", "VALUES", ";"} {
			if tokenIs(t, end) {
				return false
			}
		}
	}
	return false
}

func clauseContinuationWords(tokens []sqlToken) []string {
	if len(tokens) == 0 {
		return nil
	}
	last := tokens[len(tokens)-1]
	if last.quoted {
		return nil
	}
	switch strings.ToUpper(last.text) {
	case "ORDER", "GROUP", "PARTITION":
		return []string{"BY"}
	case "LEFT", "RIGHT", "FULL":
		return []string{"JOIN", "OUTER"}
	case "INNER", "CROSS", "OUTER", "NATURAL":
		return []string{"JOIN"}
	case "IS":
		return []string{"NULL", "NOT", "TRUE", "FALSE"}
	case "NOT":
		if len(tokens) >= 2 && tokenIs(tokens[len(tokens)-2], "IS") {
			return []string{"NULL", "TRUE", "FALSE"}
		}
	}
	return nil
}

// orderByContextWords returns sort-direction keywords when the tokens immediately
// preceding the cursor end an ORDER BY sort item.
func orderByContextWords(tokens []sqlToken) []string {
	if len(tokens) == 0 {
		return nil
	}
	targetDepth := tokens[len(tokens)-1].depth
	caseDepth := 0
	inCurrentItem := true
	foundOrderBy := false
	var item []sqlToken

	for i := len(tokens) - 1; i >= 0; i-- {
		t := tokens[i]
		if t.depth < targetDepth {
			break
		}
		if t.depth > targetDepth {
			continue
		}
		if tokenIs(t, "END") {
			if inCurrentItem && caseDepth == 0 {
				item = append(item, t)
			}
			caseDepth++
			continue
		}
		if tokenIs(t, "CASE") {
			if caseDepth == 0 {
				return nil
			}
			caseDepth--
			continue
		}
		if caseDepth > 0 {
			continue
		}
		if !t.quoted && t.text == "," {
			inCurrentItem = false
			continue
		}
		if tokenIs(t, "BY") {
			prevIdx := -1
			for j := i - 1; j >= 0; j-- {
				if tokens[j].depth < targetDepth {
					break
				}
				if tokens[j].depth == targetDepth {
					prevIdx = j
					break
				}
			}
			if prevIdx >= 0 && tokenIs(tokens[prevIdx], "ORDER") {
				foundOrderBy = true
				break
			}
			return nil
		}
		if !t.quoted && isOrderByTerminator(t.text) {
			return nil
		}
		if inCurrentItem {
			item = append(item, t)
		}
	}

	if !foundOrderBy || len(item) == 0 {
		return nil
	}
	if tokenIs(item[0], "NULLS") {
		if len(item) >= 2 && (tokenIs(item[1], "ASC") || tokenIs(item[1], "DESC") || canFollowWithOrderDirection(item[1])) {
			return []string{"FIRST", "LAST"}
		}
		return nil
	}
	if (tokenIs(item[0], "FIRST") || tokenIs(item[0], "LAST")) && len(item) >= 2 && tokenIs(item[1], "NULLS") {
		return nil
	}
	for _, t := range item {
		if tokenIs(t, "ASC") || tokenIs(t, "DESC") || tokenIs(t, "NULLS") {
			return nil
		}
	}
	if !canFollowWithOrderDirection(item[0]) {
		return nil
	}
	return []string{"ASC", "DESC"}
}

func isOrderByTerminator(word string) bool {
	switch strings.ToUpper(word) {
	case ";", "LIMIT", "OFFSET", "FETCH", "FOR", "UNION", "INTERSECT", "EXCEPT",
		"INTO", "RETURNING", "WINDOW", "SETTINGS", "FORMAT", "QUALIFY",
		"SELECT", "FROM", "WHERE", "GROUP", "HAVING", "JOIN", "ON",
		"SET", "VALUES", "INSERT", "UPDATE", "DELETE", "WITH",
		"CREATE", "ALTER", "DROP", "PARTITION":
		return true
	default:
		return false
	}
}

func canFollowWithOrderDirection(t sqlToken) bool {
	if t.quoted {
		return true
	}
	if t.text == "" {
		return false
	}
	if t.text == ")" || t.text == "]" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(t.text)
	if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '$' {
		return false
	}
	switch strings.ToUpper(t.text) {
	case "AND", "OR", "NOT", "IS", "IN", "LIKE", "ILIKE", "SIMILAR", "TO",
		"BETWEEN", "ESCAPE", "GLOB", "MATCH", "REGEXP", "RLIKE", "COLLATE",
		"AS", "CAST", "USING", "AT", "TIME", "ZONE", "DISTINCT", "ALL", "ANY", "SOME",
		"CASE", "WHEN", "THEN", "ELSE", "ORDER", "BY", "ASC", "DESC", "NULLS":
		return false
	default:
		return true
	}
}

func (c *completer) aliasColumns(line, qualifier string, cursorDepth int) []string {
	tokens := contextTokens(line, c.syntax)
	bestDepth := -1
	var columns []string
	for i := 0; i+1 < len(tokens); i++ {
		t := tokens[i]
		source := tokenIs(t, "FROM") || tokenIs(t, "JOIN") || tokenIs(t, "UPDATE") || tokenIs(t, "INTO")
		if t.text == "," {
			source = tableContext(tokens[:i+1])
		}
		if !source || t.depth > cursorDepth || t.depth < bestDepth {
			continue
		}
		j := i + 1
		if tokens[j].text == "(" || tokens[j].text == "" {
			continue
		}
		table := tokens[j].text
		j++
		for j+1 < len(tokens) && tokens[j].text == "." {
			table += "." + tokens[j+1].text
			j += 2
		}
		alias := ""
		if j < len(tokens) && tokenIs(tokens[j], "AS") {
			j++
		}
		if j < len(tokens) && !reservedAlias(tokens[j]) {
			alias = tokens[j].text
		}
		parts := strings.Split(table, ".")
		if !strings.EqualFold(qualifier, alias) && !strings.EqualFold(qualifier, table) && !strings.EqualFold(qualifier, parts[len(parts)-1]) {
			continue
		}
		for name, cols := range c.columns {
			if strings.EqualFold(name, table) {
				columns = cols
				bestDepth = t.depth
				break
			}
		}
	}
	// A table qualifier can be used while its FROM clause is still being edited.
	if bestDepth < 0 {
		for name, cols := range c.columns {
			if strings.EqualFold(name, qualifier) {
				return cols
			}
		}
	}
	return columns
}

func (c *completer) columnsForTableName(table string) []string {
	for name, cols := range c.columns {
		if strings.EqualFold(name, table) {
			return cols
		}
	}
	parts := strings.Split(table, ".")
	short := parts[len(parts)-1]
	for name, cols := range c.columns {
		nameParts := strings.Split(name, ".")
		if strings.EqualFold(name, short) || strings.EqualFold(nameParts[len(nameParts)-1], short) {
			return cols
		}
	}
	return nil
}

func (c *completer) scopedColumns(line string, cursorDepth int) []string {
	tokens := contextTokens(line, c.syntax)
	var sameDepthCols, outerCols []string
	for i := 0; i+1 < len(tokens); i++ {
		t := tokens[i]
		source := tokenIs(t, "FROM") || tokenIs(t, "JOIN") || tokenIs(t, "UPDATE") || tokenIs(t, "INTO")
		if !t.quoted && t.text == "," {
			source = tableContext(tokens[:i+1])
		}
		if !source || t.depth > cursorDepth {
			continue
		}
		j := i + 1
		for j < len(tokens) && (tokenIs(tokens[j], "ONLY") || tokenIs(tokens[j], "LATERAL")) {
			j++
		}
		if j >= len(tokens) || tokens[j].text == "(" || tokens[j].text == "" {
			continue
		}
		table := tokens[j].text
		j++
		for j+1 < len(tokens) && !tokens[j].quoted && tokens[j].text == "." && tokens[j+1].text != "" {
			table += "." + tokens[j+1].text
			j += 2
		}
		cols := c.columnsForTableName(table)
		if len(cols) == 0 {
			continue
		}
		if t.depth == cursorDepth {
			sameDepthCols = append(sameDepthCols, cols...)
		} else {
			outerCols = append(outerCols, cols...)
		}
	}
	seen := make(map[string]bool)
	var result []string
	for _, list := range [][]string{sameDepthCols, outerCols} {
		for _, col := range list {
			key := strings.ToLower(col)
			if seen[key] {
				continue
			}
			seen[key] = true
			result = append(result, completionIdentifier(col, c.syntax))
		}
	}
	return result
}

func columnExpressionContext(tokens []sqlToken) bool {
	if len(tokens) == 0 {
		return false
	}
	last := tokens[len(tokens)-1]
	if last.quoted {
		return false
	}
	switch strings.ToUpper(last.text) {
	case "SELECT", "DISTINCT", "WHERE", "AND", "OR", "NOT", "ON", "HAVING", "SET", "BY",
		"WHEN", "THEN", "ELSE", "CASE", "RETURNING",
		",", "(", "=", "<", ">", "+", "-", "*", "/", "%", "!", "|":
		return true
	default:
		return false
	}
}

func (c *completer) allColumns() []string {
	if len(c.columns) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	var cols []string
	for _, list := range c.columns {
		for _, col := range list {
			key := strings.ToLower(col)
			if seen[key] {
				continue
			}
			seen[key] = true
			cols = append(cols, completionIdentifier(col, c.syntax))
		}
	}
	sort.Strings(cols)
	return cols
}

func isDDLStatement(query string, syntax database.Syntax) bool {
	if syntax.JSONCommands || syntax.LineCommands || syntax.HTTPCommands || syntax.SlashComments {
		return false
	}
	switch leadingSQLKeyword(query, syntax) {
	case "CREATE", "ALTER", "DROP", "RENAME":
		return true
	default:
		return false
	}
}

func reservedAlias(t sqlToken) bool {
	if t.quoted {
		return t.text == ""
	}
	for _, w := range keywords {
		if strings.EqualFold(t.text, w) {
			return true
		}
	}
	switch strings.ToUpper(t.text) {
	case "USING", "CROSS", "FULL", "NATURAL", "WINDOW", "FETCH", "FOR":
		return true
	}
	return strings.ContainsAny(t.text, "(),;.=+-*/") || t.text == ""
}

// affectedStatement selects non-returning DML for ExecContext, which exposes
// RowsAffected without executing a write a second time. CTE bodies are nested.
func affectedStatement(query string, syntax database.Syntax) bool {
	tokens := contextTokens(query, syntax)
	dml := false
	for _, t := range tokens {
		if t.depth != 0 || t.quoted {
			continue
		}
		if tokenIs(t, "RETURNING") || tokenIs(t, "OUTPUT") {
			return false
		}
		if !dml {
			switch strings.ToUpper(t.text) {
			case "INSERT", "UPDATE", "DELETE", "REPLACE", "MERGE":
				dml = true
			case "WITH", "RECURSIVE", ",", "AS", "(", ")":
			case "SELECT", "EXPLAIN", "SHOW", "PRAGMA", "CREATE", "ALTER", "DROP":
				return false
			}
		}
	}
	return dml
}

func completionIdentifier(name string, syntax database.Syntax) string {
	parts := database.SplitIdentifier(name)
	for i, part := range parts {
		quote := reservedAlias(sqlToken{text: part})
		for j, r := range part {
			if (!unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_') || (j == 0 && unicode.IsDigit(r)) || (syntax.FoldUnquotedIdentifiers && unicode.IsUpper(r)) {
				quote = true
			}
		}
		if quote {
			delimiter := `"`
			if syntax.BacktickEscapes || syntax.DashCommentNeedsSpace {
				delimiter = "`"
			}
			parts[i] = delimiter + strings.ReplaceAll(part, delimiter, delimiter+delimiter) + delimiter
		}
	}
	return strings.Join(parts, ".")
}

// queryTableName extracts a concise table or collection name summary from a
// query for interactive pager and row-detail headers.
func queryTableName(query string, syntax database.Syntax) string {
	if syntax.JSONCommands && strings.HasPrefix(strings.TrimSpace(query), "{") {
		var doc map[string]any
		if json.Unmarshal([]byte(strings.TrimSpace(query)), &doc) == nil {
			for _, key := range []string{"find", "aggregate", "distinct", "count", "listIndexes"} {
				if name, ok := doc[key].(string); ok && name != "" {
					return name
				}
			}
		}
		return ""
	}
	if syntax.LineCommands || syntax.HTTPCommands || syntax.SlashComments {
		return ""
	}

	tokens := contextTokens(query, syntax)
	if len(tokens) == 0 {
		return ""
	}

	readIdent := func(j int) (string, int) {
		for j < len(tokens) && (tokenIs(tokens[j], "ONLY") || tokenIs(tokens[j], "LATERAL")) {
			j++
		}
		if j >= len(tokens) || tokens[j].text == "" || tokens[j].text == "(" || tokens[j].text == ";" || (!tokens[j].quoted && reservedAlias(tokens[j])) {
			return "", j
		}
		name := tokens[j].text
		j++
		for j+1 < len(tokens) && !tokens[j].quoted && tokens[j].text == "." && tokens[j+1].text != "" {
			name += "." + tokens[j+1].text
			j += 2
		}
		return name, j
	}

	var tables []string
	seen := make(map[string]bool)
	addTable := func(name string) {
		if name == "" {
			return
		}
		key := strings.ToLower(name)
		if seen[key] {
			return
		}
		seen[key] = true
		tables = append(tables, name)
	}

	firstIdx := -1
	for i, t := range tokens {
		if t.depth == 0 {
			firstIdx = i
			break
		}
	}
	if firstIdx >= 0 && (tokenIs(tokens[firstIdx], "TABLE") || tokenIs(tokens[firstIdx], "DESCRIBE") || tokenIs(tokens[firstIdx], "DESC")) {
		if name, _ := readIdent(firstIdx + 1); name != "" {
			addTable(name)
		}
	} else {
		for i, t := range tokens {
			if t.depth != 0 {
				continue
			}
			if tokenIs(t, "FROM") || tokenIs(t, "JOIN") || (t.text == "," && !t.quoted && tableContext(tokens[:i+1])) {
				if name, _ := readIdent(i + 1); name != "" {
					addTable(name)
				}
			}
		}
		if len(tables) == 0 {
			for i, t := range tokens {
				if t.depth != 0 {
					continue
				}
				if tokenIs(t, "INTO") || tokenIs(t, "UPDATE") {
					if name, _ := readIdent(i + 1); name != "" {
						addTable(name)
					}
				}
			}
		}
	}

	if len(tables) == 0 {
		return ""
	}
	if len(tables) <= 3 {
		return strings.Join(tables, ", ")
	}
	return fmt.Sprintf("%s, +%d", strings.Join(tables[:3], ", "), len(tables)-3)
}
