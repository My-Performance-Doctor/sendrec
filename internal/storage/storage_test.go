package storage_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sendrec/sendrec/internal/storage"
)

func newTestStorage(t *testing.T, cfg storage.Config) *storage.Storage {
	t.Helper()
	if cfg.Endpoint == "" {
		cfg.Endpoint = "http://localhost:1"
	}
	if cfg.Bucket == "" {
		cfg.Bucket = "test-bucket"
	}
	if cfg.AccessKey == "" {
		cfg.AccessKey = "testkey"
	}
	if cfg.SecretKey == "" {
		cfg.SecretKey = "testsecret"
	}
	store, err := storage.New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("failed to create storage: %v", err)
	}
	return store
}

func TestNewWithDefaultRegion(t *testing.T) {
	store, err := storage.New(context.Background(), storage.Config{
		Endpoint:  "http://localhost:1",
		Bucket:    "test-bucket",
		AccessKey: "testkey",
		SecretKey: "testsecret",
	})
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if store == nil {
		t.Fatal("expected non-nil storage")
	}
}

func TestNewWithCustomRegion(t *testing.T) {
	store, err := storage.New(context.Background(), storage.Config{
		Endpoint:  "http://localhost:1",
		Bucket:    "test-bucket",
		AccessKey: "testkey",
		SecretKey: "testsecret",
		Region:    "eu-central-1",
	})
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if store == nil {
		t.Fatal("expected non-nil storage")
	}
}

func TestNewWithValidConfig(t *testing.T) {
	store, err := storage.New(context.Background(), storage.Config{
		Endpoint:  "http://localhost:1",
		Bucket:    "my-bucket",
		AccessKey: "access",
		SecretKey: "secret",
		Region:    "us-west-2",
	})
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if store == nil {
		t.Fatal("expected non-nil storage")
	}
}

func TestConfigDefaultRegionAppliedWhenEmpty(t *testing.T) {
	cfg := storage.Config{
		Endpoint:  "http://localhost:1",
		Bucket:    "test-bucket",
		AccessKey: "testkey",
		SecretKey: "testsecret",
		Region:    "",
	}

	store, err := storage.New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("expected no error with empty region, got: %v", err)
	}
	if store == nil {
		t.Fatal("expected non-nil storage when region is empty")
	}

	// Verify presigning works, which confirms the region was set internally.
	url, err := store.GenerateDownloadURL(context.Background(), "test-key", 15*time.Minute)
	if err != nil {
		t.Fatalf("presigning failed with default region: %v", err)
	}
	if url == "" {
		t.Fatal("expected non-empty presigned URL with default region")
	}
}

func TestGenerateUploadURLReturnsNonEmptyURL(t *testing.T) {
	store := newTestStorage(t, storage.Config{})

	url, err := store.GenerateUploadURL(context.Background(), "videos/abc.mp4", "video/mp4", 1024, 15*time.Minute)
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if url == "" {
		t.Fatal("expected non-empty upload URL")
	}
}

func TestGenerateUploadURLContainsBucket(t *testing.T) {
	bucket := "my-upload-bucket"
	store := newTestStorage(t, storage.Config{Bucket: bucket})

	url, err := store.GenerateUploadURL(context.Background(), "file.txt", "text/plain", 0, 10*time.Minute)
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if !strings.Contains(url, bucket) {
		t.Fatalf("expected URL to contain bucket %q, got: %s", bucket, url)
	}
}

func TestGenerateUploadURLContainsKey(t *testing.T) {
	store := newTestStorage(t, storage.Config{})
	key := "recordings/session-123/video.webm"

	url, err := store.GenerateUploadURL(context.Background(), key, "video/webm", 2048, 15*time.Minute)
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if !strings.Contains(url, "recordings") || !strings.Contains(url, "video.webm") {
		t.Fatalf("expected URL to contain key path segments, got: %s", url)
	}
}

func TestGenerateUploadURLWithZeroContentLength(t *testing.T) {
	store := newTestStorage(t, storage.Config{})

	url, err := store.GenerateUploadURL(context.Background(), "file.bin", "application/octet-stream", 0, 5*time.Minute)
	if err != nil {
		t.Fatalf("expected no error with zero content length, got: %v", err)
	}
	if url == "" {
		t.Fatal("expected non-empty URL with zero content length")
	}
}

