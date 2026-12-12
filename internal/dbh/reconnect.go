package dbh

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/benenen/dbh/internal/database"
)

func isBrokenConnectionError(err error) bool {
	return errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone)
}

func isSafeAutoRetryQuery(query string, syntax database.Syntax) bool {
	if syntax.JSONCommands || syntax.LineCommands || syntax.HTTPCommands || syntax.SlashComments {
		return false
	}
	verb := leadingSQLKeyword(query, syntax)
	switch verb {
	case "SELECT", "SHOW", "DESCRIBE", "DESC", "VALUES", "TABLE", "USE":
		return true
	case "WITH", "EXPLAIN":
		for _, tok := range contextTokens(query, syntax) {
			if tok.quoted {
				continue
			}
			switch strings.ToUpper(tok.text) {
			case "INSERT", "UPDATE", "DELETE", "MERGE", "CREATE", "DROP", "ALTER", "TRUNCATE", "REPLACE", "CALL", "EXEC", "EXECUTE", "DO":
				return false
			}
		}
		return true
	default:
		return false
	}
}

type txTracker struct {
	inTx          bool
	autocommitOff bool
}

func (t *txTracker) active() bool {
	return t.inTx || t.autocommitOff
}

func (t *txTracker) reset() {
	t.inTx = false
	t.autocommitOff = false
}

func (t *txTracker) observe(query string, syntax database.Syntax) {
	if syntax.JSONCommands || syntax.LineCommands || syntax.HTTPCommands || syntax.SlashComments {
		return
	}
	var tokens []sqlToken
	for _, tok := range contextTokens(query, syntax) {
		if tok.depth == 0 {
			tokens = append(tokens, tok)
		}
	}
	if len(tokens) == 0 || tokens[0].quoted {
		return
	}
	switch strings.ToUpper(tokens[0].text) {
	case "BEGIN":
		t.inTx = true
	case "START":
		if len(tokens) >= 2 && !tokens[1].quoted && strings.EqualFold(tokens[1].text, "TRANSACTION") {
			t.inTx = true
		}
	case "COMMIT":
		t.inTx = false
	case "ROLLBACK":
		if len(tokens) < 2 || tokens[1].quoted || !strings.EqualFold(tokens[1].text, "TO") {
			t.inTx = false
		}
	case "END":
		if len(tokens) == 1 || (!tokens[1].quoted && (strings.EqualFold(tokens[1].text, "WORK") || strings.EqualFold(tokens[1].text, "TRANSACTION"))) {
			t.inTx = false
		}
	case "SET":
		for i := 1; i < len(tokens)-1; i++ {
			if tokens[i].quoted || !strings.HasSuffix(strings.ToUpper(tokens[i].text), "AUTOCOMMIT") {
				continue
			}
			valIdx := i + 1
			if !tokens[valIdx].quoted && tokens[valIdx].text == "=" {
				valIdx++
			}
			if valIdx >= len(tokens) || tokens[valIdx].quoted {
				continue
			}
			switch strings.ToUpper(tokens[valIdx].text) {
			case "0", "OFF", "FALSE":
				t.autocommitOff = true
			case "1", "ON", "TRUE":
				t.autocommitOff = false
			}
		}
	}
}

func formatReconnectNotice(name, db string) string {
	if db != "" {
		return fmt.Sprintf("Connection lost; reconnected to %s/%s (session state reset).", name, db)
	}
	return fmt.Sprintf("Connection lost; reconnected to %s (session state reset).", name)
}

func printBrokenConnectionHint(errOut io.Writer, err error, inTx bool) {
	if !isBrokenConnectionError(err) {
		return
	}
	if inTx {
		_, _ = fmt.Fprintln(errOut, "Connection lost during a transaction; uncommitted changes were rolled back by the server. Use \\reconnect to start a new session.")
		return
	}
	_, _ = fmt.Fprintln(errOut, "Connection closed. Use \\reconnect to reconnect.")
}

func executeWithAutoReconnect(
	ctx context.Context,
	s *Session,
	p Profile,
	tx *txTracker,
	errOut io.Writer,
	spinnerLabel string,
	allowRetry bool,
	run func(context.Context) error,
) (error, bool) {
	runOnce := func(label string, fn func(context.Context) error) (error, bool) {
		stopSpinner := startSpinner(errOut, label)
		s.BeforeOutput = stopSpinner
		err, interrupted := runInterruptible(ctx, fn)
		stopSpinner()
		s.BeforeOutput = nil
		return err, interrupted
	}

	err, interrupted := runOnce(spinnerLabel, run)
	if interrupted || err == nil || !isBrokenConnectionError(err) || !allowRetry || tx.active() {
		return err, interrupted
	}

	stopRec := startSpinner(errOut, "Reconnecting")
	recErr, recInterrupted := runInterruptible(ctx, func(qCtx context.Context) error {
		return s.Reconnect(qCtx, p)
	})
	stopRec()
	if recInterrupted {
		return nil, true
	}
	if recErr != nil {
		_, _ = fmt.Fprintln(errOut, "Auto-reconnect failed:", recErr)
		return err, false
	}
	tx.reset()
	_, _ = fmt.Fprintln(errOut, formatReconnectNotice(p.Name, s.CurrentDatabase))
	return runOnce(spinnerLabel, run)
}
