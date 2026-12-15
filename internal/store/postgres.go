// Postgres adapter (postgres://, postgresql://): the board lives in a Postgres database that several
// agent-kanban servers share, e.g. 5 people on one team. Supabase is just its Postgres connection string.
//
// The store's SQL is written for SQLite; a thin database/sql connector around pgx translates it:
//   - `?` placeholders → `$1, $2, …` (outside quoted strings)
//   - in CREATE/ALTER TABLE: INTEGER PRIMARY KEY → identity column, INTEGER → BIGINT (unix-ms timestamps
//     overflow int4), REAL → DOUBLE PRECISION (task positions need float8)
//   - in ALTER TABLE: ADD COLUMN → ADD COLUMN IF NOT EXISTS
//   - Go bool arguments → 0/1, since the schema keeps SQLite's INTEGER flags (scanning back to bool is
//     done by database/sql)
//
// Concurrency: every DB.write (and ImportState) first takes a transaction-scoped advisory lock, so writes from
// all servers run one at a time against the latest committed state: read-check-write steps (the task-number
// counter, positions, WIP limits) stay correct across servers. Deadlocks are retried by DB.write. Pull polls a
// cheap fingerprint of the events table so each server's UI and files follow the others' writes.
// Built by the factory registry in adapter.go.
package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

func init() {
	Register("postgres", newPostgres)
	Register("postgresql", newPostgres)
}

// Guarded by DB.mu: Pull and every write run under it.
type pgAdapter struct {
	url    string
	db     *sql.DB
	counts string         // project and member counts at the last Pull (they change without an event)
	last   int64          // newest event id at the last Pull; -1 before the first
	own    map[int64]bool // ids of events this server wrote since then
}

func newPostgres(sc *SyncConfig, _ string) (Adapter, error) {
	return &pgAdapter{url: sc.URL, last: -1, own: map[int64]bool{}}, nil
}

func (a *pgAdapter) remoteOnly()               {}
func (a *pgAdapter) recorded(id int64)         { a.own[id] = true }
func (a *pgAdapter) imported(tx *sql.Tx) error { return resetSequences(tx) }

func (a *pgAdapter) Connect(ctx context.Context) (*sql.DB, error) {
	cfg, err := pgx.ParseConfig(a.url)
	if err != nil {
		return nil, err
	}
	if !strings.Contains(a.url, "default_query_exec_mode") {
		// Unnamed statements work through Supabase's and pgbouncer's transaction pooler too.
		cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
	}
	a.db = sql.OpenDB(pgConnector{stdlib.GetConnector(*cfg)})
	a.db.SetMaxOpenConns(8)
	if err := a.db.PingContext(ctx); err != nil {
		a.db.Close()
		return nil, err
	}
	return a.db, nil
}

func (a *pgAdapter) Push(context.Context) error { return nil } // every write already went to the server

