package dbh

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/benenen/dbh/internal/database"
	"github.com/benenen/dbh/internal/database/proxy"
	"github.com/benenen/dbh/internal/database/registry"
)

type pagerSnapshot struct {
	columns   []string
	rows      [][]string
	elapsed   time.Duration
	truncated bool
}

type pagerRequest struct {
	table     string
	columns   []string
	rows      [][]string
	elapsed   time.Duration
	truncated bool
	refresh   func() (pagerSnapshot, error)
}

type Session struct {
	Conn            database.Connection
	ConnectionName  string
	Driver          string
	Timeout         time.Duration
	MaxRows         int
	MaxPagerRows    int
	MaxCellWidth    int
	MaxCellWidthSet bool
	BatchSize       int
	Notice          io.Writer
	Stats           bool
	ReadOnly        bool
	Env             string
	AllowWrite      bool
	Expanded        bool
	CurrentDatabase string
	AuditStore      *Store
	BeforeOutput    func()
	Pager           func(req pagerRequest) (bool, error)
	backend         database.Driver
	dsn             string
	proxies         []string
	proxy           *proxy.Chain
}

func openSession(ctx context.Context, p Profile, timeout time.Duration) (*Session, error) {
	backend, err := registry.Lookup(p.Driver)
	if err != nil {
		return nil, err
	}
	pingCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	p, err = resolveRuntimeProfile(pingCtx, p)
	if err != nil {
		return nil, fmt.Errorf("cannot connect to %q: %w", p.Name, err)
	}
	s := &Session{
		ConnectionName: p.Name,
		Driver:         p.Driver,
		Timeout:        timeout,
		ReadOnly:       p.ReadOnly,
		Env:            p.Env,
		backend:        backend,
		dsn:            p.DSN,
		proxies:        append([]string(nil), p.Proxies...),
	}
	if len(p.Proxies) > 0 {
		if s.proxy, err = proxy.Open(pingCtx, p.Proxies); err != nil {
			return nil, fmt.Errorf("cannot connect to %q: %s", p.Name, redact(err.Error(), "", p.Proxies))
		}
	}
	s.Conn, err = backend.Open(pingCtx, p.DSN, s.dial())
	if err != nil {
		s.closeProxy()
		return nil, fmt.Errorf("cannot connect to %q: %s", p.Name, redact(err.Error(), p.DSN, p.Proxies))
	}
	if current, ok := backend.(database.CurrentDatabase); ok {
		s.CurrentDatabase, err = current.CurrentDatabase(pingCtx, s.Conn)
		if err != nil {
			s.Close()
			return nil, fmt.Errorf("cannot read current database: %s", redact(err.Error(), p.DSN, p.Proxies))
		}
	}
	return s, nil
}

// redact hides the DSN and proxy credentials in error messages.
func redact(message, dsn string, proxies []string) string {
	if dsn != "" {
		message = strings.ReplaceAll(message, dsn, "[redacted DSN]")
	}
	for _, hop := range proxies {
		message = strings.ReplaceAll(message, hop, proxy.Redact(hop))
	}
	return message
}

func (s *Session) syntax() database.Syntax {
	if s.backend != nil {
		return s.backend.Syntax()
	}
	return database.Syntax{}
}

func (s *Session) dial() database.Dial {
	if s.proxy == nil {
		return nil
	}
	return s.proxy.Dial()
}

func (s *Session) closeProxy() {
	if s.proxy != nil {
		_ = s.proxy.Close()
	}
}

func (s *Session) Close() {
	if s.Conn != nil {
		_ = s.Conn.Close()
	}
	s.closeProxy()
}

type closedConnection struct{}

func (closedConnection) Query(context.Context, string, ...any) (database.Rows, error) {
	return nil, sql.ErrConnDone
}
func (closedConnection) Exec(context.Context, string, ...any) error { return sql.ErrConnDone }
func (closedConnection) Close() error                               { return nil }

