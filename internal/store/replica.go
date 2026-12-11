// Object adapter (s3://, file://): the board's state lives in a bucket as canonical JSON (state.go), and
// nowhere else.
//
//	<prefix>/lock.json            one-writer lease {owner, host, expires}
//	<prefix>/members.json         the shared members table
//	<prefix>/projects/<id>.json   one document per project
//
// The store still runs its SQL, on an in-memory database loaded from the bucket when the server starts:
// nothing is kept on this machine's disk. A write is uploaded before its transaction commits (commit), so
// a write the caller saw succeed is in the bucket; if the upload fails, the transaction rolls back and
// the caller gets the error. Pull downloads each object whose ETag changed and replaces that project in
// memory, which is how readers follow the writer.
//
// One process writes at a time, as with Terraform's S3 state. The first to create lock.json
// (If-None-Match: *) is the writer and renews the lease every sync round (If-Match: <etag>). Everyone else
// is read-only: their writes are refused and Pull keeps them current. When a lease expires, the next
// reader to see it takes over with If-Match on the expired lock's ETag, so exactly one of them wins.
// Documents are written with If-Match on the version this server last saw, so a writer that stalled past
// its lease can't overwrite what the next writer uploaded. A server that meets columns or tables it
// doesn't know (a newer agent-kanban wrote them) stays read-only: uploading its export would strip them.
// Built by the factory registry in adapter.go; buckets come from internal/objstore.
package store

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Rishang/agent-kanban/internal/objstore"
)

// errMoved means a document changed in the bucket under this server; the next Pull loads it.
var errMoved = errors.New("the board changed in storage; it is being reloaded, try again")

// commitTimeout bounds the upload a write waits for.
const commitTimeout = 15 * time.Second

func init() {
	Register("s3", newObject)
	Register("file", newObject)
}

type objectAdapter struct {
	b      objstore.Bucket
	prefix string
	lease  time.Duration // how long a lock lasts without renewal
	owner  string        // this process's lock id
	host   string        // this machine, shown to readers as the lock holder
	reader bool          // opened by OpenSource: never takes or renews the lock
	d      *DB           // set by attach

	mu      sync.Mutex // guards the fields below; writable() reads them without DB.mu
	lockTag string     // ETag of our lock.json, "" when we don't hold it
	until   time.Time  // when our lease, or the other holder's, runs out
	holder  string     // host of the other holder while we are read-only
	newer   string     // "table.column" a newer agent-kanban wrote and this one can't keep: read-only

	// Guarded by DB.mu: Push, Pull and commit all run under it.
	skipped map[string]string  // object key → ETag of a document that didn't parse (logged once per version)
	synced  map[string]syncRec // object key → what the bucket holds, as of the last upload or download
	dirty   bool               // memory may hold what the bucket lacks (a failed write's upload, a new member): Push uploads
}

// syncRec is the bucket's ETag for a document and the hash of its bytes. Newer names a column or table
// of the document this agent-kanban doesn't know (memory then holds less than the document).
type syncRec struct{ Etag, Sum, Newer string }

type lockDoc struct {
	Owner   string `json:"owner"`
	Host    string `json:"host"`
	Expires int64  `json:"expires"` // unix ms
}

func newObject(sc *SyncConfig, _ string) (Adapter, error) {
	b, prefix, err := objstore.OpenBucket(sc.URL)
	if err != nil {
		return nil, err
	}
	host, _ := os.Hostname()
	id := make([]byte, 4)
	rand.Read(id)
	return &objectAdapter{b: b, prefix: prefix, host: host,
		lease:  max(2*time.Minute, 4*sc.Interval), // several missed rounds before a peer may take over
		owner:  fmt.Sprintf("%s:%d:%x", host, os.Getpid(), id),
		synced: map[string]syncRec{}, skipped: map[string]string{}}, nil
}

