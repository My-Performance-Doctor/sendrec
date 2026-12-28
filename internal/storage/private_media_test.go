package storage_test

import (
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

// Model a store which honors response overrides on full reads only. A seek needs object metadata.
func TestPrivateDerivativeAndAttachmentCache(t *testing.T) {
	var mu sync.Mutex
	var cache string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == "PUT" {
			cache = r.Header.Get("Cache-Control")
			w.WriteHeader(200)
			return
		}
		policy := cache
		if r.Header.Get("Range") == "" {
			policy = r.URL.Query().Get("response-cache-control")
		}
		w.Header().Set("Cache-Control", policy)
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader("0123456789"))
	}))
	defer server.Close()
	store := newTestStorage(t, storage.Config{Endpoint: server.URL})
	path := t.TempDir() + "/fixture"
	if err := os.WriteFile(path, []byte("0123456789"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.UploadFile(storage.WithPrivateCache(t.Context()), "fixture", path, "video/mp4"); err != nil {
		t.Fatal(err)
	}
	signed, err := store.GenerateDownloadURLWithDispositionNoStore(t.Context(), "fixture", "line\nbreak.mp4", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(signed)
	if err != nil {
		t.Fatal("invalid signed URL")
	}
	disposition := parsed.Query().Get("response-content-disposition")
	if !strings.HasPrefix(disposition, "attachment;") || strings.ContainsAny(disposition, "\r\n") {
		t.Fatal("unsafe attachment")
	}
	for _, tc := range []struct {
		part, body string
		status     int
	}{{"", "0123456789", 200}, {"bytes=2-5", "2345", 206}} {
		r, _ := http.NewRequest("GET", signed, nil)
		if tc.part != "" {
			r.Header.Set("Range", tc.part)
		}
		res, err := server.Client().Do(r)
		if err != nil {
			t.Fatal("failed delivery")
		}
		data, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if err != nil || res.StatusCode != tc.status || string(data) != tc.body || res.Header.Get("Cache-Control") != "private, no-store" {
			t.Fatalf("status %d, length %d", res.StatusCode, len(data))
		}
	}
}