// Reconnect closes the current connection/proxy and opens a fresh one,
// restoring the active database if one was selected.
func (s *Session) Reconnect(ctx context.Context, p Profile) error {
	prevDB := s.CurrentDatabase
	s.Close()
	s.Conn = closedConnection{}
	s.proxy = nil

	fresh, err := openSession(ctx, p, s.Timeout)
	if err != nil {
		return err
	}
	s.Conn = fresh.Conn
	s.proxy = fresh.proxy
	s.dsn = fresh.dsn
	s.proxies = fresh.proxies
	s.CurrentDatabase = fresh.CurrentDatabase
	if prevDB != "" && prevDB != s.CurrentDatabase {
		if err := s.UseDatabase(ctx, prevDB); err != nil {
			return err
		}
	}
	return nil
}

func (s *Session) Execute(ctx context.Context, query, format string, out io.Writer) error {
	name, use, err := parseUseDatabase(query, s.backend.Syntax())
	if use {
		started := time.Now()
		if err != nil {
			return err
		}
		if err := s.UseDatabase(ctx, name); err != nil {
			return err
		}
		if format == "table" {
			_, err = fmt.Fprintln(out, "OK")
		}
		if err == nil && s.Stats {
			w := s.Notice
			if w == nil {
				w = out
			}
			_, err = fmt.Fprintf(w, "Time: %s\n", time.Since(started).Round(time.Microsecond))
		}
		return err
	}
	err = s.executeArgs(ctx, query, format, out)
	if err == nil && s.backend.Syntax().LineCommands {
		if current, ok := s.backend.(database.CurrentDatabase); ok {
			s.CurrentDatabase, err = current.CurrentDatabase(ctx, s.Conn)
		}
	}
	return err
}

func (s *Session) UseDatabase(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	conn, err := s.backend.SwitchDatabase(ctx, s.Conn, s.dsn, name, s.dial())
	if err == nil && conn != nil {
		_ = s.Conn.Close()
		s.Conn = conn
	}

	if err != nil {
		redacted := redact(err.Error(), s.dsn, s.proxies)
		if redacted == err.Error() {
			return fmt.Errorf("cannot switch database to %q: %w", name, err)
		}
		return fmt.Errorf("cannot switch database to %q: %s", name, redacted)
	}
	s.CurrentDatabase = name
	return nil
}