// Connect opens the in-memory database the store runs on. The driver gives every connection its own
// in-memory database, so the pool is exactly one connection, which database/sql keeps for good.
// ponytail: with one connection, reads wait while a write uploads (commitTimeout at worst, when the
// network hangs). If that hurts, commit in memory first and reload the project when its upload fails.
func (a *objectAdapter) Connect(context.Context) (*sql.DB, error) {
	db, err := sql.Open("turso", ":memory:")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func (a *objectAdapter) remoteOnly() {}

func (a *objectAdapter) attach(d *DB) (err error) {
	a.d, a.reader = d, d.readOnly
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	d.mu.Lock()
	defer d.mu.Unlock()
	if a.reader {
		_, err := a.Pull(ctx) // load the board, touch nothing
		return err
	}
	defer func() {
		if err != nil {
			a.release(ctx) // Open fails: don't leave a lease that locks everyone out until it expires
		}
	}()
	if err := a.checkConditional(ctx); err != nil {
		return err
	}
	if _, err := a.Pull(ctx); err != nil { // takes the lock first, then loads the board
		return err
	}
	return a.Push(ctx) // the local user Pull added on taking the lock; for an empty bucket, the first upload
}

// writable is the write gate DB.write checks: only the lock holder, and only while its lease is fresh.
func (a *objectAdapter) writable() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.newer != "" {
		return fmt.Errorf("%w: a newer agent-kanban wrote this board (%s); upgrade this one to edit it", ErrReadOnly, a.newer)
	}
	if a.lockTag != "" && time.Now().Before(a.until) {
		return nil
	}
	if a.lockTag != "" {
		return fmt.Errorf("%w: can't renew the storage lock (offline?)", ErrReadOnly)
	}
	return fmt.Errorf("%w: %s holds the storage lock until %s", ErrReadOnly, a.holder, a.until.Format(time.Kitchen))
}

// lock renews the lease this process holds. With takeover it also checks the lock when it doesn't hold
// it, and takes it if nobody holds it or the lease expired. Only Pull takes over, because it lists the
// bucket right after: a new writer must start from everything the old one uploaded.
// Network errors are returned; losing a race is not an error, it just leaves this process read-only.
// ponytail: leases trust the machines' clocks; NTP-level skew is fine, minutes of skew are not.
func (a *objectAdapter) lock(ctx context.Context, takeover bool) error {
	if a.reader {
		return nil
	}
	key := a.prefix + "lock.json"
	until := time.Now().Add(a.lease)
	mine, _ := json.Marshal(lockDoc{Owner: a.owner, Host: a.host, Expires: until.UnixMilli()})
	a.mu.Lock()
	tag, newer := a.lockTag, a.newer
	a.mu.Unlock()
	if newer != "" {
		return nil // can't write this board, so leave the lock to a server that can
	}
	if tag != "" && takeover {
		return nil // held: the Push that starts every sync round just renewed it
	}

	if tag != "" { // renew: succeeds only if nobody replaced our lock
		nt, err := a.b.Put(ctx, key, mine, tag)
		if err == nil {
			a.hold(nt, until, "")
			return nil
		}
		if !moved(err) {
			return err
		}
		log.Printf("storage: lost the write lock; this board is read-only now")
		a.hold("", time.Time{}, "another process")
	}
	if !takeover {
		return nil
	}

	data, tag, err := a.b.Get(ctx, key)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		tag = "*" // nobody holds it: create
	case err != nil:
		return err
	default:
		var l lockDoc
		if json.Unmarshal(data, &l) == nil && l.Owner != a.owner && time.Now().UnixMilli() < l.Expires {
			a.hold("", time.UnixMilli(l.Expires), l.Host)
			return nil // a live writer elsewhere
		}
		// expired (or ours from before): take it over, but only from the exact version we read
	}
	nt, err := a.b.Put(ctx, key, mine, tag)
	// Lost the race: someone created or replaced it first (412), or deleted the expired lock we were taking (404).
	if moved(err) {
		a.hold("", until, "another process")
		return nil
	}
	if err != nil {
		return err
	}
	a.hold(nt, until, "")
	return nil
}

