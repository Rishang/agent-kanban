// Package objstore is the bucket layer under the object storage adapter (internal/store/replica.go).
// A Bucket is a flat key → bytes store with ETags and conditional writes. That is everything the
// adapter needs to keep the board as JSON objects plus a one-writer lease.
//
//	OpenBucket("s3://bucket/prefix?region=…&endpoint=…") → S3 client signed with SigV4 (s3.go): AWS, RustFS, MinIO, R2
//	OpenBucket("file:///path")                           → a folder (fs.go): local disk, NFS, an AWS S3 Files mount
//
// Both are picked by URL scheme from the factories map below. Read s3.go or fs.go next.
package objstore

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
)

// Bucket stores whole objects by key. Missing keys return an error that matches fs.ErrNotExist.
type Bucket interface {
	Get(ctx context.Context, key string) (data []byte, etag string, err error)
	// Put writes key. The ifMatch value says when the write is allowed:
	//   ""   always (unconditional)
	//   "*"  only if key does not exist yet (create)
	//   etag only if key's current ETag is etag (compare-and-swap)
	// When the condition fails, Put returns ErrPrecondition and writes nothing.
	Put(ctx context.Context, key string, data []byte, ifMatch string) (etag string, err error)
	Delete(ctx context.Context, key string) error
	// List returns key → ETag for every key that starts with prefix.
	List(ctx context.Context, prefix string) (map[string]string, error)
}

// ErrPrecondition means a conditional Put lost: someone else created or changed the key first.
var ErrPrecondition = errors.New("precondition failed: the object changed")

// BucketFactory builds a Bucket from a parsed URL; credentials come from env (os.Getenv in production).
type BucketFactory func(u *url.URL, env func(string) string) (Bucket, error)

var factories = map[string]BucketFactory{"s3": newS3, "file": newFS}

// OpenBucket picks a factory by the URL's scheme. The prefix it returns comes from the URL path for s3
// (s3://bucket/prefix → "prefix/"); file URLs carry their whole path in the bucket root, so the prefix is "".
// Every key the adapter uses goes under the prefix.
func OpenBucket(raw string) (b Bucket, prefix string, err error) {
	return OpenBucketEnv(raw, os.Getenv)
}

// OpenBucketEnv is OpenBucket with credentials looked up through env, so the board's setup can test
// settings that aren't saved yet.
func OpenBucketEnv(raw string, env func(string) string) (b Bucket, prefix string, err error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, "", err
	}
	f, ok := factories[u.Scheme]
	if !ok {
		return nil, "", fmt.Errorf("unknown bucket scheme %q; use one of %s", u.Scheme, strings.Join(slices.Sorted(maps.Keys(factories)), ", "))
	}
	if b, err = f(u, env); err != nil {
		return nil, "", err
	}
	if u.Scheme == "s3" {
		if prefix = strings.Trim(u.Path, "/"); prefix != "" {
			prefix += "/"
		}
	}
	return b, prefix, nil
}
