package dbh

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/benenen/dbh/internal/database"
)

// Describe prints column details and indexes using the current session.
func (s *Session) Describe(ctx context.Context, table, format string, out io.Writer) error {
	origPager := s.Pager
	s.Pager = nil
	defer func() { s.Pager = origPager }()
	metadataCtx, cancel := context.WithTimeout(ctx, s.Timeout)
	query, err := s.backend.ColumnDetails(metadataCtx, s.Conn, table)
	cancel()
	if err != nil {
		return err
	}
	if format == "table" {
		heading := query.Heading
		if heading == "" {
			heading = "Columns:"
		}
		if _, err := fmt.Fprintln(out, heading); err != nil {
			return err
		}
	}
	if err := s.executeArgs(ctx, query.Text, format, out, query.Args...); err != nil {
		return err
	}
	if err := s.Indexes(ctx, table, format, out); !errors.Is(err, database.ErrNoIndexes) {
		return err
	}
	return nil
}

func (s *Session) Indexes(ctx context.Context, table, format string, out io.Writer) error {
	origPager := s.Pager
	s.Pager = nil
	defer func() { s.Pager = origPager }()
	metadataCtx, cancel := context.WithTimeout(ctx, s.Timeout)
	query, err := s.backend.Indexes(metadataCtx, s.Conn, table)
	cancel()
	if err != nil {
		return err
	}
	if format == "table" {
		if _, err := fmt.Fprintln(out, "Indexes:"); err != nil {
			return err
		}
	}
	return s.executeArgs(ctx, query.Text, format, out, query.Args...)
}

func (s *Session) DDL(ctx context.Context, table, format string, out io.Writer) error {
	provider, ok := s.backend.(database.DDLProvider)
	if !ok {
		return fmt.Errorf("DDL export is not supported for %s", s.Driver)
	}
	metadataCtx, cancel := context.WithTimeout(ctx, s.Timeout)
	ddl, err := provider.DDL(metadataCtx, s.Conn, table)
	cancel()
	if err != nil {
		return err
	}
	if s.BeforeOutput != nil {
		s.BeforeOutput()
	}
	if format == "" || format == "raw" {
		_, err := fmt.Fprintln(out, strings.TrimRight(ddl, "\n"))
		return err
	}
	return writeRows(out, []string{"table", "ddl"}, [][]any{{table, ddl}}, format)
}
