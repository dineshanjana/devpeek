package devpeek_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	devpeek "github.com/dineshanjana/devpeek/middleware"
)

// ---- a fake driver with every modern interface ----

type fakeDriver struct{}

func (fakeDriver) Open(string) (driver.Conn, error) { return &fakeConn{}, nil }

type fakeConn struct{}

func (c *fakeConn) Prepare(q string) (driver.Stmt, error) { return &fakeStmt{q: q}, nil }
func (c *fakeConn) Close() error                          { return nil }
func (c *fakeConn) Begin() (driver.Tx, error)             { return fakeTx{}, nil }
func (c *fakeConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return fakeTx{}, nil
}
func (c *fakeConn) PrepareContext(_ context.Context, q string) (driver.Stmt, error) {
	return &fakeStmt{q: q}, nil
}

func (c *fakeConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	switch {
	case strings.Contains(q, "SKIP"):
		return nil, driver.ErrSkip // forces database/sql to prepare instead
	case strings.Contains(q, "FAIL"):
		return nil, errors.New(`relation "nope" does not exist`)
	case strings.Contains(q, "SLOW"):
		time.Sleep(15 * time.Millisecond)
	}
	return newFakeRows(args), nil
}

func (c *fakeConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(q, "FAIL") {
		return nil, errors.New("duplicate key")
	}
	return driver.RowsAffected(1), nil
}

type fakeTx struct{}

func (fakeTx) Commit() error   { return nil }
func (fakeTx) Rollback() error { return nil }

type fakeStmt struct{ q string }

func (s *fakeStmt) Close() error  { return nil }
func (s *fakeStmt) NumInput() int { return -1 }
func (s *fakeStmt) Exec([]driver.Value) (driver.Result, error) {
	return driver.RowsAffected(1), nil
}
func (s *fakeStmt) Query(args []driver.Value) (driver.Rows, error) {
	nv := make([]driver.NamedValue, len(args))
	for i, a := range args {
		nv[i] = driver.NamedValue{Ordinal: i + 1, Value: a}
	}
	return newFakeRows(nv), nil
}
func (s *fakeStmt) QueryContext(_ context.Context, args []driver.NamedValue) (driver.Rows, error) {
	return newFakeRows(args), nil
}

// fakeRows returns three rows: (1, arg), (2, arg), (3, arg).
type fakeRows struct {
	i   int
	arg driver.Value
}

func newFakeRows(args []driver.NamedValue) *fakeRows {
	r := &fakeRows{arg: "none"}
	if len(args) > 0 {
		r.arg = args[0].Value
	}
	return r
}

func (r *fakeRows) Columns() []string { return []string{"id", "arg"} }
func (r *fakeRows) Close() error      { return nil }
func (r *fakeRows) Next(dest []driver.Value) error {
	if r.i >= 3 {
		return io.EOF
	}
	r.i++
	dest[0], dest[1] = int64(r.i), r.arg
	return nil
}
func (r *fakeRows) ColumnTypeDatabaseTypeName(i int) string { return []string{"INT8", "TEXT"}[i] }

// ---- a legacy driver: only the required interfaces, plus ColumnConverter ----

type legacyDriver struct{}

func (legacyDriver) Open(string) (driver.Conn, error) { return legacyConn{}, nil }

type legacyConn struct{}

func (legacyConn) Prepare(q string) (driver.Stmt, error) { return legacyStmt{}, nil }
func (legacyConn) Close() error                          { return nil }
func (legacyConn) Begin() (driver.Tx, error)             { return fakeTx{}, nil }

type legacyStmt struct{}

func (legacyStmt) Close() error  { return nil }
func (legacyStmt) NumInput() int { return 1 }
func (legacyStmt) Exec([]driver.Value) (driver.Result, error) {
	return driver.RowsAffected(1), nil
}
func (legacyStmt) Query(args []driver.Value) (driver.Rows, error) {
	return &fakeRows{arg: args[0]}, nil
}

// ColumnConverter upper-cases string arguments, to show it is still used.
func (legacyStmt) ColumnConverter(int) driver.ValueConverter { return upper{} }

type upper struct{}

func (upper) ConvertValue(v any) (driver.Value, error) {
	if s, ok := v.(string); ok {
		return strings.ToUpper(s), nil
	}
	return driver.DefaultParameterConverter.ConvertValue(v)
}

var registerOnce sync.Once

func register() {
	registerOnce.Do(func() {
		sql.Register("devpeek-fake", fakeDriver{})
		sql.Register("devpeek-legacy", legacyDriver{})
	})
}

// ---- a fake Devpeek daemon ----

type gotSpan struct {
	ID, TraceID, ParentID, Kind, Name, Query, Error, Handler, Service string
	DurationMs                                                        float64 `json:"duration_ms"`
}

type daemon struct {
	mu      sync.Mutex
	spans   []gotSpan
	discard bool // benchmarks send far too many to keep
}

func (d *daemon) byKind(kind string) []gotSpan {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []gotSpan
	for _, s := range d.spans {
		if s.Kind == kind {
			out = append(out, s)
		}
	}
	return out
}

