package topology

import (
	"context"
	"database/sql"
	"strings"
	"sync"
)

// stmtDB is a snapshot's database with its statements prepared once. A
// snapshot never changes, so a prepared statement stays valid for its life.
// Under load (hundreds of VM pages a second on a bad day) SQLite spent a
// fifth of the API's CPU parsing the same SQL again on every call.
//
// Only the first stmtCacheMax distinct texts are kept: queries that build an
// IN (...) list per call differ every time and run unprepared past that.
type stmtDB struct {
	*sql.DB
	mu    sync.Mutex
	stmts map[string]*sql.Stmt
}

const stmtCacheMax = 512

func newStmtDB(db *sql.DB) *stmtDB { return &stmtDB{DB: db, stmts: map[string]*sql.Stmt{}} }

// stmt returns the prepared statement for q, or nil to run q unprepared.
func (d *stmtDB) stmt(ctx context.Context, q string) *sql.Stmt {
	d.mu.Lock()
	st, ok := d.stmts[q]
	full := len(d.stmts) >= stmtCacheMax
	d.mu.Unlock()
	if ok {
		return st
	}
	if full || strings.Count(q, "?") > 16 { // an IN list built per call: not worth a slot
		return nil
	}
	st, err := d.DB.PrepareContext(context.WithoutCancel(ctx), q)
	if err != nil {
		return nil // let the plain call report the error
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if prev, ok := d.stmts[q]; ok { // prepared twice at once: keep one
		st.Close()
		return prev
	}
	d.stmts[q] = st
	return st
}

func (d *stmtDB) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	if st := d.stmt(ctx, q); st != nil {
		return st.QueryContext(ctx, args...)
	}
	return d.DB.QueryContext(ctx, q, args...)
}

func (d *stmtDB) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	if st := d.stmt(ctx, q); st != nil {
		return st.QueryRowContext(ctx, args...)
	}
	return d.DB.QueryRowContext(ctx, q, args...)
}

func (d *stmtDB) QueryRow(q string, args ...any) *sql.Row {
	return d.QueryRowContext(context.Background(), q, args...)
}

// Close closes the statements, then the database.
func (d *stmtDB) Close() error {
	d.mu.Lock()
	for _, st := range d.stmts {
		st.Close()
	}
	d.stmts = map[string]*sql.Stmt{}
	d.mu.Unlock()
	return d.DB.Close()
}
