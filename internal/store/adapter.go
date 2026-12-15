// Storage adapters: where the board's state lives when it isn't the local SQLite file. The store's domain
// code (store.go, plans.go, …) only ever runs SQL on the engine the adapter's Connect returns. The adapter
// keeps that engine in step with a remote through Push and Pull, which RunSync, Close and the write path call.
//
//	SyncConfig.URL scheme ──► factories[scheme] ──► Adapter
//	  libsql:// https:// http://  → Turso embedded replica (Turso Cloud or tursodb --sync-server)
//	  s3://bucket/prefix          → object adapter: canonical JSON in S3 / RustFS / MinIO / R2, nothing on local disk (replica.go)
//	  file:///path                → object adapter: canonical JSON in a folder or AWS S3 Files mount (replica.go)
//	  postgres:// postgresql://   → Postgres / Supabase shared by many servers, every write a transaction (postgres.go)
//
// With no URL there is no adapter: the plain local file. To add a backend, write a Factory and Register it.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	turso "turso.tech/database/tursogo"
)

// Adapter connects the store to where its state lives.
type Adapter interface {
	// Connect opens the SQL engine the store runs every query on.
	Connect(ctx context.Context) (*sql.DB, error)
	// Push sends local changes to the remote; Pull fetches remote ones and reports whether any arrived.
	// Both run under DB.mu, so they never overlap a write.
	Push(ctx context.Context) error
	Pull(ctx context.Context) (changed bool, err error)
}

// Optional adapter features, found by type assertion so simple adapters (Turso) implement none of them.
type (
	// attacher runs once the schema exists, before Open returns (the object adapter locks and pulls here).
	attacher interface{ attach(d *DB) error }
	// gate says whether this process may write now; a non-nil error is shown to the caller as is.
	gate interface{ writable() error }
	// releaser frees remote resources on Close, after the final Push (the object adapter drops its lock).
	releaser interface{ release(ctx context.Context) }
	// committer runs as the last step of every write transaction; an error rolls the write back
	// (the object adapter uploads the write here, so the bucket has it before the caller is told it worked).
	// pid is the project the write changed, "" when it may touch several (members, the project list).
	committer interface {
		commit(tx *sql.Tx, pid string) error
	}
	// queuer runs first in every write transaction (Postgres waits its turn behind other servers' writes).
	queuer interface{ queue(tx *sql.Tx) error }
	// importer runs after ImportState inserted rows with their own ids (Postgres moves its id sequences past them).
	importer interface{ imported(tx *sql.Tx) error }
	// recorder hears the id of every event this server committed (Postgres tells its own writes from others').
	recorder interface{ recorded(eventID int64) }
	// remote marks an adapter that keeps no local file: the board reports the redacted URL as its database.
	remote interface{ remoteOnly() }
)

// ErrReadOnly means this process may not write now: another process holds the board's write lock, or the
// board was opened only to read it (OpenSource).
var ErrReadOnly = errors.New("board is read-only")

// replicaSchemes are the schemes whose adapter turns the local SQLite file into its replica (Turso).
var replicaSchemes = []string{"libsql", "https", "http"}

// KeepsLocalReplica reports whether a storage URL's backend syncs the local kanban.db itself (Turso),
// as opposed to keeping the board remotely (s3, file, postgres) or being unknown.
func KeepsLocalReplica(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && slices.Contains(replicaSchemes, u.Scheme)
}

// Factory builds an adapter for sc.URL; path is the local SQLite file (Turso's replica; the others ignore it).
type Factory func(sc *SyncConfig, path string) (Adapter, error)

var factories = map[string]Factory{}

// Register adds a factory for a URL scheme. Each adapter file registers its own schemes in init.
func Register(scheme string, f Factory) { factories[scheme] = f }

func init() {
	tursoReplica := func(sc *SyncConfig, path string) (Adapter, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute) // first open fetches the remote
		defer cancel()
		return turso.NewTursoSyncDb(ctx, turso.TursoSyncDbConfig{Path: path, RemoteUrl: sc.URL, AuthToken: sc.Token, ClientName: "agent-kanban"})
	}
	for _, s := range replicaSchemes {
		Register(s, tursoReplica)
	}
}

// CheckURL reports whether raw is a storage URL this build has a backend for.
func CheckURL(raw string) error {
	_, err := factory(raw)
	return err
}

func factory(raw string) (Factory, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("storage url: %w", err)
	}
	f, ok := factories[u.Scheme]
	if !ok {
		return nil, fmt.Errorf("unknown storage scheme %q; use one of %s", u.Scheme, strings.Join(slices.Sorted(maps.Keys(factories)), ", "))
	}
	return f, nil
}

// newAdapter picks the factory for sc.URL's scheme.
func newAdapter(sc *SyncConfig, path string) (Adapter, error) {
	f, err := factory(sc.URL)
	if err != nil {
		return nil, err
	}
	return f(sc, path)
}

// commit ends a write transaction: the adapter's commit step first, if it has one, then the database's.
func (d *DB) commit(tx *sql.Tx, pid string) error {
	if c, ok := d.sync.(committer); ok {
		if err := c.commit(tx, pid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// writable reports whether this process may change the board (nil when there is no write gate).
func (d *DB) writable() error {
	if d.readOnly {
		return fmt.Errorf("%w: opened to read only", ErrReadOnly)
	}
	if g, ok := d.sync.(gate); ok {
		return g.writable()
	}
	return nil
}

// Writable reports whether this server may change the board now (ErrReadOnly while another holds the lock).
func (d *DB) Writable() error { return d.writable() }