func (s *Session) executeArgs(ctx context.Context, query, format string, out io.Writer, args ...any) (err error) {
	started := time.Now()
	var queryElapsed time.Duration
	elapsedCaptured := false
	total := 0
	hasColumns := false
	var affected int64
	affectedKnown := false
	shouldAudit := s.AuditStore != nil && strings.EqualFold(s.Env, "prod") && isWriteStatement(query, s.syntax())
	defer func() {
		elapsed := queryElapsed
		if !elapsedCaptured {
			elapsed = time.Since(started).Round(time.Microsecond)
		}
		if shouldAudit {
			entry := AuditEntry{
				Timestamp:  time.Now().UTC().Format(time.RFC3339Nano),
				Connection: s.ConnectionName,
				Driver:     s.Driver,
				Env:        s.Env,
				Database:   s.CurrentDatabase,
				Query:      query,
				ElapsedMs:  elapsed.Milliseconds(),
				Success:    err == nil,
				Error:      redactErrorString(err, s),
			}
			if affectedKnown {
				val := affected
				entry.RowsAffected = &val
			}
			if auditErr := s.AuditStore.appendAudit(entry); auditErr != nil && s.Notice != nil {
				_, _ = fmt.Fprintln(s.Notice, "Audit log:", auditErr)
			}
		}
		if err != nil || !s.Stats {
			return
		}
		w := s.Notice
		if w == nil {
			w = out
		}
		detail := ""
		if affectedKnown {
			detail = fmt.Sprintf("; %d rows affected", affected)
		} else if hasColumns {
			detail = fmt.Sprintf("; %d rows returned", total)
		}
		_, err = fmt.Fprintf(w, "Time: %s%s\n", elapsed, detail)
	}()
	parentCtx := ctx
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	if !s.AllowWrite && isWriteStatement(query, s.syntax()) {
		if s.ReadOnly {
			return fmt.Errorf("write blocked: connection is marked read-only (use --allow-write to override)")
		}
		if strings.EqualFold(s.Env, "prod") {
			if reason, dangerous := dangerousWriteReason(query, s.syntax()); dangerous {
				return fmt.Errorf("%s (use --allow-write to override)", reason)
			}
		}
	}
	beforeOutput := func() {
		if s.BeforeOutput != nil {
			s.BeforeOutput()
		}
	}
	if s.Conn == nil {
		beforeOutput()
		return sql.ErrConnDone
	}
	if (s.Stats || shouldAudit) && affectedStatement(query, s.backend.Syntax()) {
		if executor, ok := s.Conn.(database.ResultExecutor); ok {
			affected, affectedKnown, err = executor.ExecResult(ctx, query, args...)
			beforeOutput()
			if err != nil {
				return err
			}
			if format == "table" {
				_, err = fmt.Fprintln(out, "OK")
			}
			return err
		}
	}
	// Query works for both row-returning SQL and commands; consuming Next also
	// ensures SQLite steps commands which do not return columns.
	rows, err := s.Conn.Query(ctx, query, args...)
	if err != nil {
		beforeOutput()
		return err
	}
	rowsClosed := false
	closeRows := func() error {
		if rowsClosed {
			return nil
		}
		rowsClosed = true
		return rows.Close()
	}
	defer func() {
		beforeOutput()
		closeErr := closeRows()
		if err == nil {
			err = closeErr
		}
	}()
	var csvOut *csv.Writer
	// Keep rows already read when a later row fails, matching JSON's streaming output.
	defer func() {
		if csvOut != nil {
			csvOut.Flush()
		}
	}()
	renderBatch := func(columns []string, rows [][]string) error {
		width := tableWidth(out)
		if s.Expanded {
			return renderExpandedTable(out, columns, rows, width)
		}
		return renderTable(out, columns, rows, width)
	}
	for {
		cols, err := rows.Columns()
		if err != nil {
			return err
		}
		hasColumns = hasColumns || len(cols) > 0
		var tableRows [][]string
		var jsonOut *json.Encoder
		switch format {
		case "csv":
			beforeOutput()
			csvOut = csv.NewWriter(out)
			if len(cols) > 0 {
				if err := csvOut.Write(cols); err != nil {
					return err
				}
			}
		case "json":
			beforeOutput()
			jsonOut = json.NewEncoder(out)
			jsonOut.SetEscapeHTML(false)
		case "tsv":
			beforeOutput()
			if len(cols) > 0 {
				if _, err := fmt.Fprintln(out, tsvLine(cols)); err != nil {
					return err
				}
			}
		}
		count := 0
		truncated := false
		streamed := false
		maxPagerRows := s.MaxPagerRows
		if maxPagerRows <= 0 {
			maxPagerRows = 5000
		}
		batchSize := s.BatchSize
		if batchSize <= 0 {
			batchSize = 500
		}
		maxCell := s.effectiveMaxCellWidth(format)
		var pagerRows [][]string
		for rows.Next() {
			if err := ctx.Err(); err != nil {
				return err
			}
			if s.MaxRows > 0 && count >= s.MaxRows {
				truncated = true
				break
			}
			row, err := rows.Row()
			if err != nil {
				return err
			}
			fields := make([]string, len(cols))
			jsonVals := make([]any, len(cols))
			object := row.Object
			for i, v := range row.Values {
				text, jv := formatCellValue(v, maxCell)
				fields[i] = text
				jsonVals[i] = jv
			}
			if maxCell > 0 && format == "json" {
				if m, ok := object.(map[string]any); ok {
					object = summarizeJSONValue(m, maxCell)
				} else {
					object = database.NewRow(cols, jsonVals).Object
				}
			}
			switch format {
			case "table":
				tableRows = append(tableRows, fields)
				canPage := s.Pager != nil && !s.Expanded && !streamed
				if canPage {
					pagerRows = append(pagerRows, pagerFields(fields, row.Values, maxCell))
				}
				if (!canPage && len(tableRows) >= batchSize) || (canPage && len(tableRows) > maxPagerRows) {
					if canPage {
						streamed = true
						pagerRows = nil
						if s.Notice != nil {
							_, _ = fmt.Fprintf(s.Notice, "Result exceeds pager buffer (%d rows); streaming output directly.\n", maxPagerRows)
						}
					}
					beforeOutput()
					if err := renderBatch(cols, tableRows); err != nil {
						return err
					}
					tableRows = nil
				}
			case "csv":
				if err := csvOut.Write(fields); err != nil {
					return err
				}
			case "json":
				if err := jsonOut.Encode(object); err != nil {
					return err
				}
			case "tsv":
				for i, v := range row.Values {
					if v == nil {
						fields[i] = `\N`
					} else {
						fields[i] = tsvEscaper.Replace(fields[i])
					}
				}
				if _, err := fmt.Fprintln(out, strings.Join(fields, "\t")); err != nil {
					return err
				}
			}
			count++
			total++
		}
		if err := rows.Err(); err != nil {
			return err
		}
		// Close rows before cancel() and before s.Pager blocks so driver query-timeout
		// watchers detach cleanly and do not kill the connection while browsing the pager.
		hasNext := false
		if truncated {
			if err := closeRows(); err != nil {
				return err
			}
			cancel()
		} else {
			hasNext = rows.NextResultSet()
			if !hasNext {
				if err := rows.Err(); err != nil {
					return err
				}
				if err := closeRows(); err != nil {
					return err
				}
				cancel()
			}
		}
		if format == "table" {
			beforeOutput()
			if len(cols) > 0 {
				paged := false
				if s.Pager != nil && !s.Expanded && !streamed {
					var refreshed bool
					var latestSnap pagerSnapshot
					var refreshFn func() (pagerSnapshot, error)
					if !hasNext && isRefreshableQuery(query, s.syntax()) {
						refreshFn = func() (pagerSnapshot, error) {
							snap, rErr := s.querySnapshot(parentCtx, query, args...)
							if rErr == nil {
								refreshed = true
								latestSnap = snap
							}
							return snap, rErr
						}
					}
					var pagerErr error
					elapsed := time.Since(started).Round(time.Microsecond)
					paged, pagerErr = s.Pager(pagerRequest{
						table:     queryTableName(query, s.syntax()),
						columns:   cols,
						rows:      pagerRows,
						elapsed:   elapsed,
						truncated: truncated,
						refresh:   refreshFn,
					})
					if pagerErr != nil {
						return pagerErr
					}
					if paged {
						if refreshed {
							count = len(latestSnap.rows)
							total = count
							queryElapsed = latestSnap.elapsed
							elapsedCaptured = true
							truncated = latestSnap.truncated
						} else {
							queryElapsed = elapsed
							elapsedCaptured = true
						}
					}
				}
				if !paged && (len(tableRows) > 0 || count == 0) {
					if err := renderBatch(cols, tableRows); err != nil {
						return err
					}
				}
				if _, err := fmt.Fprintf(out, "(%d rows)\n", count); err != nil {
					return err
				}
			} else {
				if _, err := fmt.Fprintln(out, "OK"); err != nil {
					return err
				}
			}
		}

		if csvOut != nil {
			csvOut.Flush()
			if err := csvOut.Error(); err != nil {
				return err
			}
		}
		if truncated {
			w := s.Notice
			if w == nil {
				w = out
			}
			_, err := fmt.Fprintf(w, `Result truncated after %d rows (--max-rows / \limit).`+"\n", count)
			return err
		}
		if !hasNext {
			return nil
		}
	}
}

