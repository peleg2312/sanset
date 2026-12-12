package topology

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
)

// OpenShadowed opens a snapshot read-only, as Open does, with temporary
// views laid over some of its tables on every connection: views is
// table -> the SELECT that replaces it (reading the real table as
// main.<table>). SQLite looks names up in the temp schema first, so every
// read of the snapshot sees the view instead of the table; the file is
// never written (temp objects live in memory, per connection).
//
// Game days use it for a simulated game's inventory facts (a zone member
// removed, dead paths, a port-channel member down): only that game's
// practice view opens it (api gameday_inv.go). It keeps at most 4
// connections and builds no search index ahead of time.
func OpenShadowed(path string, views map[string]string) (*Snapshot, error) {
	dsn := "file:" + path + strings.ReplaceAll(readDSN, "&_pragma=query_only(1)", "")
	probe, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	drv := probe.Driver()
	probe.Close()
	var ddl []string
	for t, sel := range views {
		if !isIdent(t) {
			return nil, fmt.Errorf("shadow: bad table name %q", t)
		}
		ddl = append(ddl, "CREATE TEMP VIEW "+t+" AS "+sel)
	}
	ddl = append(ddl, "PRAGMA query_only=1")
	db := sql.OpenDB(&shadowConnector{drv: drv, dsn: dsn, ddl: ddl})
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	var v string
	if err := db.QueryRow("SELECT value FROM meta WHERE key='schema_version'").Scan(&v); err != nil {
		db.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	if v != fmt.Sprint(SchemaVersion) {
		db.Close()
		return nil, fmt.Errorf("open %s: schema %s, this build reads %d", path, v, SchemaVersion)
	}
	return &Snapshot{db: newStmtDB(db)}, nil
}

func isIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, c := range s {
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || i > 0 && c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// shadowConnector opens a connection and lays the views over it.
type shadowConnector struct {
	drv driver.Driver
	dsn string
	ddl []string
}

func (c *shadowConnector) Connect(ctx context.Context) (driver.Conn, error) {
	cn, err := c.drv.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	for _, q := range c.ddl {
		if err := execConn(ctx, cn, q); err != nil {
			cn.Close()
			return nil, fmt.Errorf("shadow: %s: %w", firstWords(q), err)
		}
	}
	return cn, nil
}

func (c *shadowConnector) Driver() driver.Driver { return c.drv }

func execConn(ctx context.Context, cn driver.Conn, q string) error {
	if ex, ok := cn.(driver.ExecerContext); ok {
		_, err := ex.ExecContext(ctx, q, nil)
		return err
	}
	st, err := cn.Prepare(q)
	if err != nil {
		return err
	}
	defer st.Close()
	if ex, ok := st.(driver.StmtExecContext); ok {
		_, err = ex.ExecContext(ctx, nil)
		return err
	}
	return errors.New("the driver cannot run a statement")
}

func firstWords(q string) string {
	if len(q) > 60 {
		return q[:60] + "..."
	}
	return q
}

// TableColumns lists a table's columns in order, as the file has them
// (not a shadow view's).
func (s *Snapshot) TableColumns(ctx context.Context, table string) ([]string, error) {
	var out []string
	err := s.each(ctx, "SELECT name FROM pragma_table_info(?, 'main') ORDER BY cid", func(rs *sql.Rows) error {
		var n string
		if err := rs.Scan(&n); err != nil {
			return err
		}
		out = append(out, n)
		return nil
	}, table)
	return out, err
}