// checkConditional refuses a bucket that ignores conditional writes (some older MinIO, Ceph RGW, Garage
// builds answer 200 to everything): there, every process would think it holds the lock.
func (a *objectAdapter) checkConditional(ctx context.Context) error {
	k := a.prefix + "probe-" + strings.NewReplacer(":", "-").Replace(a.owner) + ".tmp"
	defer a.b.Delete(ctx, k)
	if _, err := a.b.Put(ctx, k, []byte("{}"), "*"); err != nil {
		return err
	}
	_, err := a.b.Put(ctx, k, []byte("{}"), "*")
	if errors.Is(err, objstore.ErrPrecondition) {
		return nil
	}
	if err == nil {
		return errors.New("this storage ignores conditional writes (If-None-Match), so its write lock can't work; use AWS S3, a current RustFS/MinIO, or a file:// folder")
	}
	return err
}

func (a *objectAdapter) hold(tag string, until time.Time, holder string) {
	a.mu.Lock()
	a.lockTag, a.until, a.holder = tag, until, holder
	a.mu.Unlock()
}

// release drops the lock on a clean shutdown, so the next process doesn't wait for the lease to expire.
// Only while our lease is fresh: a writer that lost its lease while offline must never delete the lock
// of the writer that took over.
func (a *objectAdapter) release(ctx context.Context) {
	if a.writable() == nil {
		a.dropLock(ctx)
		return
	}
	a.hold("", time.Time{}, "")
}

// dropLock deletes lock.json if it still names this process, and forgets the lease.
func (a *objectAdapter) dropLock(ctx context.Context) {
	data, _, err := a.b.Get(ctx, a.prefix+"lock.json")
	var l lockDoc
	if err == nil && json.Unmarshal(data, &l) == nil && l.Owner == a.owner {
		a.b.Delete(ctx, a.prefix+"lock.json")
	}
	a.hold("", time.Time{}, "")
}

func (a *objectAdapter) key(s State) string {
	if s.Project == "" {
		return a.prefix + "members.json"
	}
	return a.prefix + "projects/" + s.Project + ".json"
}

// projectID is the project of document key k: projects/<id>.json, one level deep. Anything else under
// projects/ (a Finder ._ file, a nested folder) is not ours and is ignored.
func (a *objectAdapter) projectID(k string) (string, bool) {
	id, ok := strings.CutPrefix(k, a.prefix+"projects/")
	id, json := strings.CutSuffix(id, ".json")
	return id, ok && json && id != "" && !strings.ContainsAny(id, "/\\") && !strings.HasPrefix(id, ".")
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// moved reports a conditional Put that lost: the key changed (412) or was deleted (S3 answers 404).
func moved(err error) bool {
	return errors.Is(err, objstore.ErrPrecondition) || errors.Is(err, fs.ErrNotExist)
}

// unknown names a table or column of document s that this agent-kanban's schema lacks ("" when it knows
// them all). Loading such a document drops those values, so this server must never upload it back.
func (a *objectAdapter) unknown(s State) (string, error) {
	tables := map[string]bool{"members": s.Project == "", "meta": s.Project != ""}
	for _, t := range projectTables {
		tables[t.name] = s.Project != ""
	}
	tables["meta"] = true // projects keep settings and counters there, the members document the comment-id mark
	for _, t := range slices.Sorted(maps.Keys(s.Rows)) {
		if !tables[t] {
			return t, nil
		}
		known, err := tableCols(a.d.db, t)
		if err != nil {
			return "", err
		}
		for _, r := range s.Rows[t] {
			for _, c := range slices.Sorted(maps.Keys(r)) {
				if !known[c] {
					return t + "." + c, nil
				}
			}
		}
	}
	return "", nil
}

type localDoc struct {
	data []byte
	sum  string
}

// localDocs exports, as q sees the board (a write's open transaction, or the database), the documents
// the bucket should hold, keyed by object key: the members document and project pid's, or every
// project's when pid is "".
func (a *objectAdapter) localDocs(q querier, pid string) (map[string]localDoc, error) {
	var pids []string // nil: every project
	if pid != "" {
		pids = []string{}
		var n int
		if err := q.QueryRow(`SELECT count(*) FROM projects WHERE id=?`, pid).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			pids = append(pids, pid)
		}
	}
	docs, err := exportDocs(q, pids)
	if err != nil {
		return nil, err
	}
	out := map[string]localDoc{}
	for _, s := range docs {
		data, err := MarshalState(s)
		if err != nil {
			return nil, err
		}
		out[a.key(s)] = localDoc{data, sum(data)}
	}
	return out, nil
}

