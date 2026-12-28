package server_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pgx "github.com/jackc/pgx/v5"
	"github.com/pashagolub/pgxmock/v5"
	"github.com/sendrec/sendrec/internal/server"
	"github.com/sendrec/sendrec/internal/video"
)

const (
	stableTenant    = "33333333-3333-4333-8333-333333333333"
	stableWorkspace = "55555555-5555-4555-8555-555555555555"
	stableVideo     = "11111111-1111-4111-8111-111111111111"
)

// stableServer is a server with the service switched on and refills too slow to
// add a token during a test.
func stableServer(t *testing.T) (*server.Server, pgxmock.PgxPoolIface) {
	t.Helper()
	return stableServerWith(t, nil)
}

// stableServerWith also serves web files, as the deployed binary does.
func stableServerWith(t *testing.T, web fs.FS) (*server.Server, pgxmock.PgxPoolIface) {
	t.Helper()
	t.Cleanup(server.SetMPDStableRefill(1e-9))
	db, err := pgxmock.NewPool()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return server.New(server.Config{DB: db, Storage: &mockStorage{}, JWTSecret: "synthetic", BaseURL: "https://sendrec.example.test", WebFS: web,
		MPDService: video.MPDServiceConfig{Enabled: true, TenantID: stableTenant, WorkspaceID: stableWorkspace, TokenHashes: []string{strings.Repeat("0", 64)}}}), db
}

func stableToken(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	return hex.EncodeToString(sum[:])
}

func stableDigest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// expectStableLookup expects one token lookup and answers it with a playable
// recording, no row, or a failure.
func expectStableLookup(db pgxmock.PgxPoolIface, token string, answer error) {
	q := db.ExpectQuery("FROM mpd_playback_tokens t").WithArgs(stableDigest(token), stableTenant, stableWorkspace)
	if answer != nil {
		q.WillReturnError(answer)
		return
	}
	q.WillReturnRows(pgxmock.NewRows([]string{"video_id", "token_version", "media_version", "deleted_at", "ready", "mp4", "published",
		"protected", "email_gate", "share_expires_at", "access_mode", "current_legacy", "file_key", "thumbnail", "transcript", "duration"}).
		AddRow(stableVideo, 1, 1, nil, true, true, true, true, false, nil, "password_required", false, "synthetic.mp4", nil, nil, 42))
}

func stableSend(srv *server.Server, method, address, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/api/mpd/playback/"+token, nil)
	r.RemoteAddr = address
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	return w
}

func assertNoStoreNoReferrer(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("%d headers %v", w.Code, w.Header())
	}
}

