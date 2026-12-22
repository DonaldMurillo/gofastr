//go:build js

package wasmdriver

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
)

const (
	tagNull = iota
	tagInt
	tagFloat
	tagText
	tagBlob

	stepHeader  = 21
	flagDone    = 1
	flagPending = 2
	flagChanged = 4

	batchRows  = 256
	batchBytes = 1 << 18
)

type conn struct {
	api
	db    int
	busy  time.Duration
	times timeOptions
	begin string
	tx    context.Context
}

var (
	_ driver.ExecerContext      = (*conn)(nil)
	_ driver.QueryerContext     = (*conn)(nil)
	_ driver.ConnPrepareContext = (*conn)(nil)
	_ driver.ConnBeginTx        = (*conn)(nil)
	_ driver.Pinger             = (*conn)(nil)
	_ driver.Validator          = (*conn)(nil)
	_ driver.SessionResetter    = (*conn)(nil)
	_ driver.StmtExecContext    = (*stmt)(nil)
	_ driver.StmtQueryContext   = (*stmt)(nil)
)

func (c *conn) IsValid() bool                  { return c.db != 0 }
func (c *conn) Ping(ctx context.Context) error { return ctx.Err() }
func (c *conn) Begin() (driver.Tx, error)      { return c.BeginTx(context.Background(), driver.TxOptions{}) }
func (c *conn) Prepare(q string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), q)
}

func (c *conn) ResetSession(context.Context) error {
	if c.db == 0 {
		return driver.ErrBadConn
	}
	return nil
}

func (c *conn) Close() error {
	if c.db == 0 {
		return nil
	}
	db := c.db
	c.db = 0
	pending, err := c.call("close", db)
	if err != nil {
		return err
	}
	return await(pending)
}

func (c *conn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	begin := c.begin
	if opts.ReadOnly {
		begin = "BEGIN"
	}
	if _, err := c.ExecContext(ctx, begin, nil); err != nil {
		return nil, err
	}
	c.tx = ctx
	return c, nil
}

func (c *conn) Commit() error {
	_, err := c.ExecContext(c.tx, "COMMIT", nil)
	if err != nil && c.InTransaction() {
		_ = c.Rollback()
	}
	return err
}

func (c *conn) InTransaction() bool {
	if c.db == 0 {
		return false
	}
	open, err := c.call("inTransaction", c.db)
	return err == nil && open.Bool()
}

func (c *conn) Rollback() error {
	_, err := c.ExecContext(context.Background(), "ROLLBACK", nil)
	return err
}

type result struct{ changes, lastID int64 }

func (r result) LastInsertId() (int64, error) { return r.lastID, nil }
func (r result) RowsAffected() (int64, error) { return r.changes, nil }

// ExecContext and QueryContext run each statement of query in turn, binding
// args from the first to every one, as modernc.org/sqlite does.
func (c *conn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	var last result
	err := c.each(ctx, query, func(s *stmt, _ bool) (bool, error) {
		defer s.finalize()
		r, err := s.exec(ctx, args)
		last = r
		return true, err
	})
	if err != nil {
		return nil, err
	}
	return last, nil
}

