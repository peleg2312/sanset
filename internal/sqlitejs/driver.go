//go:build js && wasm

// Package sqlitejs is a database/sql driver named "sqlite" for the browser
// demo build (GOOS=js). It calls SQLite's own WebAssembly build through a small
// JavaScript shim, globalThis.sansetSQL (web/demo/sqlshim.js), because the
// pure-Go driver the real binary uses does not build for js/wasm.
// Never part of the shipped binary.
package sqlitejs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"syscall/js"
	"time"
)

func init() { sql.Register("sqlite", Driver{}) }

// Driver opens connections through globalThis.sansetSQL.
type Driver struct{}

func shim() js.Value { return js.Global().Get("sansetSQL") }

// call runs a shim function; the shim returns {e: message} instead of throwing.
func call(fn string, args ...any) (js.Value, error) {
	v := shim().Call(fn, args...)
	if v.Type() == js.TypeObject {
		if e := v.Get("e"); e.Type() == js.TypeString {
			return js.Undefined(), errors.New("sqlite: " + e.String())
		}
	}
	return v, nil
}

// Open takes the DSNs the topology package uses:
// file:PATH?mode=ro&_pragma=name(value)&...
func (Driver) Open(dsn string) (driver.Conn, error) {
	path, query, _ := strings.Cut(strings.TrimPrefix(dsn, "file:"), "?")
	id, err := call("open", path)
	if err != nil {
		return nil, err
	}
	c := &conn{id: id.Int()}
	for _, kv := range strings.Split(query, "&") {
		k, v, _ := strings.Cut(kv, "=")
		if k != "_pragma" {
			continue
		}
		name, val, _ := strings.Cut(strings.TrimSuffix(v, ")"), "(")
		if _, err := call("exec", c.id, fmt.Sprintf("PRAGMA %s=%s", name, val)); err != nil {
			c.Close()
			return nil, err
		}
	}
	return c, nil
}

type conn struct{ id int }

func (c *conn) Prepare(q string) (driver.Stmt, error) {
	id, err := call("prepare", c.id, q)
	if err != nil {
		return nil, err
	}
	return &stmt{c: c, id: id.Int(), q: q}, nil
}

func (c *conn) Close() error {
	_, err := call("close", c.id)
	return err
}

func (c *conn) Begin() (driver.Tx, error) { return c.BeginTx(context.Background(), driver.TxOptions{}) }

func (c *conn) BeginTx(_ context.Context, _ driver.TxOptions) (driver.Tx, error) {
	if _, err := call("exec", c.id, "BEGIN"); err != nil {
		return nil, err
	}
	return tx{c}, nil
}

// ExecContext without arguments may hold several statements (schema scripts).
func (c *conn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if len(args) > 0 {
		return nil, driver.ErrSkip
	}
	if _, err := call("exec", c.id, q); err != nil {
		return nil, err
	}
	r, err := call("changes", c.id)
	if err != nil {
		return nil, err
	}
	return result{r.Index(0).Int(), int64(r.Index(1).Float())}, nil
}

type tx struct{ c *conn }

func (t tx) Commit() error {
	_, err := call("exec", t.c.id, "COMMIT")
	return err
}

func (t tx) Rollback() error {
	_, err := call("exec", t.c.id, "ROLLBACK")
	return err
}

type result struct {
	changes int
	last    int64
}

func (r result) LastInsertId() (int64, error) { return r.last, nil }
func (r result) RowsAffected() (int64, error) { return int64(r.changes), nil }

type stmt struct {
	c  *conn
	id int
	q  string
}

func (s *stmt) Close() error {
	_, err := call("finalize", s.id)
	return err
}

func (s *stmt) NumInput() int { return -1 }

func (s *stmt) bind(args []driver.Value) error {
	vals := make([]any, len(args))
	for i, a := range args {
		v, err := toJS(a)
		if err != nil {
			return err
		}
		vals[i] = v
	}
	_, err := call("bind", s.id, js.ValueOf(vals))
	return err
}

func (s *stmt) Exec(args []driver.Value) (driver.Result, error) {
	vals := make([]any, len(args))
	for i, a := range args {
		v, err := toJS(a)
		if err != nil {
			return nil, err
		}
		vals[i] = v
	}
	r, err := call("run", s.id, js.ValueOf(vals)) // bind and run in one crossing
	if err != nil {
		return nil, err
	}
	return result{r.Index(0).Int(), int64(r.Index(1).Float())}, nil
}

func (s *stmt) Query(args []driver.Value) (driver.Rows, error) {
	if err := s.bind(args); err != nil {
		return nil, err
	}
	cols, err := call("columns", s.id)
	if err != nil {
		return nil, err
	}
	names := make([]string, cols.Length())
	for i := range names {
		names[i] = cols.Index(i).String()
	}
	return &rows{s: s, cols: names}, nil
}

type rows struct {
	s    *stmt
	cols []string
	done bool
}

func (r *rows) Columns() []string { return r.cols }

func (r *rows) Close() error {
	if r.done {
		return nil
	}
	r.done = true
	_, err := call("reset", r.s.id)
	return err
}

// Next reads one row: the shim returns [type, value, type, value, ...] or null.
func (r *rows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	row, err := call("step", r.s.id)
	if err != nil {
		return err
	}
	if row.IsNull() {
		r.Close()
		return io.EOF
	}
	for i := range dest {
		t, v := row.Index(2*i).Int(), row.Index(2*i+1)
		switch t {
		case 1: // integer that fits a JS number
			dest[i] = int64(v.Float())
		case 6: // integer as decimal text (did not fit)
			n, err := strconv.ParseInt(v.String(), 10, 64)
			if err != nil {
				return err
			}
			dest[i] = n
		case 2:
			dest[i] = v.Float()
		case 3:
			dest[i] = v.String()
		case 4:
			b := make([]byte, v.Get("length").Int())
			js.CopyBytesToGo(b, v)
			dest[i] = b
		default:
			dest[i] = nil
		}
	}
	return nil
}

const maxSafe = 1<<53 - 1

func toJS(a driver.Value) (any, error) {
	switch v := a.(type) {
	case nil:
		return nil, nil
	case int64:
		if v > maxSafe || v < -maxSafe {
			return js.Global().Get("BigInt").Invoke(strconv.FormatInt(v, 10)), nil
		}
		return float64(v), nil
	case float64:
		if math.IsNaN(v) {
			return nil, nil
		}
		return v, nil
	case bool:
		if v {
			return 1, nil
		}
		return 0, nil
	case string:
		return v, nil
	case []byte:
		u := js.Global().Get("Uint8Array").New(len(v))
		js.CopyBytesToJS(u, v)
		return u, nil
	case time.Time:
		return v.Format("2006-01-02 15:04:05.999999999-07:00"), nil
	}
	return nil, fmt.Errorf("sqlite: cannot bind %T", a)
}