func TestGenerateDownloadURLReturnsNonEmptyURL(t *testing.T) {
	store := newTestStorage(t, storage.Config{})

	url, err := store.GenerateDownloadURL(context.Background(), "videos/abc.mp4", 15*time.Minute)
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if url == "" {
		t.Fatal("expected non-empty download URL")
	}
}

func TestGenerateDownloadURLSignsOnlyHostHeader(t *testing.T) {
	store := newTestStorage(t, storage.Config{})

	presignedURL, err := store.GenerateDownloadURL(context.Background(), "videos/abc.mp4", 15*time.Minute)
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	parsedURL, err := url.Parse(presignedURL)
	if err != nil {
		t.Fatalf("parse presigned URL: %v", err)
	}
	if got := parsedURL.Query().Get("X-Amz-SignedHeaders"); got != "host" {
		t.Fatalf("expected only host signed header, got %q", got)
	}
}

func TestGenerateDownloadURLContainsBucket(t *testing.T) {
	bucket := "my-download-bucket"
	store := newTestStorage(t, storage.Config{Bucket: bucket})

	url, err := store.GenerateDownloadURL(context.Background(), "file.txt", 10*time.Minute)
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if !strings.Contains(url, bucket) {
		t.Fatalf("expected URL to contain bucket %q, got: %s", bucket, url)
	}
}

func TestGenerateDownloadURLContainsKey(t *testing.T) {
	store := newTestStorage(t, storage.Config{})
	key := "recordings/session-456/video.mp4"

	url, err := store.GenerateDownloadURL(context.Background(), key, 15*time.Minute)
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if !strings.Contains(url, "recordings") || !strings.Contains(url, "video.mp4") {
		t.Fatalf("expected URL to contain key path segments, got: %s", url)
	}
}