func isRefreshableQuery(query string, syntax database.Syntax) bool {
	if isWriteStatement(query, syntax) {
		return false
	}
	if !syntax.JSONCommands && !syntax.LineCommands && !syntax.HTTPCommands && !syntax.SlashComments {
		switch leadingSQLKeyword(query, syntax) {
		case "WITH", "EXPLAIN":
			return isSafeAutoRetryQuery(query, syntax)
		case "CALL", "EXEC", "EXECUTE", "DO", "BEGIN", "START", "COMMIT", "ROLLBACK", "END", "SET":
			return false
		}
	}
	return true
}

func (s *Session) querySnapshot(ctx context.Context, query string, args ...any) (pagerSnapshot, error) {
	started := time.Now()
	qCtx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	if s.Conn == nil {
		return pagerSnapshot{}, sql.ErrConnDone
	}
	rows, err := s.Conn.Query(qCtx, query, args...)
	if err != nil {
		return pagerSnapshot{}, err
	}
	rowsClosed := false
	closeRows := func() error {
		if rowsClosed {
			return nil
		}
		rowsClosed = true
		return rows.Close()
	}
	defer func() {
		_ = closeRows()
	}()

	cols, err := rows.Columns()
	if err != nil {
		return pagerSnapshot{}, err
	}
	maxPagerRows := s.MaxPagerRows
	if maxPagerRows <= 0 {
		maxPagerRows = 5000
	}
	rowCap := maxPagerRows
	if s.MaxRows > 0 && s.MaxRows < rowCap {
		rowCap = s.MaxRows
	}
	maxCell := s.effectiveMaxCellWidth("table")
	var tableRows [][]string
	truncated := false
	for rows.Next() {
		if err := qCtx.Err(); err != nil {
			return pagerSnapshot{}, err
		}
		if len(tableRows) >= rowCap {
			truncated = true
			break
		}
		row, err := rows.Row()
		if err != nil {
			return pagerSnapshot{}, err
		}
		fields := make([]string, len(cols))
		for i, v := range row.Values {
			text, _ := formatCellValue(v, maxCell)
			fields[i] = text
		}
		tableRows = append(tableRows, pagerFields(fields, row.Values, maxCell))
	}
	if err := rows.Err(); err != nil {
		return pagerSnapshot{}, err
	}
	// Close rows before cancel() so driver timeout watchers detach cleanly.
	if err := closeRows(); err != nil {
		return pagerSnapshot{}, err
	}
	cancel()
	return pagerSnapshot{
		columns:   cols,
		rows:      tableRows,
		elapsed:   time.Since(started).Round(time.Microsecond),
		truncated: truncated,
	}, nil
}

