package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/sendrec/sendrec/internal/httputil"
)

func TestSlogMiddleware_LogsRequest(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	previous := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(previous) })

	r := chi.NewRouter()
	r.Use(slogMiddleware)
	r.Get("/test", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	output := buf.String()
	if output == "" {
		t.Fatal("expected log output, got empty string")
	}

	expectedFields := []string{
		"method=GET",
		"path=/test",
		"status=200",
		"remote_addr=",
		"duration_ms=",
	}
	for _, field := range expectedFields {
		if !bytes.Contains([]byte(output), []byte(field)) {
			t.Errorf("expected log to contain %q, got: %s", field, output)
		}
	}
}

func TestSlogMiddleware_SkipsHealthCheck(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	previous := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(previous) })

	r := chi.NewRouter()
	r.Use(slogMiddleware)
	r.Get("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", rec.Code)
	}

	output := buf.String()
	if output != "" {
		t.Errorf("expected no log output for /api/health, got: %s", output)
	}
}

func TestSlogMiddleware_LogsNon200Status(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	previous := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(previous) })

	r := chi.NewRouter()
	r.Use(slogMiddleware)
	r.Get("/missing", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})

	req := httptest.NewRequest(http.MethodGet, "/missing", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	output := buf.String()
	if output == "" {
		t.Fatal("expected log output, got empty string")
	}

	if !bytes.Contains([]byte(output), []byte("status=404")) {
		t.Errorf("expected log to contain status=404, got: %s", output)
	}
}

func TestLoggedPathRedactsPublicShareTokens(t *testing.T) {
	for _, c := range []struct{ path, want string }{
		{"/abcdefghijklmnop", "/{redacted}"},
		{"/ABCDEFGHIJKLMNOPqrstuv/", "/{redacted}"},
		{"/abcdefghijklmnop/missing", "/{redacted}"},
		{"/watch/synthetic-token", "/watch/{redacted}"},
		{"/embed/synthetic-token", "/embed/{redacted}"},
		{"/api/watch/synthetic-token/renew", "/api/watch/{redacted}/renew"},
		{"/api/watch/synthetic-token/verify", "/api/watch/{redacted}/verify"},
		{"/api/watch/synthetic-token/unknown", "/api/watch/{redacted}"},
		{"/watch/playlist/synthetic-token", "/watch/playlist/{redacted}"},
		{"/api/videos/synthetic-token/oembed", "/api/videos/{redacted}/oembed"},
		{"/api/ready", "/api/ready"},
		{"/api/mpd/playback/" + strings.Repeat("ab", 32), "/api/mpd/playback/{redacted}"},
		{"/api/mpd/playback/anything/else", "/api/mpd/playback/{redacted}"},
		{"/api/mpd/playback/", "/api/mpd/playback/"},
		{mpdPostersPath, mpdPostersPath},
		{"/api/integrations/mpd/videos/11111111-1111-4111-8111-11111111111A/playback", "/api/integrations/mpd/videos/11111111-1111-4111-8111-11111111111A/playback"},
		{"/api/integrations/mpd/videos/11111111-1111-4111-8111-111111111111", "/api/integrations/mpd/videos/11111111-1111-4111-8111-111111111111"},
		{"/api/integrations/mpd/videos/synthetic-token/playback", "/api/integrations/mpd/videos/{invalid}/playback"},
		{"/api/integrations/mpd/videos/synthetic-token/patient-summary", "/api/integrations/mpd/videos/{invalid}/patient-summary"},
		{"/api/integrations/mpd/videos/synthetic-token/synthetic-other", "/api/integrations/mpd/videos/{invalid}"},
		{"/api/integrations/mpd/videos/synthetic-token", "/api/integrations/mpd/videos/{invalid}"},
		{"/api/integrations/mpd/videos/11111111111141118111111111111111", "/api/integrations/mpd/videos/{invalid}"},
	} {
		if got := loggedPath(c.path); got != c.want {
			t.Errorf("loggedPath(%q) = %q, want %q", c.path, got, c.want)
		}
	}
}

func TestServingLogFingerprintsOnlyAdmittedLegacyRenewals(t *testing.T) {
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	first, second := "QeT8A7UjRmu7A7GPlOxwgg", "Gg7fJuRDSFmyg-s0WOoZzQ"
	ordinary := "abcdefghijklmnop"
	older := "ABCDEFGHIJKLMNOPqrstuv"
	router := chi.NewRouter()
	router.Use(slogMiddleware)
	router.Get("/api/watch/{token}/renew", func(w http.ResponseWriter, r *http.Request) {
		token := chi.URLParam(r, "token")
		if token == first || token == second {
			httputil.RecordLegacyRenewal(r.Context(), token)
		}
		if r.URL.Query().Has("signer_failed") {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(200)
	})

	var fingerprints []string
	for _, target := range []string{
		"/api/watch/" + first + "/renew", "/api/watch/" + first + "/renew?unused=" + first,
		"/api/watch/" + second + "/renew", "/api/watch/" + ordinary + "/renew",
		"/api/watch/" + older + "/renew", "/watch/" + first, "/api/watch/" + first + "/verify",
		"/api/watch/" + first + "/renew?signer_failed=1",
	} {
		buf.Reset()
		router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", target, nil))
		var entry struct {
			Path        string `json:"path"`
			Fingerprint string `json:"path_fingerprint"`
		}
		if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(entry.Path, "{redacted}") {
			t.Fatal("the serving log did not keep path redaction")
		}
		for _, token := range []string{first, second, ordinary, older} {
			if bytes.Contains(buf.Bytes(), []byte(token)) {
				t.Fatal("the serving log contains the raw token")
			}
		}
		fingerprints = append(fingerprints, entry.Fingerprint)
	}
	want := sha256.Sum256([]byte(first))
	if fingerprints[0] != hex.EncodeToString(want[:16]) || fingerprints[1] != fingerprints[0] ||
		fingerprints[2] == "" || fingerprints[2] == fingerprints[0] {
		t.Fatalf("unexpected legacy fingerprints %v", fingerprints[:3])
	}
	for _, value := range fingerprints[3:] {
		if value != "" {
			t.Fatal("a non-legacy renewal or non-renewal path logged a fingerprint")
		}
	}
}
