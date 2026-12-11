// Folder bucket: objects are files under a root folder, for file:///path URLs. That covers local disk,
// a network share and an AWS S3 Files mount (S3 exposed as a file system).
// ETags are content hashes. Conditional writes take a short-lived <key>.lock file (O_EXCL, which is
// atomic on local disks and NFS), compare, then rename into place. That works on Windows too, with no flock.
package objstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

type fsBucket struct {
	root string
	mu   sync.Mutex
	tags map[string]fileTag // path → ETag as of the file List last hashed
}

// fileTag is a file's ETag, valid while the file is the same one (Put renames a new file into place, so
// every write is a new file) with the same size and mtime.
type fileTag struct {
	fi  fs.FileInfo
	tag string
}

func newFS(u *url.URL, _ func(string) string) (Bucket, error) {
	if u.Host != "" && u.Host != "localhost" { // file://mnt/x would silently mean /x
		return nil, fmt.Errorf("file url %q has a host; use three slashes: file:///path/to/folder", u.String())
	}
	p := u.Path
	if runtime.GOOS == "windows" && len(p) > 2 && p[0] == '/' && p[2] == ':' {
		p = p[1:] // file:///C:/kanban → C:/kanban
	}
	if p == "" {
		return nil, errors.New("file url needs a path: file:///path/to/folder")
	}
	root := filepath.Clean(filepath.FromSlash(p))
	return &fsBucket{root: root, tags: map[string]fileTag{}}, os.MkdirAll(root, 0o700)
}

func (b *fsBucket) path(key string) (string, error) {
	if !fs.ValidPath(key) {
		return "", fmt.Errorf("invalid object key %q", key)
	}
	return filepath.Join(b.root, filepath.FromSlash(key)), nil
}

func hashTag(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:16])
}

func (b *fsBucket) Get(_ context.Context, key string) ([]byte, string, error) {
	p, err := b.path(key)
	if err != nil {
		return nil, "", err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, "", err // *PathError wraps fs.ErrNotExist
	}
	return data, hashTag(data), nil
}

func (b *fsBucket) Put(_ context.Context, key string, data []byte, ifMatch string) (string, error) {
	p, err := b.path(key)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", err
	}
	if ifMatch != "" {
		unlock, err := lockFile(p + ".lock")
		if err != nil {
			return "", err
		}
		defer unlock()
		cur, err := os.ReadFile(p)
		missing := errors.Is(err, fs.ErrNotExist)
		if err != nil && !missing {
			return "", err // unreadable is not "absent": never create over it
		}
		switch {
		case ifMatch == "*" && !missing, // create-only, but it exists
			ifMatch != "*" && missing,                 // replace a version, but it's gone
			ifMatch != "*" && hashTag(cur) != ifMatch: // replace a version, but it changed
			return "", ErrPrecondition
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), filepath.Base(p)+".*.tmp")
	if err != nil {
		return "", err
	}
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), p)
	}
	if err != nil {
		os.Remove(tmp.Name())
		return "", err
	}
	return hashTag(data), nil
}

// breakStale removes lock file p if it still holds the token seen, judged stale by the caller. Breakers
// take turns through p+".break" (O_EXCL), so two of them can never remove each other's fresh lock, and
// nothing is ever renamed or put back. A guard left by a crashed breaker is itself broken the same way.
func breakStale(p string, seen []byte) {
	guard := p + ".break"
	g, err := os.OpenFile(guard, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if old, rerr := os.ReadFile(guard); rerr == nil && len(old) == 0 {
			// ponytail: an empty guard means a breaker crashed mid-break (a microsecond window); clear it
			// after a pause so the next round can break the lock.
			time.Sleep(time.Second)
			if again, _ := os.ReadFile(guard); len(again) == 0 {
				os.Remove(guard)
			}
		}
		return // another breaker is at work: wait and look again
	}
	defer os.Remove(guard)
	defer g.Close()
	if cur, err := os.ReadFile(p); err == nil && bytes.Equal(cur, seen) {
		os.Remove(p) // still the stale token: only breakers change it, and they take turns
	}
}

// lockFile serialises conditional writes to one key across processes and machines sharing the folder.
// The lock file holds a random token: unlock removes it only while it still holds ours, and a waiter
// breaks a lock only after seeing the same token for 10s of its own clock (see breakStale). No file mtimes
// are compared, so a share whose clock differs from ours can't make a live lock look stale.
// ponytail: a crashed holder delays writers by ~10s; fine because the critical section is one small write.
func lockFile(p string) (unlock func(), err error) {
	tok := make([]byte, 8)
	rand.Read(tok)
	var seen []byte
	var seenAt time.Time
	for deadline := time.Now().Add(15 * time.Second); ; {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, err = f.Write(tok)
			f.Close()
			if err != nil {
				os.Remove(p)
				return nil, err
			}
			return func() {
				if cur, err := os.ReadFile(p); err == nil && bytes.Equal(cur, tok) {
					os.Remove(p)
				}
			}, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		cur, rerr := os.ReadFile(p)
		switch {
		case rerr != nil: // released meanwhile: try again
		case !bytes.Equal(cur, seen) || seenAt.IsZero():
			seen, seenAt = cur, time.Now()
		case time.Since(seenAt) > 10*time.Second:
			breakStale(p, seen)
			seen, seenAt = nil, time.Time{}
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%s: %w (another writer holds it)", p, ErrPrecondition)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (b *fsBucket) Delete(_ context.Context, key string) error {
	p, err := b.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (b *fsBucket) List(_ context.Context, prefix string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.WalkDir(b.root, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		rel, err := filepath.Rel(b.root, p)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if !strings.HasPrefix(key, prefix) || strings.HasSuffix(key, ".lock") || strings.HasSuffix(key, ".tmp") || strings.HasSuffix(key, ".break") {
			return nil
		}
		out[key], err = b.tag(p)
		return err
	})
	return out, err
}

// tag is file p's ETag, hashed again only when the file changed: List runs every sync round, and on a
// network share or an S3 Files mount reading every document each time would download the whole board.
func (b *fsBucket) tag(p string) (string, error) {
	fi, err := os.Stat(p)
	if err != nil {
		return "", err
	}
	b.mu.Lock()
	c, ok := b.tags[p]
	b.mu.Unlock()
	if ok && os.SameFile(c.fi, fi) && c.fi.Size() == fi.Size() && c.fi.ModTime().Equal(fi.ModTime()) {
		return c.tag, nil
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	t := hashTag(data)
	b.mu.Lock()
	b.tags[p] = fileTag{fi, t}
	b.mu.Unlock()
	return t, nil
}
