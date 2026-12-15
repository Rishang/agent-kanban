package objstore

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// TestSigV4 checks the signer against AWS's published example: "GET Object" in
// "Signature Calculations for the Authorization Header: Transferring Payload in a Single Chunk".
func TestSigV4(t *testing.T) {
	b := &s3Bucket{region: "us-east-1", key: "AKIAIOSFODNN7EXAMPLE", secret: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}
	req, _ := http.NewRequest("GET", "https://examplebucket.s3.amazonaws.com/test.txt", nil)
	req.Header.Set("Range", "bytes=0-9")
	b.sign(req, nil, time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC))
	want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, " +
		"SignedHeaders=host;range;x-amz-content-sha256;x-amz-date, Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
	if got := req.Header.Get("Authorization"); got != want {
		t.Fatalf("authorization\n got %s\nwant %s", got, want)
	}
}

func TestFSBucket(t *testing.T) { testBucket(t, "file://"+t.TempDir()) }

// TestS3Live runs the same checks against a real S3-compatible server, e.g. RustFS:
//
//	docker run -d -p 9000:9000 -e RUSTFS_ACCESS_KEY=rustfsadmin -e RUSTFS_SECRET_KEY=rustfsadmin rustfs/rustfs
//	AGENT_KANBAN_S3_LIVE='s3://kanban/test?endpoint=http://127.0.0.1:9000' AWS_ACCESS_KEY_ID=rustfsadmin AWS_SECRET_ACCESS_KEY=rustfsadmin go test ./internal/objstore
//
// The bucket must exist.
func TestS3Live(t *testing.T) {
	raw := os.Getenv("AGENT_KANBAN_S3_LIVE")
	if raw == "" {
		t.Skip("set AGENT_KANBAN_S3_LIVE to an s3:// url")
	}
	testBucket(t, raw)
}

func testBucket(t *testing.T, raw string) {
	ctx := context.Background()
	b, prefix, err := OpenBucket(raw)
	if err != nil {
		t.Fatal(err)
	}
	k := prefix + "t-" + strings.ReplaceAll(t.Name(), "/", "-") + "/obj.json"
	b.Delete(ctx, k)
	if _, _, err := b.Get(ctx, k); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("get missing: %v", err)
	}
	e1, err := b.Put(ctx, k, []byte(`{"v":1}`), "*")
	if err != nil {
		t.Fatal("create:", err)
	}
	if _, err := b.Put(ctx, k, []byte(`{"v":9}`), "*"); !errors.Is(err, ErrPrecondition) {
		t.Fatalf("second create should fail, got %v", err)
	}
	e2, err := b.Put(ctx, k, []byte(`{"v":2}`), e1)
	if err != nil {
		t.Fatal("swap:", err)
	}
	if _, err := b.Put(ctx, k, []byte(`{"v":3}`), e1); !errors.Is(err, ErrPrecondition) {
		t.Fatalf("stale swap should fail, got %v", err)
	}
	data, tag, err := b.Get(ctx, k)
	if err != nil || string(data) != `{"v":2}` || tag != e2 {
		t.Fatalf("get = %s %s %v, want v2 %s", data, tag, err, e2)
	}
	ls, err := b.List(ctx, prefix+"t-")
	if err != nil || ls[k] != e2 {
		t.Fatalf("list = %v %v", ls, err)
	}
	if err := b.Delete(ctx, k); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.Get(ctx, k); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("get deleted: %v", err)
	}
}

func TestCanonicalQuery(t *testing.T) {
	q := url.Values{"prefix": {"a b/c"}, "list-type": {"2"}}
	if got := canonicalQuery(q); got != "list-type=2&prefix=a%20b%2Fc" {
		t.Fatal(got)
	}
}

// The region goes into the AWS hostname, so it must be a plain region name.
func TestS3RegionChecked(t *testing.T) {
	env := func(k string) string {
		return map[string]string{"AWS_ACCESS_KEY_ID": "k", "AWS_SECRET_ACCESS_KEY": "s"}[k]
	}
	if _, _, err := OpenBucketEnv("s3://b?region=evil.example%2F", env); err == nil {
		t.Fatal("accepted a region that changes the host")
	}
	if _, _, err := OpenBucketEnv("s3://b?region=eu-west-1", env); err != nil {
		t.Fatal(err)
	}
}