func (c *conn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	var found *rows
	err := c.each(ctx, query, func(s *stmt, final bool) (bool, error) {
		if !final {
			defer s.finalize()
			_, err := s.exec(ctx, args)
			return true, err
		}
		r, err := s.query(ctx, args)
		if err != nil {
			s.finalize()
			return false, err
		}
		r.owned, found = true, r
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	if found == nil {
		return &rows{done: true}, nil
	}
	return found, nil
}

func (c *conn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if c.db == 0 {
		return nil, driver.ErrBadConn
	}
	s, next, err := c.compile(ctx, []byte(query), 0)
	if err != nil {
		return nil, err
	}
	if s != nil && blank(query[next:]) {
		s.script = query
		return s, nil
	}
	if s != nil {
		s.finalize()
	}
	return &stmt{c: c, script: query}, nil
}

// blank reports whether sql holds no statement, only spaces and comments.
func blank(sql string) bool {
	for {
		sql = strings.TrimLeft(sql, " \t\r\n\f;")
		switch {
		case sql == "":
			return true
		case strings.HasPrefix(sql, "--"):
			_, sql, _ = strings.Cut(sql, "\n")
		case strings.HasPrefix(sql, "/*"):
			_, sql, _ = strings.Cut(sql[2:], "*/")
		default:
			return false
		}
	}
}

func (c *conn) each(ctx context.Context, query string, run func(s *stmt, final bool) (bool, error)) error {
	if c.db == 0 {
		return driver.ErrBadConn
	}
	sql := []byte(query)
	for at := 0; at < len(sql); {
		if err := ctx.Err(); err != nil {
			return err
		}
		s, next, err := c.compile(ctx, sql, at)
		if err != nil {
			return err
		}
		at = next
		if s == nil {
			continue
		}
		if more, err := run(s, blank(query[at:])); err != nil || !more {
			return err
		}
	}
	return nil
}

// saved waits until what the call that ended with err committed is stored.
func (c *conn) saved(err error) error {
	if unsaved := await(c.Get("pending")); unsaved != nil {
		return errors.Join(err, unsaved)
	}
	return err
}

func (c *conn) compile(ctx context.Context, sql []byte, at int) (*stmt, int, error) {
	if bytes.IndexByte(sql, 0) >= 0 {
		return nil, 0, errors.New("sqlite: the statement holds a NUL byte")
	}
	var b []byte
	err := c.waitForLock(ctx, func() error {
		v, err := c.call("prepare", c.db, bytesToJS(sql), at)
		if err == nil {
			b = bytesFromJS(v)
		}
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	handle, next := int(binary.LittleEndian.Uint32(b)), int(binary.LittleEndian.Uint32(b[4:]))
	if handle == 0 {
		return nil, max(next, at+1), nil
	}
	s := &stmt{c: c, handle: handle}
	s.describe(b[8:])
	if m := busyPragma.FindSubmatch(sql[at:next]); m != nil {
		s.finalize()
		if ms, err := strconv.ParseInt(string(m[1]), 10, 32); err == nil {
			c.busy = time.Duration(max(ms, 0)) * time.Millisecond
		}
		s, _, err = c.compile(ctx, fmt.Appendf(nil, "SELECT %d AS timeout", c.busy.Milliseconds()), 0)
		return s, next, err
	}
	return s, next, nil
}

type column struct{ name, decl string }

// stmt is a prepared statement. A script, which has no handle, is compiled
// each time it runs, and so is a statement whose last rows are still being read.
type stmt struct {
	c       *conn
	handle  int
	script  string
	reading bool
	columns []column
	params  []string
}

func (s *stmt) describe(b []byte) {
	take := func() string {
		n := binary.LittleEndian.Uint32(b)
		text := string(b[4 : 4+n])
		b = b[4+n:]
		return text
	}
	columns, params := binary.LittleEndian.Uint32(b), binary.LittleEndian.Uint32(b[4:])
	b = b[8:]
	s.columns, s.params = make([]column, columns), make([]string, params)
	for i := range s.columns {
		s.columns[i] = column{name: take(), decl: strings.ToUpper(take())}
	}
	for i := range s.params {
		s.params[i] = take()
	}
}

func (s *stmt) finalize() {
	if s.handle != 0 && s.c.db != 0 {
		_, _ = s.c.call("finalize", s.handle)
	}
	s.handle = 0
}

func (s *stmt) Close() error {
	s.finalize()
	return nil
}

func (s *stmt) NumInput() int { return -1 }

func (s *stmt) Exec(args []driver.Value) (driver.Result, error) {
	return s.ExecContext(context.Background(), named(args))
}

func (s *stmt) Query(args []driver.Value) (driver.Rows, error) {
	return s.QueryContext(context.Background(), named(args))
}

func named(args []driver.Value) []driver.NamedValue {
	out := make([]driver.NamedValue, len(args))
	for i, v := range args {
		out[i] = driver.NamedValue{Ordinal: i + 1, Value: v}
	}
	return out
}

func (s *stmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	if s.c.db != 0 && (s.handle == 0 || s.reading) {
		return s.c.ExecContext(ctx, s.script, args)
	}
	return s.exec(ctx, args)
}

func (s *stmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	if s.c.db != 0 && (s.handle == 0 || s.reading) {
		return s.c.QueryContext(ctx, s.script, args)
	}
	return s.query(ctx, args)
}

func (s *stmt) exec(ctx context.Context, args []driver.NamedValue) (result, error) {
	r, err := s.query(ctx, args)
	if err != nil {
		return result{}, err
	}
	for !r.done {
		if err := r.fetch(); err != nil {
			return result{}, errors.Join(err, r.Close())
		}
	}
	return r.result, nil
}

func (s *stmt) query(ctx context.Context, args []driver.NamedValue) (*rows, error) {
	if s.c.db == 0 {
		return nil, driver.ErrBadConn
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	bound, err := s.encode(args)
	if err != nil {
		return nil, err
	}
	if _, err := s.c.call("bind", s.handle, bytesToJS(bound)); err != nil {
		return nil, err
	}
	r := &rows{s: s, ctx: ctx}
	if err := s.c.waitForLock(ctx, r.fetch); err != nil {
		return nil, err
	}
	s.reading = !r.done
	return r, nil
}

func (s *stmt) encode(args []driver.NamedValue) ([]byte, error) {
	if len(s.params) == 0 {
		return nil, nil
	}
	b := make([]byte, 0, 16*len(s.params))
	for i, name := range s.params {
		v, err := argument(args, name, i+1)
		if err != nil {
			return nil, err
		}
		if t, ok := v.(time.Time); ok {
			v = s.c.times.bind(t)
		}
		if b, err = appendValue(b, v); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// argument finds the value of parameter index the way modernc.org/sqlite does:
// ?3 and $3 name the third argument, and any other name a sql.Named one.
func argument(args []driver.NamedValue, name string, index int) (driver.Value, error) {
	if name == "" {
		if index <= len(args) && args[index-1].Ordinal == index {
			return args[index-1].Value, nil
		}
		return nil, fmt.Errorf("missing argument with index %d", index)
	}
	if name[0] == '?' || name[0] == '$' {
		if n, err := strconv.Atoi(name[1:]); err == nil && n >= 1 && n <= len(args) && args[n-1].Ordinal == n {
			return args[n-1].Value, nil
		}
	}
	for _, a := range args {
		if a.Name != "" && a.Name == name[1:] {
			return a.Value, nil
		}
	}
	return nil, fmt.Errorf("missing named argument %q", name[1:])
}

func appendValue(b []byte, v any) ([]byte, error) {
	sized := func(tag byte, n int) []byte { return binary.LittleEndian.AppendUint32(append(b, tag), uint32(n)) }
	switch x := v.(type) {
	case nil:
		return append(b, tagNull), nil
	case int64:
		return binary.LittleEndian.AppendUint64(append(b, tagInt), uint64(x)), nil
	case bool:
		n := uint64(0)
		if x {
			n = 1
		}
		return binary.LittleEndian.AppendUint64(append(b, tagInt), n), nil
	case float64:
		return binary.LittleEndian.AppendUint64(append(b, tagFloat), math.Float64bits(x)), nil
	case string:
		return append(sized(tagText, len(x)), x...), nil
	case []byte:
		if x == nil {
			return append(b, tagNull), nil
		}
		return append(sized(tagBlob, len(x)), x...), nil
	}
	return nil, fmt.Errorf("sqlite: invalid driver.Value type %T", v)
}

type rows struct {
	s      *stmt
	ctx    context.Context
	batch  []byte
	left   uint32
	done   bool
	owned  bool
	result result
}

func (r *rows) fetch() error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	v, err := r.s.c.call("step", r.s.handle, batchRows, batchBytes)
	if err != nil {
		return r.s.c.saved(err)
	}
	b := bytesFromJS(v)
	flags := b[0]
	r.left = binary.LittleEndian.Uint32(b[1:])
	r.batch = b[stepHeader:]
	if flags&flagChanged != 0 {
		d, err := r.s.c.call("describe", r.s.handle)
		if err != nil {
			return err
		}
		r.s.describe(bytesFromJS(d))
	}
	if flags&flagDone != 0 {
		r.done, r.s.reading = true, false
		r.result = result{changes: int64(binary.LittleEndian.Uint64(b[5:])), lastID: int64(binary.LittleEndian.Uint64(b[13:]))}
	}
	if flags&flagPending != 0 {
		return r.s.c.saved(nil)
	}
	return nil
}

func (r *rows) Columns() []string {
	if r.s == nil {
		return nil
	}
	names := make([]string, len(r.s.columns))
	for i, c := range r.s.columns {
		names[i] = c.name
	}
	return names
}

func (r *rows) ColumnTypeDatabaseTypeName(i int) string { return r.s.columns[i].decl }

func (r *rows) Close() error {
	if r.s == nil {
		return nil
	}
	s := r.s
	r.s, s.reading = &stmt{columns: s.columns}, r.done && s.reading
	var err error
	if !r.done && s.c.db != 0 {
		r.done = true
		_, err = s.c.call("reset", s.handle)
		err = s.c.saved(err)
	}
	r.left = 0
	if r.owned {
		s.finalize()
	}
	return err
}

func (r *rows) Next(dest []driver.Value) error {
	for r.left == 0 {
		if r.done {
			return io.EOF
		}
		if r.s.c.db == 0 {
			return driver.ErrBadConn
		}
		if err := r.fetch(); err != nil {
			return err
		}
	}
	r.left--
	for i := range dest {
		dest[i] = r.value(r.s.columns[i].decl)
	}
	return nil
}

func (r *rows) value(decl string) driver.Value {
	tag := r.batch[0]
	r.batch = r.batch[1:]
	switch tag {
	case tagInt:
		v := int64(binary.LittleEndian.Uint64(r.batch))
		r.batch = r.batch[8:]
		if r.s.c.times.fromInt && isTimeType(decl) {
			return r.s.c.times.integerTime(v)
		}
		return v
	case tagFloat:
		v := math.Float64frombits(binary.LittleEndian.Uint64(r.batch))
		r.batch = r.batch[8:]
		return v
	case tagText, tagBlob:
		n := binary.LittleEndian.Uint32(r.batch)
		data := r.batch[4 : 4+n : 4+n]
		r.batch = r.batch[4+n:]
		if tag == tagBlob {
			return data
		}
		text := string(data)
		if isTimeType(decl) || decl == "" && r.s.c.times.fromText {
			if t, ok := r.s.c.times.parse(text); ok {
				return t
			}
		}
		return text
	}
	return nil
}