// s3ErrorResponse builds a minimal S3 XML error body that the AWS SDK can parse.
func s3ErrorResponse(code, message string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>%s</Message></Error>`, code, message)
}

// newFakeS3Server creates an httptest server with the given handler and a
// storage.Storage client pointed at it. The caller must call ts.Close()
// when done.
func newFakeS3Server(t *testing.T, handler http.HandlerFunc) (*httptest.Server, *storage.Storage) {
	t.Helper()
	ts := httptest.NewServer(handler)
	store, err := storage.New(context.Background(), storage.Config{
		Endpoint:  ts.URL,
		Bucket:    "test-bucket",
		AccessKey: "testkey",
		SecretKey: "testsecret",
	})
	if err != nil {
		ts.Close()
		t.Fatalf("failed to create storage with fake server: %v", err)
	}
	return ts, store
}

// ---------------------------------------------------------------------------
// DeleteObject
// ---------------------------------------------------------------------------

func TestDeleteObjectSuccess(t *testing.T) {
	var mu sync.Mutex
	var calledPath string
	var calledMethod string

	ts, store := newFakeS3Server(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calledPath = r.URL.Path
		calledMethod = r.Method
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	defer ts.Close()

	err := store.DeleteObject(context.Background(), "videos/abc.mp4")
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if calledMethod != http.MethodDelete {
		t.Fatalf("expected DELETE method, got: %s", calledMethod)
	}
	if !strings.Contains(calledPath, "test-bucket") || !strings.Contains(calledPath, "videos/abc.mp4") {
		t.Fatalf("expected path to contain bucket and key, got: %s", calledPath)
	}
}

func TestDeleteObjectError(t *testing.T) {
	ts, store := newFakeS3Server(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, s3ErrorResponse("AccessDenied", "Access Denied"))
	})
	defer ts.Close()

	err := store.DeleteObject(context.Background(), "videos/abc.mp4")
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	if !strings.Contains(err.Error(), "delete object") {
		t.Fatalf("expected error to contain 'delete object', got: %v", err)
	}
}

// ---------------------------------------------------------------------------
// EnsureBucket
// ---------------------------------------------------------------------------

func TestEnsureBucketAlreadyExists(t *testing.T) {
	var mu sync.Mutex
	var methods []string

	ts, store := newFakeS3Server(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		methods = append(methods, r.Method)
		mu.Unlock()

		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		// Any other call is unexpected in this test.
		w.WriteHeader(http.StatusOK)
	})
	defer ts.Close()

	err := store.EnsureBucket(context.Background())
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, m := range methods {
		if m == http.MethodPut {
			t.Fatal("CreateBucket (PUT) should not be called when bucket already exists")
		}
	}
}

func TestEnsureBucketCreatesWhenMissing(t *testing.T) {
	var mu sync.Mutex
	var createdBucket bool

	ts, store := newFakeS3Server(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, s3ErrorResponse("NotFound", "Not Found"))
			return
		}
		if r.Method == http.MethodPut {
			createdBucket = true
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	defer ts.Close()

	err := store.EnsureBucket(context.Background())
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !createdBucket {
		t.Fatal("expected CreateBucket to be called when bucket is missing")
	}
}

func TestEnsureBucketCreateFails(t *testing.T) {
	ts, store := newFakeS3Server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, s3ErrorResponse("NotFound", "Not Found"))
			return
		}
		if r.Method == http.MethodPut {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = fmt.Fprint(w, s3ErrorResponse("InternalError", "Internal Server Error"))
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	defer ts.Close()

	err := store.EnsureBucket(context.Background())
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	if !strings.Contains(err.Error(), "create bucket") {
		t.Fatalf("expected error to contain 'create bucket', got: %v", err)
	}
}

// ---------------------------------------------------------------------------
// GenerateUploadURL — upload limit & nil receiver
// ---------------------------------------------------------------------------

func TestGenerateUploadURL_ExceedsMaxBytes(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	store, err := storage.New(context.Background(), storage.Config{
		Endpoint:       ts.URL,
		Bucket:         "test-bucket",
		AccessKey:      "testkey",
		SecretKey:      "testsecret",
		MaxUploadBytes: 1024,
	})
	if err != nil {
		t.Fatalf("failed to create storage: %v", err)
	}

	_, err = store.GenerateUploadURL(context.Background(), "big.bin", "application/octet-stream", 2048, 15*time.Minute)
	if err == nil {
		t.Fatal("expected error for oversized upload, got nil")
	}
	if !strings.Contains(err.Error(), "file too large") {
		t.Fatalf("expected error to contain 'file too large', got: %v", err)
	}
}

func TestGenerateUploadURL_NilStorage(t *testing.T) {
	var s *storage.Storage

	_, err := s.GenerateUploadURL(context.Background(), "key.bin", "application/octet-stream", 100, 5*time.Minute)
	if err == nil {
		t.Fatal("expected error from nil storage, got nil")
	}
	if !strings.Contains(err.Error(), "not initialized") {
		t.Fatalf("expected error to contain 'not initialized', got: %v", err)
	}
}

// ---------------------------------------------------------------------------
// GenerateDownloadURLWithDisposition
// ---------------------------------------------------------------------------

func TestGenerateDownloadURLWithDisposition_Success(t *testing.T) {
	bucket := "test-bucket"
	store := newTestStorage(t, storage.Config{Bucket: bucket})

	url, err := store.GenerateDownloadURLWithDisposition(context.Background(), "videos/demo.mp4", "demo.mp4", 15*time.Minute)
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if url == "" {
		t.Fatal("expected non-empty URL")
	}
	if !strings.Contains(url, bucket) {
		t.Fatalf("expected URL to contain bucket %q, got: %s", bucket, url)
	}
}

func TestGenerateDownloadURLWithDisposition_SpecialChars(t *testing.T) {
	store := newTestStorage(t, storage.Config{})

	// Filename with quotes, backslashes, and a control character (tab).
	filename := "file\"with\\special\tchars.mp4"
	url, err := store.GenerateDownloadURLWithDisposition(context.Background(), "videos/special.mp4", filename, 15*time.Minute)
	if err != nil {
		t.Fatalf("expected no error for special-char filename, got: %v", err)
	}
	if url == "" {
		t.Fatal("expected non-empty URL for special-char filename")
	}
}

// ---------------------------------------------------------------------------
// HeadObject
// ---------------------------------------------------------------------------

func TestHeadObject_Success(t *testing.T) {
	ts, store := newFakeS3Server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", "12345")
			w.Header().Set("Content-Type", "video/mp4")
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	defer ts.Close()

	size, contentType, err := store.HeadObject(context.Background(), "videos/clip.mp4")
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if size != 12345 {
		t.Fatalf("expected content length 12345, got: %d", size)
	}
	if contentType != "video/mp4" {
		t.Fatalf("expected content type video/mp4, got: %s", contentType)
	}
}

func TestHeadObject_NotFound(t *testing.T) {
	ts, store := newFakeS3Server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	defer ts.Close()

	_, _, err := store.HeadObject(context.Background(), "missing/key.mp4")
	if err == nil {
		t.Fatal("expected error for missing object, got nil")
	}
	if !strings.Contains(err.Error(), "head object") {
		t.Fatalf("expected error to contain 'head object', got: %v", err)
	}
}

// ---------------------------------------------------------------------------
// DownloadToFile
// ---------------------------------------------------------------------------

func TestDownloadToFile_Success(t *testing.T) {
	expectedBody := "fake video content"

	ts, store := newFakeS3Server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, expectedBody)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	defer ts.Close()

	destPath := t.TempDir() + "/downloaded.bin"

	err := store.DownloadToFile(context.Background(), "videos/clip.mp4", destPath)
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}

	data, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatalf("failed to read downloaded file: %v", err)
	}
	if string(data) != expectedBody {
		t.Fatalf("expected file content %q, got %q", expectedBody, string(data))
	}
}

// ---------------------------------------------------------------------------
// UploadFile
// ---------------------------------------------------------------------------

func TestUploadFile_Success(t *testing.T) {
	expectedContent := "uploaded file content"

	var mu sync.Mutex
	var receivedBody string
	var receivedMethod string

	ts, store := newFakeS3Server(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		if r.Method == http.MethodPut {
			receivedMethod = r.Method
			body, _ := io.ReadAll(r.Body)
			receivedBody = string(body)
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	defer ts.Close()

	srcPath := t.TempDir() + "/upload.txt"
	if err := os.WriteFile(srcPath, []byte(expectedContent), 0o644); err != nil {
		t.Fatalf("failed to write temp file: %v", err)
	}

	err := store.UploadFile(context.Background(), "uploads/file.txt", srcPath, "text/plain")
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if receivedMethod != http.MethodPut {
		t.Fatalf("expected PUT method, got: %s", receivedMethod)
	}
	if receivedBody != expectedContent {
		t.Fatalf("expected body %q, got %q", expectedContent, receivedBody)
	}
}

// fakeS3 answers the bucket-CORS calls EnsureCORS makes and records any
// configuration it is sent.
func fakeS3(t *testing.T, getCORS func(w http.ResponseWriter)) (*httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var puts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.URL.Query()["cors"]; !ok {
			http.Error(w, "unexpected request "+r.Method+" "+r.URL.String(), http.StatusTeapot)
			return
		}
		switch r.Method {
		case http.MethodGet:
			getCORS(w)
		case http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			puts = append(puts, string(body))
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "unexpected method", http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &puts
}

// Browsers upload straight to the bucket, so without CORS every upload on a
// fresh install fails. Garage ignores the admin-API setting garage-init used,
// so the app sets it itself through the S3 API.
func TestEnsureCORS_SetsRulesWhenBucketHasNone(t *testing.T) {
	srv, puts := fakeS3(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>NoSuchCORSConfiguration</Code><Message>none</Message></Error>`)
	})
	store := newTestStorage(t, storage.Config{Endpoint: srv.URL})

	if err := store.EnsureCORS(context.Background(), "https://videos.example.com"); err != nil {
		t.Fatalf("EnsureCORS: %v", err)
	}
	if len(*puts) != 1 {
		t.Fatalf("want one CORS configuration sent, got %d", len(*puts))
	}
	for _, want := range []string{"<AllowedOrigin>https://videos.example.com</AllowedOrigin>", "<AllowedMethod>PUT</AllowedMethod>", "<AllowedMethod>GET</AllowedMethod>", "<AllowedHeader>*</AllowedHeader>", "<ExposeHeader>ETag</ExposeHeader>"} {
		if !strings.Contains((*puts)[0], want) {
			t.Errorf("want %s in the CORS configuration, got %s", want, (*puts)[0])
		}
	}
}

