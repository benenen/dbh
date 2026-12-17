package mongo

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/benenen/dbh/internal/database"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// SQL input is restricted to a single collection. All values go directly
// into BSON, never through a JSON or JavaScript template.
type selectQuery struct {
	collection    string
	fields        []string
	count         bool
	filter        bson.D
	sort          bson.D
	limit, offset int64
}

// Tokenize from the current position so unknown punctuation cannot be skipped.
var sqlToken = regexp.MustCompile(`^(?:\s+|--[^\n]*|(?s:/\*.*?\*/)|[\pL_][\pL\pN_]*|-?[0-9]+(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?|'(?:''|\\.|[^'\\])*'|"(?:""|[^"])*"|` + "`(?:``|[^`])*`" + `|<=|>=|<>|!=|[=<>(),.*;])`)

type selectParser struct {
	tokens []string
	err    error
}

func parseSelect(text string) (selectQuery, error) {
	var p selectParser
	size := len(text)
	for len(text) > 0 {
		tok := sqlToken.FindString(text)
		if tok == "" {
			return selectQuery{}, fmt.Errorf("invalid MongoDB SELECT token at byte %d", size-len(text)+1)
		}
		text = text[len(tok):]
		if strings.TrimSpace(tok) != "" && !strings.HasPrefix(tok, "--") && !strings.HasPrefix(tok, "/*") {
			p.tokens = append(p.tokens, tok)
		}
	}
	q := selectQuery{limit: -1, filter: bson.D{}}
	if !p.take("SELECT") {
		return q, fmt.Errorf("expected a MongoDB JSON command or a SELECT query")
	}
	switch {
	case p.take("*"):
	case len(p.tokens) > 1 && p.tokens[1] == "(" && p.take("COUNT"):
		p.require("(")
		p.require("*")
		p.require(")")
		q.count = true
		q.fields = []string{"count"}
		if p.take("AS") {
			q.fields[0] = p.name()
		}
	default:
		for {
			q.fields = append(q.fields, p.name())
			if !p.take(",") {
				break
			}
		}
	}
	p.require("FROM")
	q.collection = p.name()
	if p.take("WHERE") {
		q.filter = p.expression(0)
	}
	if !q.count && p.take("ORDER") {
		p.require("BY")
		for {
			field := p.name()
			direction := 1
			if p.take("DESC") {
				direction = -1
			} else {
				p.take("ASC")
			}
			q.sort = append(q.sort, bson.E{Key: field, Value: direction})
			if !p.take(",") {
				break
			}
		}
	}
	commaLimit := false
	if p.take("LIMIT") {
		q.limit = p.integer()
		if p.take(",") {
			commaLimit = true
			q.offset, q.limit = q.limit, p.integer()
		}
	}
	if !commaLimit && p.take("OFFSET") {
		q.offset = p.integer()
	}
	p.take(";")
	if len(p.tokens) > 0 {
		p.fail("unexpected clause or token")
	}
	return q, p.err
}

func (p *selectParser) fail(message string) {
	if p.err == nil {
		p.err = fmt.Errorf("MongoDB SELECT: %s", message)
	}
}

func (p *selectParser) take(tok string) bool {
	if p.err != nil || len(p.tokens) == 0 || !strings.EqualFold(p.tokens[0], tok) {
		return false
	}
	p.tokens = p.tokens[1:]
	return true
}

func (p *selectParser) require(tok string) {
	if !p.take(tok) {
		p.fail("expected " + tok)
	}
}

func (p *selectParser) next() string {
	if len(p.tokens) == 0 || p.err != nil {
		p.fail("expected a value or identifier")
		return ""
	}
	s := p.tokens[0]
	p.tokens = p.tokens[1:]
	return s
}

func (p *selectParser) name() string {
	var parts []string
	for {
		s := p.next()
		if s == "" {
			return ""
		}
		switch s[0] {
		case '"', '`':
			quote := s[:1]
			s = strings.ReplaceAll(s[1:len(s)-1], quote+quote, quote)
		default:
			first, _ := utf8.DecodeRuneInString(s)
			if first != '_' && !unicode.IsLetter(first) {
				p.fail("expected identifier")
			}
		}
		if s == "" || strings.ContainsAny(s, "$\x00") || strings.HasPrefix(s, ".") || strings.HasSuffix(s, ".") || strings.Contains(s, "..") {
			p.fail("invalid identifier")
		}
		parts = append(parts, s)
		if !p.take(".") {
			break
		}
	}
	return strings.Join(parts, ".")
}

func (p *selectParser) integer() int64 {
	n, err := strconv.ParseInt(p.next(), 10, 64)
	if err != nil || n < 0 {
		p.fail("expected a non-negative integer")
	}
	return n
}

