package devpeek

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	mrand "math/rand/v2"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// OpenDB works like sql.Open, and reports every query made with a request's
// context as a database span of that request: its SQL text, duration, error
// and the line of your code that ran it.
//
//	db, err := devpeek.OpenDB("pgx", os.Getenv("DATABASE_URL"))
//
// It returns a normal *sql.DB backed by the same driver, so sqlx, sqlc, GORM,
// bun and ent work on top of it unchanged. Queries run exactly as before:
// Devpeek only reads the clock before and after, and sends what it measured
// in the background.
//
// A query is linked to a browser request when it gets the request's context
// (db.QueryContext(r.Context(), …)) inside a handler wrapped with Handler.
// Queries without one are not recorded. With DEVPEEK_DISABLE=1, OpenDB is
// sql.Open.
func OpenDB(driverName, dataSourceName string) (*sql.DB, error) {
	if envDisabled() {
		return sql.Open(driverName, dataSourceName)
	}
	probe, err := sql.Open(driverName, dataSourceName)
	if err != nil {
		return nil, err
	}
	drv := probe.Driver()
	_ = probe.Close() // sql.Open doesn't connect; this only releases the probe
	var c driver.Connector
	if dc, ok := drv.(driver.DriverContext); ok {
		if c, err = dc.OpenConnector(dataSourceName); err != nil {
			return nil, err
		}
	} else {
		c = dsnConnector{dsn: dataSourceName, drv: drv}
	}
	return sql.OpenDB(&connector{c: c}), nil
}

// OpenDBConnector is OpenDB for code that opens the database from a
// driver.Connector (sql.OpenDB), for example pgx's stdlib.GetConnector:
//
//	db := devpeek.OpenDBConnector(stdlib.GetConnector(*cfg))
func OpenDBConnector(c driver.Connector) *sql.DB {
	if envDisabled() {
		return sql.OpenDB(c)
	}
	return sql.OpenDB(&connector{c: c})
}

// ---- connector ----

type dsnConnector struct {
	dsn string
	drv driver.Driver
}

func (c dsnConnector) Connect(context.Context) (driver.Conn, error) { return c.drv.Open(c.dsn) }
func (c dsnConnector) Driver() driver.Driver                        { return c.drv }

type connector struct{ c driver.Connector }

func (c *connector) Connect(ctx context.Context) (driver.Conn, error) {
	cn, err := c.c.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &conn{c: cn}, nil
}

func (c *connector) Driver() driver.Driver { return c.c.Driver() }

// Close is called by sql.DB.Close.
func (c *connector) Close() error {
	if cl, ok := c.c.(io.Closer); ok {
		return cl.Close()
	}
	return nil
}

// ---- conn ----

// conn wraps a driver connection. Every optional interface database/sql
// looks for is implemented, and falls back exactly as database/sql would when
// the driver doesn't have it (or returns driver.ErrSkip to make it fall back).
type conn struct{ c driver.Conn }

func (c *conn) Prepare(query string) (driver.Stmt, error) {
	si, err := c.c.Prepare(query)
	if err != nil {
		return nil, err
	}
	return wrapStmt(si, query, c), nil
}

