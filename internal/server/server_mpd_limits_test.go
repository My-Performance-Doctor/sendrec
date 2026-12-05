package server_test

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/pashagolub/pgxmock/v5"
	"github.com/sendrec/sendrec/internal/server"
	"github.com/sendrec/sendrec/internal/video"
)

func TestMPDBrandFontSupportsHead(t *testing.T) {
	srv, _ := newServerWithDB(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tt-neoris-demibold.ttf"), []byte("synthetic font"), 0o600); err != nil {
		t.Fatal(err)
	}
	video.SetBrandFontDir(dir)
	t.Cleanup(func() { video.SetBrandFontDir("") })
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		if w := executeRequest(srv, method, "/fonts/brand/tt-neoris-demibold.ttf"); w.Code != 200 {
			t.Fatalf("%s font: %d", method, w.Code)
		}
	}
	video.SetBrandFontDir("")
	if w := executeRequest(srv, http.MethodHead, "/fonts/brand/tt-neoris-demibold.ttf"); w.Code != 404 {
		t.Fatalf("HEAD missing font: %d", w.Code)
	}
}

func TestMPDAnonymousRoutesShareWatchRateLimit(t *testing.T) {
	for _, route := range []struct {
		method, path, query string
		status              int
	}{
		{"GET", "/api/watch/synthetic/renew", "SELECT file_key,share_password", 404},
		{"POST", "/api/watch/synthetic/playback-session", "SELECT share_password,share_expires_at", 404},
		{"POST", "/api/watch/synthetic/playback-start", "SELECT share_password,share_expires_at", 404},
		{"POST", "/api/watch/synthetic/playback-progress", "SELECT share_password,share_expires_at", 404},
		{"POST", "/api/mpd/preview/redeem", "", 403},
		{"POST", "/api/mpd/preview/media", "", 403},
		{"POST", "/api/mpd/preview/session", "", 403},
		{"POST", "/api/mpd/preview/playback-start", "", 403},
	} {
		t.Run(route.path, func(t *testing.T) {
			srv, mock := newServerWithDB(t)
			// Exhaust the shared bucket through existing watch traffic. This also
			// proves the new endpoint cannot bypass it by switching route names.
			for i := 0; i < 19; i++ {
				mock.ExpectQuery("SELECT v.id, v.title, v.duration, v.file_key").WithArgs("synthetic").WillReturnError(pgx.ErrNoRows)
				if w := executeRequest(srv, http.MethodGet, "/api/watch/synthetic"); w.Code != 404 {
					t.Fatalf("watch %d", w.Code)
				}
			}
			if route.query != "" {
				mock.ExpectQuery(route.query).WithArgs("synthetic").WillReturnError(pgx.ErrNoRows)
			}
			if w := executeRequest(srv, route.method, route.path); w.Code != route.status {
				t.Fatalf("allowed request %d %s", w.Code, w.Body.String())
			}
			if w := executeRequest(srv, route.method, route.path); w.Code != 429 || w.Header().Get("Retry-After") == "" {
				t.Fatalf("limited request %d %s", w.Code, w.Body.String())
			}
			// A different client remains able to reach the route.
			if route.query != "" {
				mock.ExpectQuery(route.query).WithArgs("synthetic").WillReturnError(pgx.ErrNoRows)
			}
			req := httptest.NewRequest(route.method, route.path, nil)
			req.RemoteAddr = "198.51.100.27:1234"
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, req)
			if w.Code != route.status {
				t.Fatalf("independent client %d", w.Code)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestMPDPreviewRejectsOversizedRedeemBeforeDatabase(t *testing.T) {
	srv, mock := newServerWithDB(t)
	// A syntactically valid normal body reaches the handoff lookup.
	mock.ExpectQuery("FROM mpd_preview_handoffs").WithArgs(pgxmock.AnyArg(), "synthetic", "https://localhost:8080").WillReturnRows(pgxmock.NewRows([]string{"video_id", "media_version", "session_id"}))
	request := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/mpd/preview/redeem", strings.NewReader(body))
		req.Header.Set("Origin", "https://localhost:8080")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		return w
	}
	if w := request(`{"handoff":"synthetic","nonce":"synthetic","parentOrigin":"https://localhost:8080"}`); w.Code != 410 || !strings.Contains(w.Body.String(), "preview closed") {
		t.Fatalf("normal body %d %s", w.Code, w.Body.String())
	}
	if w := request(`{"handoff":"` + strings.Repeat("x", 4096) + `"}`); w.Code != 400 || !strings.Contains(w.Body.String(), "invalid preview") {
		t.Fatalf("oversized body %d %s", w.Code, w.Body.String())
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// The playback route shares the /api/videos limit: 2 requests a second, bursts of 10, per client.
func TestMPDPlaybackRouteIsRateLimited(t *testing.T) {
	token := strings.Repeat("s", 32)
	sum := sha256.Sum256([]byte(token))
	db, err := pgxmock.NewPool()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	srv := server.New(server.Config{DB: db, Storage: &mockStorage{}, JWTSecret: "synthetic", BaseURL: "https://sendrec.example.test",
		MPDService: video.MPDServiceConfig{Enabled: true, TokenHashes: []string{hex.EncodeToString(sum[:])}}})
	post := func() *httptest.ResponseRecorder {
		// An empty body is refused before any lookup, so only the limiter is exercised.
		r := httptest.NewRequest(http.MethodPost, "/api/integrations/mpd/videos/11111111-1111-4111-8111-111111111111/playback", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w
	}
	for i := 0; i < 10; i++ {
		if w := post(); w.Code != 400 {
			t.Fatalf("request %d: %d %s", i, w.Code, w.Body.String())
		}
	}
	if w := post(); w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("limited request %d %s", w.Code, w.Body.String())
	}
	if err := db.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
