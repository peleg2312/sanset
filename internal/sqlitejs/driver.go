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
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"syscall/js"
	"time"

	"github.com/peleg2312/sanset/internal/jsyield"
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
	// The batch of rows read ahead (shim "steps"): per cell a type and a
	// value in nums; text and blob bytes one after another in buf.
	nums []float64
	buf  []byte
	cell int  // next cell in nums
	off  int  // next byte in buf
	left int  // rows left in the batch
	last bool // the batch was the statement's last
	raw  []byte
}

// batchRows is how many rows one crossing into JavaScript reads.
const batchRows = 256

func (r *rows) Columns() []string { return r.cols }

func (r *rows) Close() error {
	if r.done {
		return nil
	}
	r.done = true
	_, err := call("reset", r.s.id)
	return err
}

// fill reads the next batch of rows.
func (r *rows) fill() error {
	// A long scan would hold the page's only thread (jsyield).
	jsyield.Maybe()
	v, err := call("steps", r.s.id, batchRows)
	if err != nil {
		return err
	}
	n := v.Index(0).Int()
	nb, bb := v.Index(1), v.Index(2)
	if cap(r.raw) < nb.Length() {
		r.raw = make([]byte, nb.Length())
	}
	r.raw = r.raw[:nb.Length()]
	js.CopyBytesToGo(r.raw, nb)
	r.nums = r.nums[:0]
	for i := 0; i+8 <= len(r.raw); i += 8 {
		r.nums = append(r.nums, math.Float64frombits(binary.LittleEndian.Uint64(r.raw[i:])))
	}
	if cap(r.buf) < bb.Length() {
		r.buf = make([]byte, bb.Length())
	}
	r.buf = r.buf[:bb.Length()]
	js.CopyBytesToGo(r.buf, bb)
	r.cell, r.off, r.left, r.last = 0, 0, n, n < batchRows
	return nil
}

// Next reads one row from the batch, reading the next batch when it is used up.
func (r *rows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	if r.left == 0 {
		if r.last {
			r.Close()
			return io.EOF
		}
		if err := r.fill(); err != nil {
			return err
		}
		if r.left == 0 {
			r.Close()
			return io.EOF
		}
	}
	r.left--
	for i := range r.cols {
		t, v := int(r.nums[r.cell]), r.nums[r.cell+1]
		r.cell += 2
		var val driver.Value
		switch t {
		case 1:
			val = int64(v)
		case 2:
			val = v
		case 3, 4, 6:
			b := r.buf[r.off : r.off+int(v)]
			r.off += int(v)
			switch t {
			case 3:
				val = string(b)
			case 4:
				val = append([]byte{}, b...)
			default: // an integer beyond 2^53, as decimal text
				n, err := strconv.ParseInt(string(b), 10, 64)
				if err != nil {
					return err
				}
				val = n
			}
		}
		if i < len(dest) {
			dest[i] = val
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