func (c *conn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	var si driver.Stmt
	var err error
	if p, ok := c.c.(driver.ConnPrepareContext); ok {
		si, err = p.PrepareContext(ctx, query)
	} else {
		si, err = c.c.Prepare(query)
		if err == nil {
			select {
			default:
			case <-ctx.Done():
				si.Close()
				return nil, ctx.Err()
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return wrapStmt(si, query, c), nil
}

func (c *conn) Close() error { return c.c.Close() }

func (c *conn) Begin() (driver.Tx, error) { return c.c.Begin() } //nolint:staticcheck // required by driver.Conn

func (c *conn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if b, ok := c.c.(driver.ConnBeginTx); ok {
		return b.BeginTx(ctx, opts)
	}
	// What database/sql does for drivers without BeginTx.
	if opts.Isolation != driver.IsolationLevel(sql.LevelDefault) {
		return nil, errors.New("sql: driver does not support non-default isolation level")
	}
	if opts.ReadOnly {
		return nil, errors.New("sql: driver does not support read-only transactions")
	}
	tx, err := c.c.Begin() //nolint:staticcheck
	if err == nil {
		select {
		default:
		case <-ctx.Done():
			tx.Rollback()
			return nil, ctx.Err()
		}
	}
	return tx, err
}

func (c *conn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	run := func() (driver.Rows, error) {
		if q, ok := c.c.(driver.QueryerContext); ok {
			return q.QueryContext(ctx, query, args)
		}
		q, ok := c.c.(driver.Queryer) //nolint:staticcheck
		if !ok {
			return nil, driver.ErrSkip // database/sql prepares a statement instead
		}
		dargs, err := namedValueToValue(args)
		if err != nil {
			return nil, err
		}
		select {
		default:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return q.Query(query, dargs)
	}
	sp := startQuery(ctx, query)
	if sp == nil {
		return run()
	}
	rows, err := run()
	if err != nil {
		sp.end(err)
		return nil, err
	}
	return wrapRows(rows, sp), nil
}

func (c *conn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	run := func() (driver.Result, error) {
		if e, ok := c.c.(driver.ExecerContext); ok {
			return e.ExecContext(ctx, query, args)
		}
		e, ok := c.c.(driver.Execer) //nolint:staticcheck
		if !ok {
			return nil, driver.ErrSkip
		}
		dargs, err := namedValueToValue(args)
		if err != nil {
			return nil, err
		}
		select {
		default:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return e.Exec(query, dargs)
	}
	sp := startQuery(ctx, query)
	res, err := run()
	sp.end(err)
	return res, err
}

func (c *conn) Ping(ctx context.Context) error {
	if p, ok := c.c.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *conn) ResetSession(ctx context.Context) error {
	if r, ok := c.c.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *conn) IsValid() bool {
	if v, ok := c.c.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

func (c *conn) CheckNamedValue(nv *driver.NamedValue) error {
	if n, ok := c.c.(driver.NamedValueChecker); ok {
		return n.CheckNamedValue(nv)
	}
	return driver.ErrSkip // database/sql's default conversion
}

// ---- statements ----

type stmt struct {
	s     driver.Stmt
	query string
	conn  *conn
}

// stmtCC is a stmt whose driver statement converts its own arguments
// (driver.ColumnConverter); database/sql only uses that when it exists.
type stmtCC struct{ *stmt }

func (s stmtCC) ColumnConverter(idx int) driver.ValueConverter {
	return s.s.(driver.ColumnConverter).ColumnConverter(idx) //nolint:staticcheck
}

func wrapStmt(si driver.Stmt, query string, c *conn) driver.Stmt {
	s := &stmt{s: si, query: query, conn: c}
	if _, ok := si.(driver.ColumnConverter); ok { //nolint:staticcheck
		return stmtCC{s}
	}
	return s
}

func (s *stmt) Close() error  { return s.s.Close() }
func (s *stmt) NumInput() int { return s.s.NumInput() }

func (s *stmt) Exec(args []driver.Value) (driver.Result, error) { return s.s.Exec(args) } //nolint:staticcheck

func (s *stmt) Query(args []driver.Value) (driver.Rows, error) { return s.s.Query(args) } //nolint:staticcheck

func (s *stmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	sp := startQuery(ctx, s.query)
	var res driver.Result
	var err error
	if e, ok := s.s.(driver.StmtExecContext); ok {
		res, err = e.ExecContext(ctx, args)
	} else {
		var dargs []driver.Value
		if dargs, err = namedValueToValue(args); err == nil {
			select {
			default:
				res, err = s.s.Exec(dargs) //nolint:staticcheck
			case <-ctx.Done():
				err = ctx.Err()
			}
		}
	}
	sp.end(err)
	return res, err
}

func (s *stmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	sp := startQuery(ctx, s.query)
	var rows driver.Rows
	var err error
	if q, ok := s.s.(driver.StmtQueryContext); ok {
		rows, err = q.QueryContext(ctx, args)
	} else {
		var dargs []driver.Value
		if dargs, err = namedValueToValue(args); err == nil {
			select {
			default:
				rows, err = s.s.Query(dargs) //nolint:staticcheck
			case <-ctx.Done():
				err = ctx.Err()
			}
		}
	}
	if err != nil || sp == nil {
		sp.end(err)
		return rows, err
	}
	return wrapRows(rows, sp), nil
}

func (s *stmt) CheckNamedValue(nv *driver.NamedValue) error {
	// database/sql asks the statement first, then the connection.
	if n, ok := s.s.(driver.NamedValueChecker); ok {
		return n.CheckNamedValue(nv)
	}
	return s.conn.CheckNamedValue(nv)
}

func namedValueToValue(named []driver.NamedValue) ([]driver.Value, error) {
	dargs := make([]driver.Value, len(named))
	for n, param := range named {
		if len(param.Name) > 0 {
			return nil, errors.New("sql: driver does not support the use of Named Parameters")
		}
		dargs[n] = param.Value
	}
	return dargs, nil
}

// ---- rows ----

// rows ends the query's span when the result is closed, so the time spent
// reading rows counts too.
type rows struct {
	r  driver.Rows
	sp *querySpan
}

// rowsNRS is rows for drivers that support multiple result sets.
type rowsNRS struct{ *rows }

func (r rowsNRS) HasNextResultSet() bool {
	return r.r.(driver.RowsNextResultSet).HasNextResultSet()
}

func (r rowsNRS) NextResultSet() error {
	return r.r.(driver.RowsNextResultSet).NextResultSet()
}

func wrapRows(rs driver.Rows, sp *querySpan) driver.Rows {
	w := &rows{r: rs, sp: sp}
	if _, ok := rs.(driver.RowsNextResultSet); ok {
		return rowsNRS{w}
	}
	return w
}

func (r *rows) Columns() []string { return r.r.Columns() }

func (r *rows) Close() error {
	err := r.r.Close()
	r.sp.end(err)
	return err
}

func (r *rows) Next(dest []driver.Value) error {
	err := r.r.Next(dest)
	if err != nil && err != io.EOF {
		r.sp.fail(err)
	}
	return err
}

// The column type methods return what database/sql uses when a driver
// doesn't implement them.

func (r *rows) ColumnTypeScanType(i int) reflect.Type {
	if p, ok := r.r.(driver.RowsColumnTypeScanType); ok {
		return p.ColumnTypeScanType(i)
	}
	return reflect.TypeFor[any]()
}

func (r *rows) ColumnTypeDatabaseTypeName(i int) string {
	if p, ok := r.r.(driver.RowsColumnTypeDatabaseTypeName); ok {
		return p.ColumnTypeDatabaseTypeName(i)
	}
	return ""
}

func (r *rows) ColumnTypeLength(i int) (int64, bool) {
	if p, ok := r.r.(driver.RowsColumnTypeLength); ok {
		return p.ColumnTypeLength(i)
	}
	return 0, false
}

func (r *rows) ColumnTypeNullable(i int) (nullable, ok bool) {
	if p, ok := r.r.(driver.RowsColumnTypeNullable); ok {
		return p.ColumnTypeNullable(i)
	}
	return false, false
}

func (r *rows) ColumnTypePrecisionScale(i int) (precision, scale int64, ok bool) {
	if p, ok := r.r.(driver.RowsColumnTypePrecisionScale); ok {
		return p.ColumnTypePrecisionScale(i)
	}
	return 0, 0, false
}

// ---- spans ----

type querySpan struct {
	rs    *reqSpan
	query string
	start time.Time
	where string
	mu    sync.Mutex
	err   error
	done  bool
}

// startQuery starts timing a query, or returns nil when ctx doesn't belong
// to a request handled by Handler (or Devpeek is disabled).
func startQuery(ctx context.Context, query string) *querySpan {
	rs := fromContext(ctx)
	if rs == nil || rs.client == nil || rs.client.disabled {
		return nil
	}
	now := time.Now()
	return &querySpan{rs: rs, query: query, start: now, where: cachedCaller(query, now)}
}

// Finding the calling line needs a stack walk (about a microsecond or two),
// so the result is reused for the same SQL text for up to a second. At the
// pace of manual testing every query gets a fresh walk; a hot loop pays it
// once a second. If the same SQL runs from several places within that second,
// they share one location.
const callerReuse = time.Second

type cachedLoc struct {
	loc string
	at  time.Time
}

var (
	locMu    sync.Mutex
	locCache = map[string]cachedLoc{}
)

func cachedCaller(query string, now time.Time) string {
	locMu.Lock()
	c, ok := locCache[query]
	locMu.Unlock()
	if ok && now.Sub(c.at) < callerReuse {
		return c.loc
	}
	loc := queryCaller()
	locMu.Lock()
	if len(locCache) >= 2048 { // SQL with literal values can be endless
		clear(locCache)
	}
	locCache[query] = cachedLoc{loc, now}
	locMu.Unlock()
	return loc
}

func (q *querySpan) fail(err error) {
	if q == nil {
		return
	}
	q.mu.Lock()
	if q.err == nil {
		q.err = err
	}
	q.mu.Unlock()
}

func (q *querySpan) end(err error) {
	if q == nil {
		return
	}
	dur := time.Since(q.start)
	q.mu.Lock()
	if q.done {
		q.mu.Unlock()
		return
	}
	q.done = true
	if err == nil {
		err = q.err
	}
	q.mu.Unlock()
	if errors.Is(err, driver.ErrSkip) {
		return // database/sql retries another way; that attempt is timed instead
	}
	if errors.Is(err, driver.ErrBadConn) {
		return // database/sql retries on a fresh connection
	}
	s := span{
		ID: fastID(), Kind: KindDB, Name: queryVerb(q.query), Query: q.query,
		Start: q.start, DurationMs: float64(dur) / float64(time.Millisecond), Handler: q.where,
	}
	q.rs.mu.Lock()
	s.TraceID, s.ParentID = q.rs.TraceID, q.rs.ID
	q.rs.mu.Unlock()
	if err != nil && !errors.Is(err, context.Canceled) {
		s.Error = err.Error()
	}
	q.rs.client.addSpan(s)
}

// queryVerb is the statement's first word ("SELECT", "UPDATE"), used as the
// span name.
func queryVerb(q string) string {
	q = strings.TrimSpace(q)
	for strings.HasPrefix(q, "--") || strings.HasPrefix(q, "/*") {
		end := "\n"
		if strings.HasPrefix(q, "/*") {
			end = "*/"
		}
		i := strings.Index(q, end)
		if i < 0 {
			return "query"
		}
		q = strings.TrimSpace(q[i+len(end):])
	}
	if i := strings.IndexAny(q, " \t\r\n("); i > 0 {
		q = q[:i]
	}
	if q == "" || len(q) > 16 {
		return "query"
	}
	return strings.ToUpper(q)
}

// queryCaller finds the line of application code that ran a query, skipping
// database/sql, the driver and common query libraries. It walks the stack in
// small steps (most callers are under ten frames away) and caches what each
// program counter resolves to, so a query costs a short stack walk.
func queryCaller() string {
	const step, maxDepth = 10, 60
	var pcs [step]uintptr
	for skip := 3; skip < maxDepth; skip += step {
		n := runtime.Callers(skip+1, pcs[:]) // +1: cachedCaller
		for _, pc := range pcs[:n] {
			if loc := callerAt(pc); loc != "" {
				return loc
			}
		}
		if n < step {
			break
		}
	}
	return ""
}

var callerCache sync.Map // uintptr → string ("" = library frame)

func callerAt(pc uintptr) string {
	if v, ok := callerCache.Load(pc); ok {
		return v.(string)
	}
	loc := ""
	frames := runtime.CallersFrames([]uintptr{pc})
	for {
		f, more := frames.Next()
		if !libraryFrame(f.Function) && !queryLibraryFrame(f.Function) {
			loc = shortPath(f.File) + ":" + strconv.Itoa(f.Line) + " (" + shortFunc(f.Function) + ")"
			break
		}
		if !more {
			break
		}
	}
	callerCache.Store(pc, loc)
	return loc
}

var queryLibraries = []string{
	"database/sql.",
	"github.com/jackc/pgx", "github.com/lib/pq.", "github.com/go-sql-driver/mysql.",
	"github.com/mattn/go-sqlite3.", "modernc.org/sqlite", "github.com/microsoft/go-mssqldb",
	"github.com/jmoiron/sqlx.", "gorm.io/", "github.com/uptrace/bun", "entgo.io/ent",
	"github.com/doug-martin/goqu", "github.com/Masterminds/squirrel.", "github.com/stephenafamo/bob",
}

func queryLibraryFrame(fn string) bool {
	for _, p := range queryLibraries {
		if strings.HasPrefix(fn, p) {
			return true
		}
	}
	return false
}

// fastID is a random 16-hex-digit span ID. Query spans are frequent, so it
// uses math/rand rather than crypto/rand: IDs only need to be unique.
func fastID() string {
	const hexDigits = "0123456789abcdef"
	var b [16]byte
	x := mrand.Uint64()
	for i := len(b) - 1; i >= 0; i-- {
		b[i] = hexDigits[x&0xf]
		x >>= 4
	}
	return string(b[:])
}