// An operator's own CORS rules are theirs: leave them alone.
func TestEnsureCORS_KeepsExistingRules(t *testing.T) {
	srv, puts := fakeS3(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><CORSConfiguration><CORSRule><AllowedOrigin>https://other.example</AllowedOrigin><AllowedMethod>GET</AllowedMethod></CORSRule></CORSConfiguration>`)
	})
	store := newTestStorage(t, storage.Config{Endpoint: srv.URL})

	if err := store.EnsureCORS(context.Background(), "https://videos.example.com"); err != nil {
		t.Fatalf("EnsureCORS: %v", err)
	}
	if len(*puts) != 0 {
		t.Errorf("existing CORS rules were overwritten: %v", *puts)
	}
}

// A provider without the CORS API reports an error for the caller to warn
// about; it is not a reason to refuse to start.
func TestEnsureCORS_ReportsUnsupportedProvider(t *testing.T) {
	srv, puts := fakeS3(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusNotImplemented)
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>NotImplemented</Code><Message>no</Message></Error>`)
	})
	store := newTestStorage(t, storage.Config{Endpoint: srv.URL})

	if err := store.EnsureCORS(context.Background(), "https://videos.example.com"); err == nil {
		t.Error("want an error from a provider without the CORS API")
	}
	if len(*puts) != 0 {
		t.Errorf("sent a CORS configuration anyway: %v", *puts)
	}
}

// Garage answers a bucket with no CORS rules with a bare 404 NotFound rather
// than S3's NoSuchCORSConfiguration.
func TestEnsureCORS_SetsRulesOnGaragesNotFound(t *testing.T) {
	srv, puts := fakeS3(t, func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusNotFound)
	})
	store := newTestStorage(t, storage.Config{Endpoint: srv.URL})

	if err := store.EnsureCORS(context.Background(), "http://localhost:38080"); err != nil {
		t.Fatalf("EnsureCORS: %v", err)
	}
	if len(*puts) != 1 {
		t.Fatalf("want one CORS configuration sent, got %d", len(*puts))
	}
}

func TestImmutableUploadSignsRequiredConditionAndCannotOverwrite(t *testing.T) {
	var mu sync.Mutex
	objects := map[string]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		signed := strings.Split(r.URL.Query().Get("X-Amz-SignedHeaders"), ";")
		hasCondition := false
		for _, name := range signed {
			hasCondition = hasCondition || name == "if-none-match"
		}
		if !hasCondition || r.Header.Get("If-None-Match") != "*" || r.Header.Get("Cache-Control") != "private, no-store" {
			w.WriteHeader(403)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(400)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if _, exists := objects[r.URL.Path]; exists {
			w.WriteHeader(412)
			return
		}
		objects[r.URL.Path] = string(body)
		w.WriteHeader(200)
	}))
	defer server.Close()
	store := newTestStorage(t, storage.Config{Endpoint: server.URL})
	signed, err := store.GenerateImmutableUploadURL(context.Background(), "synthetic.mp4", "video/mp4", 4, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(signed)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(parsed.Query().Get("X-Amz-SignedHeaders"), "cache-control") || !strings.Contains(parsed.Query().Get("X-Amz-SignedHeaders"), "if-none-match") {
		t.Fatal("write-once condition not signed")
	}
	for _, tc := range []struct {
		condition, body string
		status          int
	}{{"", "test", 403}, {"*", "test", 200}, {"*", "evil", 412}} {
		req, _ := http.NewRequest("PUT", signed, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "video/mp4")
		if tc.condition != "" {
			req.Header.Set("If-None-Match", tc.condition)
			req.Header.Set("Cache-Control", "private, no-store")
		}
		response, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != tc.status {
			t.Fatalf("status %d want %d", response.StatusCode, tc.status)
		}
	}
	mu.Lock()
	body := objects[parsed.Path]
	mu.Unlock()
	if body != "test" {
		t.Fatal("object overwritten")
	}
	ordinary, err := store.GenerateUploadURL(context.Background(), "ordinary.mp4", "video/mp4", 4, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	legacy, _ := url.Parse(ordinary)
	if strings.Contains(legacy.Query().Get("X-Amz-SignedHeaders"), "if-none-match") {
		t.Fatal("ordinary upload behavior changed")
	}
}

func TestHeadObjectDistinguishesMissingFromDenied(t *testing.T) {
	for _, status := range []int{404, 403} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
			defer server.Close()
			store := newTestStorage(t, storage.Config{Endpoint: server.URL})
			_, _, err := store.HeadObject(context.Background(), "synthetic.mp4")
			if err == nil {
				t.Fatal("missing expected HEAD error")
			}
			if errors.Is(err, storage.ErrObjectNotFound) != (status == 404) {
				t.Fatalf("HEAD status %d classified incorrectly: %v", status, err)
			}
		})
	}
}
