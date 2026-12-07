package database

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Binary represents raw non-textual bytes (e.g. BLOB/BYTEA) so formatters can
// render hex summaries in tables and preserve lossless hex strings in JSON/CSV/TSV.
type Binary []byte

func (b Binary) String() string {
	return "0x" + hex.EncodeToString(b)
}

func (b Binary) MarshalJSON() ([]byte, error) {
	return json.Marshal(b.String())
}

// Connection is the live session shared by commands, metadata and transactions.
type Connection interface {
	Query(context.Context, string, ...any) (Rows, error)
	Exec(context.Context, string, ...any) error
	Close() error
}

// ResultExecutor reports write counts from the original execution.
// known is false when the driver cannot provide an affected row count.
type ResultExecutor interface {
	ExecResult(context.Context, string, ...any) (affected int64, known bool, err error)
}

type Rows interface {
	Columns() ([]string, error)
	Next() bool
	Row() (Row, error)
	Err() error
	NextResultSet() bool
	Close() error
}

// Row supports tabular values and complete JSON documents without flattening BSON.
// Object is the JSON value written for the row.
type Row struct {
	Values []any
	Object any
}

// NewRow builds a row whose JSON object keeps the column order.
func NewRow(columns []string, values []any) Row {
	return Row{Values: values, Object: newObject(columns, values)}
}

// object keeps SQL column order; repeated names get _2, _3 suffixes so no value is lost.
type object struct {
	keys   []string
	values []any
}

func newObject(columns []string, values []any) object {
	return object{keys: objectKeys(columns), values: values}
}

func objectKeys(columns []string) []string {
	nextSuffix := make(map[string]int, len(columns))
	for _, column := range columns {
		nextSuffix[column] = 0
	}
	keys := make([]string, len(columns))
	if len(nextSuffix) == len(columns) {
		copy(keys, columns)
		return keys
	}
	for i, column := range columns {
		suffix := nextSuffix[column]
		if suffix == 0 {
			keys[i] = column
			nextSuffix[column] = 2
			continue
		}
		// The final underscore and number identify the original column, so
		// only its earlier suffixes and the original names can collide.
		for {
			key := column + "_" + strconv.Itoa(suffix)
			suffix++
			if _, reserved := nextSuffix[key]; !reserved {
				keys[i] = key
				nextSuffix[column] = suffix
				break
			}
		}
	}
	return keys
}

func (o object) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, key := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		k, err := marshalJSON(key)
		if err != nil {
			return nil, err
		}
		v, err := marshalJSON(o.values[i])
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// marshalJSON is json.Marshal without HTML escaping, so <, > and & in data
// stay readable.
func marshalJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

type sqlConnection struct {
	db   *sql.DB
	conn *sql.Conn
}

func OpenSQL(ctx context.Context, driver, dsn string) (Connection, error) {
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, fmt.Errorf("invalid connection configuration for %s", driver)
	}
	return ConnectSQL(ctx, db)
}
func ConnectSQL(ctx context.Context, db *sql.DB) (Connection, error) {
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err == nil {
		err = conn.PingContext(ctx)
	}
	if err != nil {
		if conn != nil {
			_ = conn.Close()
		}
		_ = db.Close()
		return nil, err
	}
	return &sqlConnection{db: db, conn: conn}, nil
}

// SQLPool is implemented by database/sql connections. ReleasePool returns the
// session connection to its single-connection pool and hands the pool to code
// that needs *sql.DB, which then reuses the same physical connection. Afterwards
// the Connection only supports Close.
type SQLPool interface {
	ReleasePool() (*sql.DB, error)
}

var errReleased = errors.New("connection was released to its pool")

func (c *sqlConnection) ReleasePool() (*sql.DB, error) {
	if c.conn == nil {
		return nil, errReleased
	}
	err := c.conn.Close()
	c.conn = nil
	return c.db, err
}

func (c *sqlConnection) Query(ctx context.Context, query string, args ...any) (Rows, error) {
	if c.conn == nil {
		return nil, errReleased
	}
	rows, err := c.conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return &sqlRows{Rows: rows}, nil
}
func (c *sqlConnection) Exec(ctx context.Context, query string, args ...any) error {
	if c.conn == nil {
		return errReleased
	}
	_, err := c.conn.ExecContext(ctx, query, args...)
	return err
}
func (c *sqlConnection) Close() error {
	if c.conn == nil {
		return c.db.Close()
	}
	return errors.Join(c.conn.Close(), c.db.Close())
}

type sqlRows struct {
	*sql.Rows
	jsonKeys       []string
	binaryCols     []bool
	binaryColsInit bool
}

func (r *sqlRows) NextResultSet() bool {
	r.jsonKeys = nil
	r.binaryCols = nil
	r.binaryColsInit = false
	return r.Rows.NextResultSet()
}

func (r *sqlRows) isBinaryColumn(i int) bool {
	if !r.binaryColsInit {
		r.binaryColsInit = true
		if types, err := r.ColumnTypes(); err == nil {
			r.binaryCols = make([]bool, len(types))
			for idx, ct := range types {
				r.binaryCols[idx] = isBinaryDBType(ct.DatabaseTypeName())
			}
		}
	}
	return i < len(r.binaryCols) && r.binaryCols[i]
}

func isBinaryDBType(typeName string) bool {
	upper := strings.ToUpper(strings.TrimSpace(typeName))
	if i := strings.IndexByte(upper, '('); i >= 0 {
		upper = strings.TrimSpace(upper[:i])
	}
	switch upper {
	case "BLOB", "TINYBLOB", "MEDIUMBLOB", "LONGBLOB",
		"BYTEA", "BINARY", "VARBINARY", "IMAGE",
		"RAW", "LONG RAW", "BFILE":
		return true
	default:
		return false
	}
}

func isBinaryBytes(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	if !utf8.Valid(raw) {
		return true
	}
	for _, b := range raw {
		if b == 0 || (b < 0x20 && b != '\t' && b != '\n' && b != '\r') {
			return true
		}
	}
	return false
}

func (r *sqlRows) Row() (Row, error) {
	columns, err := r.Columns()
	if err != nil {
		return Row{}, err
	}
	row := Row{Values: make([]any, len(columns))}
	dest := make([]any, len(columns))
	for i := range dest {
		dest[i] = &row.Values[i]
	}
	if err := r.Scan(dest...); err != nil {
		return Row{}, err
	}
	for i, value := range row.Values {
		if raw, ok := value.([]byte); ok {
			if r.isBinaryColumn(i) || isBinaryBytes(raw) {
				row.Values[i] = Binary(append([]byte(nil), raw...))
			} else {
				row.Values[i] = string(raw)
			}
		}
	}
	if r.jsonKeys == nil {
		r.jsonKeys = objectKeys(columns)
	}
	row.Object = object{keys: r.jsonKeys, values: row.Values}
	return row, nil
}

func (c *sqlConnection) ExecResult(ctx context.Context, query string, args ...any) (int64, bool, error) {
	if c.conn == nil {
		return 0, false, errReleased
	}
	result, err := c.conn.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, false, err
	}
	count, err := result.RowsAffected()
	return count, err == nil, nil
}