func (p *selectParser) literal() any {
	switch {
	case p.take("TRUE"):
		return true
	case p.take("FALSE"):
		return false
	case p.take("OBJECTID"):
		p.require("(")
		id, err := bson.ObjectIDFromHex(p.stringLiteral())
		if err != nil {
			p.fail("invalid ObjectId")
		}
		p.require(")")
		return id
	case len(p.tokens) > 0 && strings.HasPrefix(p.tokens[0], "'"):
		return p.stringLiteral()
	}
	s := p.next()
	if strings.ContainsAny(s, ".eE") {
		if n, err := strconv.ParseFloat(s, 64); err == nil {
			return n
		}
	} else if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n
	}
	p.fail("expected a literal (use IS NULL for null values)")
	return nil
}

func (p *selectParser) stringLiteral() string {
	s := p.next()
	if !strings.HasPrefix(s, "'") {
		p.fail("expected single-quoted string")
		return ""
	}
	return strings.NewReplacer("''", "'", "\\'", "'", "\\\\", "\\").Replace(s[1 : len(s)-1])
}

// AND binds more tightly than OR. Separate clauses preserve repeated field names.
func (p *selectParser) expression(depth int) bson.D {
	if depth > 64 {
		p.fail("filter nesting exceeds 64")
		return nil
	}
	var alternatives bson.A
	for {
		var terms bson.A
		for {
			if p.take("(") {
				terms = append(terms, p.expression(depth+1))
				p.require(")")
			} else {
				terms = append(terms, p.predicate())
			}
			if !p.take("AND") {
				break
			}
		}
		alternatives = append(alternatives, combine("$and", terms))
		if !p.take("OR") {
			break
		}
	}
	return combine("$or", alternatives)
}

func combine(op string, terms bson.A) bson.D {
	if len(terms) == 1 {
		return terms[0].(bson.D)
	}
	return bson.D{{Key: op, Value: terms}}
}

var comparisons = map[string]string{
	"=": "$eq", "!=": "$ne", "<>": "$ne",
	"<": "$lt", "<=": "$lte", ">": "$gt", ">=": "$gte",
}

func (p *selectParser) predicate() bson.D {
	field := p.name()
	var condition any
	switch {
	case p.take("IS"):
		if p.take("NOT") {
			condition = bson.D{{Key: "$ne", Value: nil}}
		}
		p.require("NULL")
	case p.take("LIKE"):
		pattern := p.stringLiteral()
		if strings.ContainsRune(pattern, 0) {
			p.fail("invalid LIKE pattern")
		}
		pattern = strings.NewReplacer("%", ".*", "_", ".").Replace(regexp.QuoteMeta(pattern))
		condition = bson.Regex{Pattern: "\\A" + pattern + "\\z", Options: "s"}
	case p.take("IN"):
		p.require("(")
		values := bson.A{p.literal()}
		for p.take(",") {
			values = append(values, p.literal())
		}
		p.require(")")
		condition = bson.D{{Key: "$in", Value: values}}
	default:
		op := comparisons[p.next()]
		if op == "" {
			p.fail("expected a comparison, IS NULL, LIKE or IN")
		}
		condition = bson.D{{Key: op, Value: p.literal()}}
	}
	return bson.D{{Key: field, Value: condition}}
}

func (c *connection) selectRows(ctx context.Context, text string) (database.Rows, error) {
	q, err := parseSelect(text)
	if err != nil {
		return nil, err
	}
	if q.limit == 0 || (q.count && q.offset > 0) {
		cols := q.fields
		if cols == nil {
			cols = []string{"document"}
		}
		return database.NewResultRows(cols, nil), nil
	}
	coll := c.db.Collection(q.collection)
	if q.count {
		n, err := coll.CountDocuments(ctx, q.filter)
		if err != nil {
			return nil, err
		}
		return database.NewValueRows(q.fields, [][]any{{n}}), nil
	}
	opts := options.Find().SetSkip(q.offset)
	if q.limit > 0 {
		opts.SetLimit(q.limit)
	}
	if len(q.sort) > 0 {
		opts.SetSort(q.sort)
	}
	if len(q.fields) > 0 {
		// Positional names allow repeated columns and dotted paths in the same projection.
		projection := bson.D{{Key: "_id", Value: 0}}
		for i, field := range q.fields {
			projection = append(projection, bson.E{Key: strconv.Itoa(i), Value: "$" + field})
		}
		opts.SetProjection(projection)
	}
	cursor, err := coll.Find(ctx, q.filter, opts)
	if err != nil {
		return nil, err
	}
	return &rows{ctx: ctx, cursor: cursor, fields: q.fields}, nil
}

func projectedRow(fields []string, doc map[string]any) (database.Row, error) {
	values := make([]any, len(fields))
	for i := range fields {
		values[i] = doc[strconv.Itoa(i)]
	}
	row := database.NewRow(fields, values)
	row.Values = append([]any(nil), values...)
	for i, v := range values {
		switch v.(type) {
		case []any, map[string]any:
			b, err := json.Marshal(v)
			if err != nil {
				return database.Row{}, err
			}
			row.Values[i] = string(b)
		}
	}
	return row, nil
}