func validFormat(format string) bool {
	return format == "table" || format == "csv" || format == "json" || format == "tsv"
}

// tsvEscaper keeps one record per line; NULL is written as \N so it differs
// from an empty string.
var tsvEscaper = strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\n", `\n`, "\r", `\r`)

func tsvLine(values []string) string {
	escaped := make([]string, len(values))
	for i, value := range values {
		escaped[i] = tsvEscaper.Replace(value)
	}
	return strings.Join(escaped, "\t")
}

func (s *Session) Run(ctx context.Context, input, format string, out io.Writer) error {
	statements, rest, err := splitSQL(input, s.Driver)
	if err != nil {
		return err
	}
	if stripComments(rest, s.Driver) != "" {
		statements = append(statements, rest)
	}
	for _, q := range statements {
		if err := s.Execute(ctx, q, format, out); err != nil {
			return err
		}
	}
	return nil
}

// Metadata is read through the same connection as SQL and transactions.
func (s *Session) Databases(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	return s.backend.Databases(ctx, s.Conn)
}

func (s *Session) Tables(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	return s.backend.Tables(ctx, s.Conn)
}

// ColumnNames lists every column of the current database in one query; ok is
// false when the driver can only read columns per table.
func (s *Session) ColumnNames(ctx context.Context) (names []string, ok bool, err error) {
	backend, ok := s.backend.(database.ColumnNames)
	if !ok {
		return nil, false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	names, err = backend.ColumnNames(ctx, s.Conn)
	return names, true, err
}

func (s *Session) Columns(ctx context.Context, table string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	return s.backend.Columns(ctx, s.Conn, table)
}

// Keep complete JSON only for the pager. Streaming and non-TTY output retain their width limits.
func pagerFields(fields []string, values []any, maxCell int) []string {
	if maxCell <= 0 {
		return fields
	}
	var full []string
	for i, v := range values {
		raw, ok := v.(string)
		if !ok || raw == fields[i] || !jsonContainer(raw) {
			continue
		}
		if full == nil {
			full = append([]string(nil), fields...)
		}
		full[i] = raw
	}
	if full != nil {
		return full
	}
	return fields
}