// upload makes the bucket match the board as q sees it, for project pid (every project when pid is ""):
// it writes every document whose bytes differ from what the bucket holds and deletes the objects of
// removed projects. Each write replaces only the version this server last saw (or the broken one Pull
// skipped) and creates only what isn't there, so a writer stalled past its lease loses to the writer
// that took over instead of overwriting it: errMoved.
func (a *objectAdapter) upload(ctx context.Context, q querier, pid string) error {
	local, err := a.localDocs(q, pid)
	if err != nil {
		return err
	}
	for _, k := range slices.Sorted(maps.Keys(local)) {
		l := local[k]
		if a.synced[k].Sum == l.sum {
			continue
		}
		tag, err := a.b.Put(ctx, k, l.data, cmp.Or(a.skipped[k], a.synced[k].Etag, "*"))
		if moved(err) {
			log.Printf("storage: %s changed in the bucket under this server; not overwriting it", k)
			return errMoved
		}
		if err != nil {
			return err
		}
		a.synced[k] = syncRec{Etag: tag, Sum: l.sum}
		delete(a.skipped, k)
	}
	for _, k := range slices.Sorted(maps.Keys(a.synced)) {
		id, ok := a.projectID(k)
		if _, have := local[k]; ok && !have && (pid == "" || id == pid) {
			if err := a.b.Delete(ctx, k); err != nil {
				return err
			}
			delete(a.synced, k)
		}
	}
	return nil
}

// commit runs as the last step of every write transaction, before it commits: the write goes to the
// bucket first. An error rolls the transaction back, so memory never holds a write the bucket lacks.
// If a write that touches two documents fails on the second, the first is put back by the next upload.
func (a *objectAdapter) commit(tx *sql.Tx, pid string) error {
	if a.d == nil {
		return nil // Open's own setup, before the board is loaded: nothing to upload yet
	}
	if err := a.writable(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), commitTimeout)
	defer cancel()
	err := a.upload(ctx, tx, pid) // only the write's project: a write is O(project), not O(board)
	if err != nil {
		a.dirty = true // a document may be half-written: Push puts the bucket back in line with memory
	}
	if errors.Is(err, errMoved) {
		a.d.nudgeSync() // load what changed now, not at the next interval
		return err
	}
	if err != nil {
		return fmt.Errorf("the write was not saved, storage is unreachable: %w", err)
	}
	return nil
}

// Push renews the lease. Writes are uploaded as they happen, so there is normally nothing else to send;
// when dirty, the upload here covers what didn't go through a write (the local user added on taking the
// lock) and puts back a document left half-written by a failed write. A reader uploads nothing. Callers hold DB.mu.
func (a *objectAdapter) Push(ctx context.Context) error {
	if err := a.lock(ctx, false); err != nil {
		return err
	}
	if !a.dirty || a.writable() != nil {
		return nil
	}
	err := a.upload(ctx, a.d.db, "")
	if err == nil {
		a.dirty = false
	}
	if err != nil && !errors.Is(err, errMoved) {
		return err
	}
	return nil // after errMoved, the Pull that follows loads the bucket's version
}