// Every answer the route gives, through the server's own router, carries
// no-store and no-referrer; HEAD answers as GET does.
func TestMPDStableRouteAnswers(t *testing.T) {
	srv, db := stableServer(t)
	const address = "198.51.100.30:1234"
	live, unknown, failing := stableToken("live"), stableToken("unknown"), stableToken("failing")
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		expectStableLookup(db, live, nil)
		w := stableSend(srv, method, address, live)
		assertNoStoreNoReferrer(t, w)
		if w.Code != 302 || w.Header().Get("Location") != "https://example.com/download" || w.Body.Len() != 0 {
			t.Fatalf("%s live: %d %q %v", method, w.Code, w.Body.String(), w.Header())
		}
		expectStableLookup(db, unknown, pgx.ErrNoRows)
		w = stableSend(srv, method, address, unknown)
		assertNoStoreNoReferrer(t, w)
		if w.Code != 404 || w.Body.String() != `{"error":"not found"}` {
			t.Fatalf("%s unknown: %d %q", method, w.Code, w.Body.String())
		}
		expectStableLookup(db, failing, errors.New("synthetic connection failure"))
		w = stableSend(srv, method, address, failing)
		assertNoStoreNoReferrer(t, w)
		if w.Code != 503 || w.Header().Get("Location") != "" {
			t.Fatalf("%s failing: %d %v", method, w.Code, w.Header())
		}
	}
	// The unknown and failing tokens spent four from the address's miss bucket of
	// 40; malformed tokens spend the rest, then the address is refused before
	// any lookup.
	for i := 0; i < 36; i++ {
		if w := stableSend(srv, http.MethodGet, address, "malformed"); w.Code != 404 {
			t.Fatalf("malformed %d: %d", i, w.Code)
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		w := stableSend(srv, method, address, live)
		assertNoStoreNoReferrer(t, w)
		if w.Code != 429 || w.Header().Get("Retry-After") != "1" || w.Body.String() != `{"error":"too many requests"}` {
			t.Fatalf("%s limited: %d %q %v", method, w.Code, w.Body.String(), w.Header())
		}
	}
	if err := db.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// One token's spent bucket refuses that token before any lookup, while another
// token from the same address is still redirected.
func TestMPDStableRouteLimitsEachToken(t *testing.T) {
	srv, db := stableServer(t)
	const address = "198.51.100.31:1234"
	scrubbed, other := stableToken("scrubbed"), stableToken("other")
	for i := 0; i < 40; i++ {
		expectStableLookup(db, scrubbed, nil)
		if w := stableSend(srv, http.MethodGet, address, scrubbed); w.Code != 302 {
			t.Fatalf("request %d: %d", i+1, w.Code)
		}
	}
	// The spent token is refused before its lookup.
	w := stableSend(srv, http.MethodGet, address, scrubbed)
	assertNoStoreNoReferrer(t, w)
	if w.Code != 429 || w.Header().Get("Retry-After") != "1" || w.Body.String() != `{"error":"too many requests"}` || w.Header().Get("Location") != "" {
		t.Fatalf("request 41: %d %q %v", w.Code, w.Body.String(), w.Header())
	}
	expectStableLookup(db, other, nil)
	if w := stableSend(srv, http.MethodGet, address, other); w.Code != 302 {
		t.Fatalf("another token: %d", w.Code)
	}
	if err := db.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// The raw token is in neither the access log line nor the handler's line, for a
// live, an unknown and a malformed token.
func TestMPDStableRouteKeepsTheTokenOutOfTheLogs(t *testing.T) {
	srv, db := stableServer(t)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	live, unknown := stableToken("logged-live"), stableToken("logged-unknown")
	malformed := strings.ToUpper(stableToken("logged-malformed"))
	expectStableLookup(db, live, nil)
	expectStableLookup(db, unknown, pgx.ErrNoRows)
	for _, c := range []struct{ token, video string }{{live, stableVideo}, {unknown, "none"}, {malformed, "none"}} {
		logs.Reset()
		stableSend(srv, http.MethodGet, "198.51.100.32:1234", c.token)
		lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
		if len(lines) != 2 || !strings.Contains(logs.String(), "msg=\"http request\"") || !strings.Contains(logs.String(), "msg=\"mpd stable playback\"") {
			t.Fatalf("want the access line and the handler line: %s", logs.String())
		}
		for _, line := range lines {
			if strings.Contains(line, c.token) || strings.Contains(strings.ToLower(line), strings.ToLower(c.token)) || strings.Contains(line, "example.com/download") {
				t.Fatalf("logged the token or the link: %s", line)
			}
		}
		if !strings.Contains(logs.String(), "path=/api/mpd/playback/{redacted}") || !strings.Contains(logs.String(), "video_id="+c.video+" ") {
			t.Fatalf("log: %s", logs.String())
		}
	}
	if err := db.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// A share-token-shaped ID on a service route reaches neither the access log nor
// the handler's line.
func TestMPDServiceRouteLogsNoInvalidID(t *testing.T) {
	db, err := pgxmock.NewPool()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	credential := strings.Repeat("s", 32)
	sum := sha256.Sum256([]byte(credential))
	srv := server.New(server.Config{DB: db, Storage: &mockStorage{}, JWTSecret: "synthetic", BaseURL: "https://sendrec.example.test",
		MPDService: video.MPDServiceConfig{Enabled: true, TokenHashes: []string{hex.EncodeToString(sum[:])}}})
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	const share = "Xk3_9aBcDeFgHiJkLmNo-q"
	r := httptest.NewRequest(http.MethodPost, "/api/integrations/mpd/videos/"+share+"/playback", strings.NewReader(`{"mediaVersion":1}`))
	r.Header.Set("Authorization", "Bearer "+credential)
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	if w.Code != 404 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if strings.Contains(logs.String(), share) || !strings.Contains(logs.String(), "path=/api/integrations/mpd/videos/{invalid}/playback") {
		t.Fatalf("log: %s", logs.String())
	}
	if err := db.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// Shapes outside the route are the router's to answer: they make no lookup,
// get the router's 404 or 405 rather than the route's own 404, and are logged
// redacted. With web files, as deployed, see the case below.
func TestMPDStableRouteLeavesOtherShapesToTheRouter(t *testing.T) {
	srv, db := stableServer(t)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	token := stableToken("shape")
	for _, c := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/api/mpd/playback/", 404},
		{http.MethodGet, "/api/mpd/playback/" + token + "/", 404},
		{http.MethodGet, "/api/mpd/playback/" + token + "/x", 404},
		{http.MethodPost, "/api/mpd/playback/" + token, 405},
		{http.MethodPut, "/api/mpd/playback/" + token, 405},
		{http.MethodDelete, "/api/mpd/playback/" + token, 405},
	} {
		w := stableSend(srv, c.method, "198.51.100.33:1234", strings.TrimPrefix(c.path, "/api/mpd/playback/"))
		if w.Code != c.status || w.Body.String() == `{"error":"not found"}` || w.Header().Get("Location") != "" {
			t.Errorf("%s %s: %d %q", c.method, c.path, w.Code, w.Body.String())
		}
	}
	if strings.Contains(logs.String(), token) || strings.Contains(logs.String(), "mpd stable playback") {
		t.Fatalf("log: %s", logs.String())
	}
	if err := db.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// With web files configured, as in the deployed binary, GET and HEAD on those
// shapes get the web app's shell from the router's fallback. Still no lookup, no
// handler line and no token in the log; the access line records the path the
// fallback served.
func TestMPDStableRouteLeavesOtherShapesToTheWebApp(t *testing.T) {
	srv, db := stableServerWith(t, testWebFS())
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	token := stableToken("web-shape")
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		for _, rest := range []string{"", token + "/", token + "/x"} {
			logs.Reset()
			w := stableSend(srv, method, "198.51.100.34:1234", rest)
			if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || w.Header().Get("Location") != "" ||
				method == http.MethodGet && !strings.Contains(w.Body.String(), "<html>app</html>") {
				t.Errorf("%s %q: %d %q %v", method, rest, w.Code, w.Body.String(), w.Header())
			}
			if strings.Contains(logs.String(), token) || strings.Contains(logs.String(), "mpd stable playback") ||
				!strings.Contains(logs.String(), "path=/ ") {
				t.Errorf("%s %q log: %s", method, rest, logs.String())
			}
		}
	}
	if err := db.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestMPDResultRouteRedactsEvenUnknownCredentials(t *testing.T) {
	srv, db := stableServer(t)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	proof := stableToken("unknown result")
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		db.ExpectQuery("FROM mpd_result_tokens").WithArgs(stableDigest(proof), stableTenant, stableWorkspace).WillReturnError(pgx.ErrNoRows)
		w := stableSend(srv, method, "198.51.100.38:1234", "result/"+proof)
		if w.Code != 404 || w.Header().Get("Cache-Control") != "private, no-store" || w.Body.Len() != 0 {
			t.Fatalf("unexpected delivery status %d", w.Code)
		}
	}
	if strings.Contains(logs.String(), proof) || !strings.Contains(logs.String(), "path=/api/mpd/playback/{redacted}") {
		t.Fatal("unredacted result path")
	}
	if err := db.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
