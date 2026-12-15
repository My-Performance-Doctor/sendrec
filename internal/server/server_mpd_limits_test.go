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

// The playback and poster routes share a bucket of 40, counted only after
// authentication. Both refills are set too slow to add a token during the test,
// so the 41st playback request and the 11th video request are refused however
// long the test takes.
func TestMPDPlaybackRouteHasItsOwnRateLimit(t *testing.T) {
	defer server.SetMPDPlaybackRefill(1e-9)()
	defer server.SetVideoRefill(1e-9)()
	token := strings.Repeat("s", 32)
	sum := sha256.Sum256([]byte(token))
	db, err := pgxmock.NewPool()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	srv := server.New(server.Config{DB: db, Storage: &mockStorage{}, JWTSecret: "synthetic", BaseURL: "https://sendrec.example.test",
		MPDService: video.MPDServiceConfig{Enabled: true, TokenHashes: []string{hex.EncodeToString(sum[:])}}})
	answer := func(addr, method, path, credential string) *httptest.ResponseRecorder {
		// An empty body is refused before any lookup, so only the limiter is exercised.
		r := httptest.NewRequest(method, path, nil)
		r.RemoteAddr = addr
		if credential != "" {
			r.Header.Set("Authorization", "Bearer "+credential)
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w
	}
	send := func(addr, method, path, credential string) int { return answer(addr, method, path, credential).Code }
	const playback = "/api/integrations/mpd/videos/11111111-1111-4111-8111-111111111111/playback"
	const posters = "/api/integrations/mpd/videos/posters"
	const videos = "/api/videos/11111111-1111-4111-8111-111111111111/mpd"
	exhaust := func(addr string) {
		t.Helper()
		if code := send(addr, http.MethodPost, posters, token); code != 400 {
			t.Fatalf("first poster request: %d", code)
		}
		for i := 0; i < 39; i++ {
			if code := send(addr, http.MethodPost, playback, token); code != 400 {
				t.Fatalf("playback request %d: %d", i+1, code)
			}
		}
		w := answer(addr, http.MethodPost, posters, token)
		if w.Code != 429 || w.Header().Get("Retry-After") == "" || w.Header().Get("Cache-Control") != "no-store" ||
			w.Body.String() != `{"error":"too many requests"}` {
			t.Fatalf("playback request 41: %d %q %v", w.Code, w.Body.String(), w.Header())
		}
	}

	// Unauthenticated video traffic and unauthenticated playback requests from
	// the same address leave the playback budget whole.
	const first = "198.51.100.10:1234"
	for i := 0; i < 30; i++ {
		send(first, http.MethodGet, videos, "")
	}
	if code := send(first, http.MethodGet, videos, ""); code != 429 {
		t.Fatalf("video routes not limited: %d", code)
	}
	for i := 0; i < 50; i++ {
		if code := send(first, http.MethodPost, playback, "wrong-"+token); code != 401 {
			t.Fatalf("unauthenticated playback: %d", code)
		}
	}
	for _, credential := range []string{"", "wrong-" + token} {
		if code := send(first, http.MethodPost, posters, credential); code != 401 {
			t.Fatalf("unauthenticated posters: %d", code)
		}
	}
	exhaust(first)

	// Spent playback leaves the video routes alone.
	const second = "198.51.100.20:1234"
	exhaust(second)
	if code := send(second, http.MethodGet, videos, ""); code != 401 {
		t.Fatalf("playback throttled the video routes: %d", code)
	}
	if err := db.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