func newDaemon(t testing.TB) (*daemon, *devpeek.Client) {
	t.Helper()
	d := &daemon{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Spans []struct {
				ID         string  `json:"id"`
				TraceID    string  `json:"trace_id"`
				ParentID   string  `json:"parent_id"`
				Kind       string  `json:"kind"`
				Name       string  `json:"name"`
				Query      string  `json:"query"`
				Error      string  `json:"error"`
				Handler    string  `json:"handler"`
				Service    string  `json:"service"`
				DurationMs float64 `json:"duration_ms"`
			} `json:"spans"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		d.mu.Lock()
		for _, s := range body.Spans {
			if d.discard {
				break
			}
			d.spans = append(d.spans, gotSpan{s.ID, s.TraceID, s.ParentID, s.Kind, s.Name, s.Query, s.Error, s.Handler, s.Service, s.DurationMs})
		}
		d.mu.Unlock()
		w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	_, d.discard = t.(*testing.B)
	t.Setenv("DEVPEEK_ENDPOINT", srv.URL)
	t.Setenv("DEVPEEK_TOKEN", "tok")
	return d, devpeek.NewClient("api")
}

// requestContext returns the context of a request handled by
// devpeek.Handler, as a handler would see it.
func requestContext(c *devpeek.Client) context.Context {
	var ctx context.Context
	h := devpeek.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ctx = r.Context() }), devpeek.WithClient(c))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "http://localhost:8080/api/x", nil))
	return ctx
}

func readAll(t *testing.T) func(*sql.Rows, error) []string {
	return func(rows *sql.Rows, err error) []string { t.Helper(); return scanAll(t, rows, err) }
}

func scanAll(t *testing.T, rows *sql.Rows, err error) []string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id int
		var arg string
		if err := rows.Scan(&id, &arg); err != nil {
			t.Fatal(err)
		}
		out = append(out, arg)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestOpenDBRecordsQueriesOfARequest(t *testing.T) {
	register()
	d, c := newDaemon(t)
	db, err := devpeek.OpenDB("devpeek-fake", "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var serverSpanID string
	h := devpeek.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if got := readAll(t)(db.QueryContext(ctx, "SELECT id, arg FROM t WHERE org = $1 AND SLOW", "acme")); len(got) != 3 || got[0] != "acme" {
			t.Errorf("rows: %v", got)
		}
		if _, err := db.ExecContext(ctx, "UPDATE t SET seen = true"); err != nil {
			t.Error(err)
		}
		stmt, err := db.PrepareContext(ctx, "SELECT id, arg FROM t WHERE id = $1")
		if err != nil {
			t.Fatal(err)
		}
		readAll(t)(stmt.QueryContext(ctx, 7))
		stmt.Close()
		tx, _ := db.BeginTx(ctx, nil)
		if _, err := tx.ExecContext(ctx, "INSERT INTO audit VALUES ($1)", 1); err != nil {
			t.Error(err)
		}
		tx.Commit()
		if _, err := db.QueryContext(ctx, "SELECT * FROM nope FAIL"); err == nil {
			t.Error("expected the driver's error")
		}
		readAll(t)(db.QueryContext(ctx, "SELECT id, arg FROM t SKIP", "via-prepare"))
		readAll(t)(db.Query("SELECT id, arg FROM t")) // no request context: not recorded
		w.WriteHeader(200)
	}), devpeek.WithClient(c))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "http://localhost:8080/api/report", nil))
	serverSpanID = rec.Header().Get(devpeek.SpanHeader)
	c.Flush(context.Background())

	dbSpans := d.byKind("db")
	var queries []string
	for _, s := range dbSpans {
		queries = append(queries, s.Name+" "+s.Query)
		if s.ParentID != serverSpanID || s.TraceID == "" || s.Service != "api" {
			t.Errorf("span not tied to the request: %+v", s)
		}
		if strings.Contains(s.Handler, "sql.go") || !strings.Contains(s.Handler, "sql_test.go:") {
			t.Errorf("query location should be the calling code: %q", s.Handler)
		}
	}
	want := []string{
		"SELECT SELECT id, arg FROM t WHERE org = $1 AND SLOW",
		"UPDATE UPDATE t SET seen = true",
		"SELECT SELECT id, arg FROM t WHERE id = $1",
		"INSERT INSERT INTO audit VALUES ($1)",
		"SELECT SELECT * FROM nope FAIL",
		"SELECT SELECT id, arg FROM t SKIP", // once: the skipped attempt isn't reported
	}
	if strings.Join(queries, "\n") != strings.Join(want, "\n") {
		t.Fatalf("queries:\n%s", strings.Join(queries, "\n"))
	}
	if dbSpans[0].DurationMs < 14 {
		t.Errorf("the slow query took %.1fms; its time should include the driver's work", dbSpans[0].DurationMs)
	}
	if dbSpans[4].Error != `relation "nope" does not exist` {
		t.Errorf("error: %q", dbSpans[4].Error)
	}
}

func TestOpenDBBehavesLikeTheDriver(t *testing.T) {
	register()
	_, c := newDaemon(t)
	ctx := requestContext(c)
	plain, _ := sql.Open("devpeek-fake", "")
	wrapped, _ := devpeek.OpenDB("devpeek-fake", "")
	defer plain.Close()
	defer wrapped.Close()

	for _, db := range []*sql.DB{plain, wrapped} {
		rows, err := db.QueryContext(ctx, "SELECT id, arg FROM t", "x")
		if err != nil {
			t.Fatal(err)
		}
		types, _ := rows.ColumnTypes()
		if len(types) != 2 || types[0].DatabaseTypeName() != "INT8" || types[1].ScanType() == nil {
			t.Fatalf("column types not passed through: %+v", types)
		}
		rows.Close()
		if err := db.PingContext(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// A driver with only the required interfaces: database/sql prepares every
	// query, and its ColumnConverter still converts the arguments.
	legacyPlain, _ := sql.Open("devpeek-legacy", "")
	legacy, _ := devpeek.OpenDB("devpeek-legacy", "")
	defer legacyPlain.Close()
	defer legacy.Close()
	for _, db := range []*sql.DB{legacyPlain, legacy} {
		if got := readAll(t)(db.QueryContext(ctx, "SELECT id, arg FROM t WHERE name = ?", "kiran")); got[0] != "KIRAN" {
			t.Fatalf("ColumnConverter not used: %v", got)
		}
		if _, err := db.QueryContext(ctx, "SELECT 1", sql.Named("x", 1)); err == nil || !strings.Contains(err.Error(), "Named Parameters") {
			t.Fatalf("named parameters on a legacy driver: %v", err)
		}
		if _, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true}); err == nil {
			t.Fatal("a driver without BeginTx can't do read-only transactions")
		}
	}
}

func TestOpenDBConnectorAndDisabled(t *testing.T) {
	register()
	d, c := newDaemon(t)
	db := devpeek.OpenDBConnector(connectorOf(fakeDriver{}))
	readAll(t)(db.QueryContext(requestContext(c), "SELECT id, arg FROM t"))
	db.Close()
	c.Flush(context.Background())
	if n := len(d.byKind("db")); n != 1 {
		t.Fatalf("OpenDBConnector recorded %d queries", n)
	}

	t.Setenv("DEVPEEK_DISABLE", "1")
	off, err := devpeek.OpenDB("devpeek-fake", "")
	if err != nil {
		t.Fatal(err)
	}
	defer off.Close()
	readAll(t)(off.QueryContext(requestContext(c), "SELECT id, arg FROM t"))
	c.Flush(context.Background())
	if n := len(d.byKind("db")); n != 1 {
		t.Fatalf("DEVPEEK_DISABLE=1 should record nothing; got %d queries", n)
	}
}

type simpleConnector struct{ d driver.Driver }

func (c simpleConnector) Connect(context.Context) (driver.Conn, error) { return c.d.Open("") }
func (c simpleConnector) Driver() driver.Driver                        { return c.d }

func connectorOf(d driver.Driver) driver.Connector { return simpleConnector{d} }

// ---- benchmarks ----
//
// The fake driver answers instantly, so these show Devpeek's cost per query
// at its largest: against a real database every query takes far longer and
// the difference is a much smaller share.
//
//	go test -run '^$' -bench . -benchmem

func BenchmarkQuery(b *testing.B) {
	register()
	_, c := newDaemon(b)
	ctx := requestContext(c)
	plain, _ := sql.Open("devpeek-fake", "")
	wrapped, _ := devpeek.OpenDB("devpeek-fake", "")
	defer plain.Close()
	defer wrapped.Close()
	query := func(b *testing.B, db *sql.DB, ctx context.Context) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			rows, err := db.QueryContext(ctx, "SELECT id, arg FROM t WHERE id = $1", 7)
			if err != nil {
				b.Fatal(err)
			}
			for rows.Next() {
				var id int
				var arg string
				_ = rows.Scan(&id, &arg)
			}
			rows.Close()
		}
	}
	b.Run("sql.Open", func(b *testing.B) { query(b, plain, ctx) })
	b.Run("devpeek.OpenDB", func(b *testing.B) { query(b, wrapped, ctx) })
	b.Run("devpeek.OpenDB/no-request", func(b *testing.B) { query(b, wrapped, context.Background()) })
}

func BenchmarkExec(b *testing.B) {
	register()
	_, c := newDaemon(b)
	ctx := requestContext(c)
	plain, _ := sql.Open("devpeek-fake", "")
	wrapped, _ := devpeek.OpenDB("devpeek-fake", "")
	defer plain.Close()
	defer wrapped.Close()
	exec := func(b *testing.B, db *sql.DB) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := db.ExecContext(ctx, "UPDATE t SET seen = true WHERE id = $1", 7); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.Run("sql.Open", func(b *testing.B) { exec(b, plain) })
	b.Run("devpeek.OpenDB", func(b *testing.B) { exec(b, wrapped) })
}
