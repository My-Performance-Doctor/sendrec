package server

import (
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/sendrec/sendrec/internal/httputil"
	"github.com/sendrec/sendrec/internal/sharelink"
)

type statusRecorder struct {
	http.ResponseWriter
	statusCode int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.statusCode = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

func slogMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/health" {
			next.ServeHTTP(w, r)
			return
		}

		recorder := &statusRecorder{ResponseWriter: w, statusCode: http.StatusOK}
		start := time.Now()
		var fingerprint *string
		if strings.HasPrefix(r.URL.Path, "/api/watch/") && strings.HasSuffix(r.URL.Path, "/renew") {
			ctx, value := httputil.CapturePathFingerprint(r.Context())
			r, fingerprint = r.WithContext(ctx), value
		}

		next.ServeHTTP(recorder, r)

		fields := []slog.Attr{
			slog.String("method", r.Method),
			slog.String("path", loggedPath(r.URL.Path)),
			slog.Int("status", recorder.statusCode),
			slog.Int64("duration_ms", time.Since(start).Milliseconds()),
			slog.String("remote_addr", r.RemoteAddr),
		}
		if recorder.statusCode == http.StatusOK && fingerprint != nil && *fingerprint != "" {
			fields = append(fields, slog.String("path_fingerprint", *fingerprint))
		}
		slog.LogAttrs(r.Context(), slog.LevelInfo, "http request", fields...)
	})
}

var shortWatchPath = regexp.MustCompile(`^/` + sharelink.TokenPattern + `(?:/|$)`)

var canonicalUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func loggedPath(path string) string {
	for _, prefix := range []string{"/api/watch/playlist/", "/watch/playlist/", "/embed/playlist/", "/watch/", "/embed/", "/api/watch/"} {
		if rest, ok := strings.CutPrefix(path, prefix); ok && rest != "" {
			_, action, _ := strings.Cut(rest, "/")
			switch action {
			case "renew", "verify", "identify", "download", "thumbnail", "comments", "cta-click", "milestone", "segments",
				"playback-session", "playback-start", "playback-progress":
				return prefix + "{redacted}/" + action
			default:
				return prefix + "{redacted}"
			}
		}
	}
	// A stable playback URL's token is its only credential.
	if rest, ok := strings.CutPrefix(path, "/api/mpd/playback/"); ok && rest != "" {
		return "/api/mpd/playback/{redacted}"
	}
	// The service routes' ID is logged only in its canonical form: anything else
	// could be whatever the caller sent, a share token included.
	if rest, ok := strings.CutPrefix(path, "/api/integrations/mpd/videos/"); ok && path != mpdPostersPath {
		id, action, _ := strings.Cut(rest, "/")
		if canonicalUUID.MatchString(id) {
			return path
		}
		switch action {
		case "transcript", "password", "publication", "patient-summary", "retry", "playback", "result-assets", "result-playback":
			return "/api/integrations/mpd/videos/{invalid}/" + action
		default:
			return "/api/integrations/mpd/videos/{invalid}"
		}
	}
	if strings.HasPrefix(path, "/api/videos/") && strings.HasSuffix(path, "/oembed") {
		return "/api/videos/{redacted}/oembed"
	}
	if shortWatchPath.MatchString(path) {
		return "/{redacted}"
	}
	return path
}
