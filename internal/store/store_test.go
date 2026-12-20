package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func testStore(t *testing.T, s Store) {
	t.Helper()
	ctx := t.Context()
	if _, err := s.Get(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unexpected missing: %v", err)
	}
	if err := s.PutNew(ctx, "packs/one", []byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutNew(ctx, "packs/one", nil); !errors.Is(err, ErrExists) {
		t.Fatalf("replaced existing object: %v", err)
	}
	for _, k := range []string{"meta/two", "packs/zz", "packs/a/b"} {
		if err := s.PutNew(ctx, k, []byte{0}); err != nil {
			t.Fatal(err)
		}
	}
	keys, err := s.List(ctx, "packs/")
	if err != nil || !reflect.DeepEqual(keys, []string{"packs/a/b", "packs/one", "packs/zz"}) {
		t.Fatalf("unexpected list %q: %v", keys, err)
	}
	cas := s.(CASStore)
	if err = cas.Replace(ctx, "packs/one", nil, []byte{3}); !errors.Is(err, ErrConflict) {
		t.Fatalf("bad expected value: %v", err)
	}
	if err = cas.Replace(ctx, "packs/one", []byte{1}, []byte{2}); err != nil {
		t.Fatal(err)
	}
	b, err := s.Get(ctx, "packs/one")
	if err != nil || !bytes.Equal(b, []byte{2}) {
		t.Fatalf("unexpected object %x: %v", b, err)
	}
	if err = s.Delete(ctx, "packs/one"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Get(ctx, "packs/one"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unexpected missing: %v", err)
	}
	if err = s.PutNew(ctx, "../escape", nil); err == nil {
		t.Fatal("accepted traversal")
	}
	if _, err = s.List(ctx, "/"); err == nil {
		t.Fatal("accepted absolute prefix")
	}
}
func TestLocal(t *testing.T) {
	s, err := New(t.Context(), Config{LocalPath: filepath.Join(t.TempDir(), "repo")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.(*localStore).Close()
	testStore(t, s)
}

func TestOpenReadOnlyLocal(t *testing.T) {
	root := t.TempDir()
	const name = "original"
	if err := os.WriteFile(filepath.Join(root, name), []byte("backup"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := OpenReadOnly(t.Context(), Config{LocalPath: root})
	if err != nil {
		t.Fatal(err)
	}
	defer s.(io.Closer).Close()
	if err := s.PutNew(t.Context(), "new", nil); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("read-only store accepted a write: %v", err)
	}
	if err := s.Delete(t.Context(), name); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("read-only store accepted a deletion: %v", err)
	}
	if _, ok := s.(CASStore); ok {
		t.Fatal("read-only store exposes atomic writes")
	}
	if data, err := s.Get(t.Context(), name); err != nil || string(data) != "backup" {
		t.Fatalf("read-only store did not preserve the object: %q, %v", data, err)
	}
	if _, err := OpenReadOnly(t.Context(), Config{LocalPath: root, Prefix: "missing"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("read-only store accepted a missing prefix: %v", err)
	}
}

func TestCheckLocalAccessUsesRepositoryPrefix(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "existing"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := CheckAccess(t.Context(), Config{LocalPath: root, Prefix: "existing/"}); err != nil {
		t.Fatal(err)
	}
	if err := CheckAccess(t.Context(), Config{LocalPath: root, Prefix: "missing"}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a missing prefix passed the access test: %v", err)
	}
	if err := CheckAccess(t.Context(), Config{LocalPath: root, Prefix: "../escape"}); err == nil {
		t.Fatal("an unsafe prefix passed the access test")
	}
}

func TestS3CustomCABundle(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != "/sovrel-test" || req.URL.Query().Get("list-type") != "2" {
			http.Error(w, "unexpected S3 request", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`)
	}))
	t.Cleanup(server.Close)
	cfg := Config{Endpoint: server.URL, Bucket: "sovrel-test", PathStyle: true, AccessKeyID: "test", SecretAccessKey: "test"}
	checkPersonalAccess := func() error {
		store, err := newS3WithPrivilege(t.Context(), cfg, false)
		if err != nil {
			return err
		}
		return store.(*s3Store).checkAccess(t.Context())
	}
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "no-config"))
	t.Setenv("AWS_MAX_ATTEMPTS", "1")
	t.Setenv("AWS_CA_BUNDLE", "")
	if err := checkPersonalAccess(); err == nil || !strings.Contains(err.Error(), "unknown authority") {
		t.Fatalf("untrusted TLS certificate: %v", err)
	}
	bundle := filepath.Join(t.TempDir(), "s3-ca.pem")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(bundle, cert, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CA_BUNDLE", bundle)
	if err := checkPersonalAccess(); err != nil {
		t.Fatalf("explicitly trusted S3 certificate: %v", err)
	}
}

type cacheCountStore struct {
	Store
	mu    sync.Mutex
	gets  int
	lists int
}

func (s *cacheCountStore) Get(ctx context.Context, key string) ([]byte, error) {
	s.mu.Lock()
	s.gets++
	s.mu.Unlock()
	return s.Store.Get(ctx, key)
}

func (s *cacheCountStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.mu.Lock()
	s.lists++
	s.mu.Unlock()
	return s.Store.List(ctx, prefix)
}

func TestMetadataCacheInvalidatesOnMutation(t *testing.T) {
	base, err := New(t.Context(), Config{LocalPath: filepath.Join(t.TempDir(), "repo")})
	if err != nil {
		t.Fatal(err)
	}
	defer base.(*localStore).Close()
	if err := base.PutNew(t.Context(), "commits/one", []byte("first")); err != nil {
		t.Fatal(err)
	}
	tracked := &cacheCountStore{Store: base}
	cached := NewMetadataCache(tracked, 1024)
	first, err := cached.Get(t.Context(), "commits/one")
	if err != nil {
		t.Fatal(err)
	}
	first[0] = 'X'
	second, err := cached.Get(t.Context(), "commits/one")
	if err != nil || string(second) != "first" || tracked.gets != 1 {
		t.Fatalf("cached GET: %q, reads=%d, err=%v", second, tracked.gets, err)
	}
	keys, err := cached.List(t.Context(), "commits/")
	if err != nil {
		t.Fatal(err)
	}
	keys[0] = "changed"
	keys, err = cached.List(t.Context(), "commits/")
	if err != nil || len(keys) != 1 || keys[0] != "commits/one" || tracked.lists != 1 {
		t.Fatalf("cached LIST: %v, reads=%d, err=%v", keys, tracked.lists, err)
	}
	if err := cached.PutNew(t.Context(), "commits/one", []byte("wrong")); !errors.Is(err, ErrExists) {
		t.Fatalf("expected immutable object: %v", err)
	}
	if _, err := cached.Get(t.Context(), "commits/one"); err != nil || tracked.gets != 2 {
		t.Fatalf("existing-object readback did not fetch remote bytes: %v, reads=%d", err, tracked.gets)
	}
	if err := cached.Delete(t.Context(), "commits/one"); err != nil {
		t.Fatal(err)
	}
	if err := cached.PutNew(t.Context(), "commits/one", []byte("second")); err != nil {
		t.Fatal(err)
	}
	data, err := cached.Get(t.Context(), "commits/one")
	if err != nil || string(data) != "second" {
		t.Fatalf("stale object after mutation: %q, %v", data, err)
	}
	if _, err := cached.List(t.Context(), "commits/"); err != nil || tracked.lists != 2 {
		t.Fatalf("stale listing after mutation: %v, reads=%d", err, tracked.lists)
	}
}

func TestLocalIgnoresInterruptedWrites(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "repo")
	initial, err := New(t.Context(), Config{LocalPath: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := initial.(io.Closer).Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "packs"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{tempPrefix, v1TempPrefix} {
		if err := os.WriteFile(filepath.Join(dir, "packs", prefix+"orphan"), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := New(t.Context(), Config{LocalPath: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer s.(*localStore).Close()
	keys, err := s.List(t.Context(), "packs/")
	if err != nil || len(keys) != 0 {
		t.Fatalf("temporary files were listed: %q, %v", keys, err)
	}
}
func TestLocalRace(t *testing.T) {
	ctx := t.Context()
	s, err := New(ctx, Config{LocalPath: filepath.Join(t.TempDir(), "repo")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.(*localStore).Close()
	ch := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func() { ch <- s.PutNew(ctx, "lock", []byte("free")) }()
	}
	countWinners(t, ch, ErrExists)
	for i := 0; i < 8; i++ {
		go func() { ch <- s.(CASStore).Replace(ctx, "lock", []byte("free"), []byte("busy")) }()
	}
	countWinners(t, ch, ErrConflict)
}
func countWinners(t *testing.T, ch chan error, conflict error) {
	t.Helper()
	wins := 0
	for i := 0; i < 8; i++ {
		err := <-ch
		if err == nil {
			wins++
		} else if !errors.Is(err, conflict) {
			t.Fatal(err)
		}
	}
	if wins != 1 {
		t.Fatalf("expected one winner, got %d", wins)
	}
}
func TestBoundaries(t *testing.T) {
	dir, elsewhere := t.TempDir(), t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(dir, "outside")); err != nil {
		t.Fatal(err)
	}
	if _, err := New(t.Context(), Config{LocalPath: dir, Prefix: "outside/nested"}); err == nil {
		t.Fatal("escaped local root")
	}
	if _, err := New(t.Context(), Config{Bucket: "test", Endpoint: "http://example.org"}); err == nil {
		t.Fatal("insecure remote endpoint")
	}
}

func TestInlineS3CredentialsOverrideEnvironment(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "environment-access")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "environment-secret")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "missing-profile"))
	legacy, err := New(t.Context(), Config{Bucket: "test", Region: "eu-west-1"})
	if err != nil {
		t.Fatal(err)
	}
	legacyKeys, err := legacy.(*s3Store).client.Options().Credentials.Retrieve(t.Context())
	if err != nil || legacyKeys.AccessKeyID != "environment-access" {
		t.Fatalf("existing AWS credential fallback: %v", err)
	}
	cfg := Config{Bucket: "test", Region: "eu-west-1", AccessKeyID: "inline-access", SecretAccessKey: "inline-secret", SessionToken: "inline-token"}
	s, err := New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.(*s3Store).client.Options().Credentials.Retrieve(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessKeyID != cfg.AccessKeyID || got.SecretAccessKey != cfg.SecretAccessKey || got.SessionToken != cfg.SessionToken {
		t.Fatal("S3 client did not use all three inline credential fields")
	}
	for _, invalid := range []Config{
		{Bucket: "test", AccessKeyID: "only-access"},
		{Bucket: "test", SecretAccessKey: "only-secret"},
		{Bucket: "test", SessionToken: "only-token"},
	} {
		if _, err := New(t.Context(), invalid); err == nil {
			t.Fatal("incomplete inline credentials were accepted")
		}
	}
}

// A scripted HTTP transport exercises real SDK serialization and pagination
// without listening on a port or relying on a deployed S3 service.
type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }
func TestS3Protocol(t *testing.T) {
	var mu sync.Mutex
	objects := map[string][]byte{}
	sawPagination := false
	transport := transportFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
			t.Fatal("request not signed")
		}
		if !strings.HasPrefix(r.URL.Path, "/bucket") {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		path := strings.TrimPrefix(r.URL.Path, "/bucket/")
		reply := func(status int, body string) *http.Response {
			return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/xml"}, "Etag": []string{fmt.Sprintf("%q", string(objects[path]))}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}
		}
		if r.URL.Query().Get("list-type") == "2" {
			if r.URL.Query().Get("prefix") != "repo/packs/" {
				t.Fatal("incorrect list prefix")
			}
			if r.URL.Query().Get("continuation-token") == "page2" {
				sawPagination = true
				return reply(200, "<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>repo/packs/a/b</Key></Contents></ListBucketResult>"), nil
			}
			return reply(200, "<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>page2</NextContinuationToken><Contents><Key>repo/packs/zz</Key></Contents><Contents><Key>repo/packs/one</Key></Contents></ListBucketResult>"), nil
		}
		if !strings.HasPrefix(path, "repo/") {
			t.Fatal("escaped bucket prefix")
		}
		data, exists := objects[path]
		switch r.Method {
		case "GET":
			if !exists {
				return reply(404, "<Error><Code>NoSuchKey</Code></Error>"), nil
			}
			return reply(200, string(data)), nil
		case "PUT":
			if r.Header.Get("If-None-Match") != "*" && r.Header.Get("If-Match") == "" {
				t.Fatal("unconditional write")
			}
			if exists && r.Header.Get("If-None-Match") == "*" {
				return reply(412, "<Error><Code>PreconditionFailed</Code></Error>"), nil
			}
			if m := r.Header.Get("If-Match"); m != "" && m != fmt.Sprintf("%q", string(data)) {
				return reply(412, "<Error><Code>PreconditionFailed</Code></Error>"), nil
			}
			var err error
			objects[path], err = io.ReadAll(r.Body)
			return reply(200, ""), err
		case "DELETE":
			delete(objects, path)
			return reply(204, ""), nil
		}
		return nil, errors.New("unexpected request")
	})
	cfg := aws.Config{Region: "test-1", Credentials: credentials.NewStaticCredentialsProvider("access", "secret", ""), HTTPClient: transport, RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired, ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired}
	client := s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true; o.BaseEndpoint = aws.String("https://s3.test") })
	testStore(t, &s3Store{client: client, bucket: "bucket", prefix: "repo/"})
	if !sawPagination {
		t.Fatal("did not consume final S3 page")
	}
}

func TestReplicaObjectLockRequiresConfirmation(t *testing.T) {
	for _, confirm := range []bool{false, true} {
		var until string
		var mu sync.Mutex
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			switch r.Method {
			case "PUT":
				until = r.Header.Get("X-Amz-Object-Lock-Retain-Until-Date")
				if until == "" || r.Header.Get("X-Amz-Object-Lock-Mode") != "GOVERNANCE" || r.Header.Get("X-Amz-Checksum-Sha256") == "" || r.Header.Get("If-None-Match") != "*" {
					t.Error("missing lock, checksum or immutable write precondition")
				}
			case "HEAD":
				if confirm {
					w.Header().Set("X-Amz-Object-Lock-Retain-Until-Date", until)
					w.Header().Set("X-Amz-Object-Lock-Mode", "GOVERNANCE")
					w.Header().Set("X-Amz-Version-Id", "fixture-1")
				}
			default:
				t.Error(r.Method)
			}
		}))
		t.Cleanup(server.Close)
		remote, err := newS3WithPrivilege(t.Context(), Config{Endpoint: server.URL, PathStyle: true, Bucket: "test", AccessKeyID: "fixture", SecretAccessKey: "fixture", ObjectLockMode: "governance", ObjectLockDays: 30}, false)
		if err != nil {
			t.Fatal(err)
		}
		err = remote.PutNew(t.Context(), "packs/test", []byte("fixture"))
		if (err == nil) != confirm {
			t.Fatal("lock confirmation", confirm, err)
		}
	}
}

func TestLocalS3ObjectLock(t *testing.T) {
	if os.Getenv("SOVREL_TEST_LOCKED_S3") != "1" {
		t.Skip("requires disposable local S3 bucket with Object Lock")
	}
	endpoint := os.Getenv("SOVREL_TEST_S3_ENDPOINT")
	if endpoint == "" {
		endpoint = "http://127.0.0.1:19843"
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Scheme != "http" || u.User != nil || u.Port() == "" {
		t.Fatal("object lock fixture requires a local test endpoint")
	}
	remote, err := newS3WithPrivilege(t.Context(), Config{
		Endpoint: endpoint, Bucket: "sovreltestlocked", Region: "us-east-1", PathStyle: true,
		AccessKeyID: os.Getenv("AWS_ACCESS_KEY_ID"), SecretAccessKey: os.Getenv("AWS_SECRET_ACCESS_KEY"),
		ObjectLockMode: "governance", ObjectLockDays: 1,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	key := "packs/" + rand.Text()
	for range 2 {
		if err := copyExact(t.Context(), remote, key, []byte("fixture")); err != nil {
			t.Fatal(err)
		}
	}
}