// Pull takes over the lock if it is free, then lists the bucket and, when anything changed since the last
// sync, loads it in one transaction. The bucket always wins. Callers hold DB.mu.
func (a *objectAdapter) Pull(ctx context.Context) (changed bool, err error) {
	had := a.writable() == nil
	if err := a.lock(ctx, true); err != nil {
		return false, err
	}
	if !had && a.writable() == nil { // just took the lock: once the board is loaded, add this machine's user
		defer func() {
			if err == nil {
				err = a.d.ensureMembers(a.d.me)
				a.dirty = true
			}
		}()
	}
	ls, err := a.b.List(ctx, a.prefix)
	if err != nil {
		return false, err
	}
	remote := map[string]string{} // document key → ETag
	for k, tag := range ls {
		if _, ok := a.projectID(k); ok || k == a.prefix+"members.json" {
			remote[k] = tag
		}
	}
	var fetch, gone []string
	for k, tag := range remote {
		if a.synced[k].Etag != tag && a.skipped[k] != tag {
			fetch = append(fetch, k)
		}
	}
	for k := range a.synced {
		if _, ok := remote[k]; !ok {
			gone = append(gone, k)
		}
	}
	if len(fetch) == 0 && len(gone) == 0 {
		return false, nil
	}
	slices.Sort(fetch)

	got, err := a.fetch(ctx, fetch)
	if err != nil {
		return false, err
	}
	var docs []State
	recs := map[string]syncRec{}
	for i, k := range fetch {
		data, tag := got[i].data, got[i].tag
		var s State
		err := UnmarshalState(data, &s)
		if err == nil && a.key(s) != k {
			err = fmt.Errorf("it holds project %q", s.Project)
		}
		if err == nil && s.Version > StateVersion { // a newer agent-kanban's format: read-only until upgraded
			recs[k] = syncRec{tag, sum(data), fmt.Sprintf("state version %d", s.Version)}
			continue
		}
		if err == nil {
			err = checkDoc(s)
		}
		if err != nil { // a stray or broken file must not stop sync for everyone: skip it until it changes
			if a.skipped[k] != tag {
				log.Printf("storage: skipping %s: %v", k, err)
			}
			a.skipped[k] = tag
			continue // its project stays as memory has it
		}
		newer, err := a.unknown(s)
		if err != nil {
			return false, err
		}
		docs, recs[k] = append(docs, s), syncRec{tag, sum(data), newer}
	}
	var drop []string // projects deleted in the bucket
	for _, k := range gone {
		if id, ok := a.projectID(k); ok {
			drop = append(drop, id)
		}
	}

	tx, err := a.d.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err := importDocs(tx, docs, drop, false); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil { // not DB.commit: this is the bucket's state, there is nothing to upload
		return false, err
	}
	for _, id := range drop {
		a.d.forgetDir(id)
	}
	for _, k := range gone {
		delete(a.synced, k)
	}
	maps.Copy(a.synced, recs)

	newer := ""
	for _, k := range slices.Sorted(maps.Keys(a.synced)) {
		newer = cmp.Or(newer, a.synced[k].Newer)
	}
	a.mu.Lock()
	was, held := a.newer, a.lockTag != ""
	a.newer = newer
	a.mu.Unlock()
	if newer != "" && was == "" {
		log.Printf("storage: a newer agent-kanban wrote this board (it has %s, which this one doesn't know); it is read-only here until this agent-kanban is upgraded", newer)
	}
	if newer != "" && held {
		a.dropLock(ctx) // taken at the top of this Pull, before the documents were read
	}
	return true, nil
}

type object struct {
	data []byte
	tag  string
}

// fetch downloads keys, 8 at a time: a board's first load is one round trip per project.
func (a *objectAdapter) fetch(ctx context.Context, keys []string) ([]object, error) {
	out := make([]object, len(keys))
	errs := make([]error, len(keys))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i, k := range keys {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			out[i].data, out[i].tag, errs[i] = a.b.Get(ctx, k)
		}()
	}
	wg.Wait()
	return out, errors.Join(errs...)
}