// Pull reports whether another server changed the board since the last call. Every board write records
// an event, so a new event this server didn't write (plus the project and member counts, which change
// without one) is enough. This server's own writes don't count: it already reconciled and published them.
// ponytail: polling every sync interval (2s default for Postgres); LISTEN/NOTIFY if that ever feels slow.
func (a *pgAdapter) Pull(ctx context.Context) (bool, error) {
	// One round trip: the counts, plus the ids of events newer than the last poll (none before the first).
	var ps, ms, top int64
	var ids string
	err := a.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM projects), (SELECT count(*) FROM members),
		(SELECT coalesce(max(id),0) FROM events),
		(SELECT coalesce(string_agg(id::text, ','), '') FROM events WHERE id > ? AND ? >= 0)`, max(a.last, 0), a.last).Scan(&ps, &ms, &top, &ids)
	if err != nil {
		return false, err
	}
	counts := strconv.FormatInt(ps, 10) + "/" + strconv.FormatInt(ms, 10)
	foreign := false
	for _, id := range strings.Split(ids, ",") {
		n, err := strconv.ParseInt(id, 10, 64)
		foreign = foreign || (err == nil && !a.own[n])
	}
	changed := a.last >= 0 && (foreign || counts != a.counts)
	a.last, a.counts, a.own = top, counts, map[int64]bool{}
	return changed, nil
}

// queue makes concurrent writers from every server take turns instead of aborting each other: a
// transaction-scoped advisory lock, released at commit or rollback. It must be the transaction's first
// statement, and the isolation stays READ COMMITTED on purpose: every later statement then reads what the
// previous writer committed. (Under SERIALIZABLE the snapshot would be taken before the wait, and stale.)
// ponytail: one board-wide queue (a write takes milliseconds, fine for a team); per-project keys if it ever isn't.
func (a *pgAdapter) queue(tx *sql.Tx) error {
	_, err := tx.Exec(`SELECT pg_advisory_xact_lock(7041)`)
	return err
}

// retryable reports a serialization failure or deadlock: the transaction lost a race and can simply rerun.
// With the write queue these should not happen; the retry is a safety net.
func retryable(err error) bool {
	var pe interface{ SQLState() string }
	return errors.As(err, &pe) && (pe.SQLState() == "40001" || pe.SQLState() == "40P01")
}

// resetSequences moves the comments and events id sequences past imported ids, which ImportState inserts
// explicitly; otherwise the next new comment would collide with an imported one.
func resetSequences(tx *sql.Tx) error {
	for _, t := range []string{"comments", "events"} {
		if _, err := tx.Exec(`SELECT setval(pg_get_serial_sequence('` + t + `','id'), (SELECT coalesce(max(id),0)+1 FROM ` + t + `), false)`); err != nil {
			return err
		}
	}
	return nil
}

// ---- SQLite → Postgres translation ----

type pgConnector struct{ driver.Connector }

func (c pgConnector) Connect(ctx context.Context) (driver.Conn, error) {
	cn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return pgConn{cn}, nil
}

// pgConn forwards to pgx's connection with every query translated. It implements the context interfaces
// database/sql prefers, so the translation can't be bypassed.
type pgConn struct{ driver.Conn }

func (c pgConn) Prepare(q string) (driver.Stmt, error) { return c.Conn.Prepare(pgSQL(q)) }

func (c pgConn) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	return c.Conn.(driver.ConnPrepareContext).PrepareContext(ctx, pgSQL(q))
}

func (c pgConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, pgSQL(q), args)
}

func (c pgConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, pgSQL(q), args)
}

func (c pgConn) BeginTx(ctx context.Context, o driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, o)
}

func (c pgConn) ResetSession(ctx context.Context) error {
	if r, ok := c.Conn.(driver.SessionResetter); ok {
		return r.ResetSession(ctx) // pgx drops broken connections here
	}
	return nil
}

// CheckNamedValue turns bools into 0/1 for the INTEGER flag columns, then lets pgx check the rest.
func (c pgConn) CheckNamedValue(nv *driver.NamedValue) error {
	if b, ok := nv.Value.(bool); ok {
		nv.Value = int64(0)
		if b {
			nv.Value = int64(1)
		}
	}
	if ch, ok := c.Conn.(driver.NamedValueChecker); ok {
		return ch.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

var (
	pgIdentity  = regexp.MustCompile(`(?i)\bINTEGER PRIMARY KEY\b`)
	pgInteger   = regexp.MustCompile(`(?i)\bINTEGER\b`)
	pgReal      = regexp.MustCompile(`(?i)\bREAL\b`)
	pgAddColumn = regexp.MustCompile(`(?i)\bADD COLUMN\s+`)
)

// pgSQL translates one SQLite statement (see the file comment).
func pgSQL(q string) string {
	if t := strings.ToUpper(strings.TrimSpace(q)); strings.HasPrefix(t, "CREATE TABLE") || strings.HasPrefix(t, "ALTER TABLE") {
		q = pgIdentity.ReplaceAllString(q, "BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY")
		q = pgInteger.ReplaceAllString(q, "BIGINT")
		q = pgReal.ReplaceAllString(q, "DOUBLE PRECISION")
		q = pgAddColumn.ReplaceAllString(q, "ADD COLUMN IF NOT EXISTS ") // servers upgrading together both run the migration
	}
	if !strings.Contains(q, "?") {
		return q
	}
	var b strings.Builder
	n, quoted := 0, false
	for _, r := range q {
		switch {
		case r == '\'':
			quoted = !quoted // '' inside a string toggles twice: still correct
		case r == '?' && !quoted:
			n++
			b.WriteString("$" + strconv.Itoa(n))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
