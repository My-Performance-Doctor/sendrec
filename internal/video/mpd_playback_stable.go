package video

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/sendrec/sendrec/internal/httputil"
	"github.com/sendrec/sendrec/internal/ratelimit"
)

// mpdStablePlaybackPath is where a playback token is presented, on BASE_URL.
const mpdStablePlaybackPath = "/api/mpd/playback/"

// mpdStableNoVideo is logged in place of a video ID when no token row was found.
const mpdStableNoVideo = "none"

// The stable route's answers. A refusal never says why.
const (
	mpdStableNotFound    = `{"error":"not found"}`
	mpdStableLimited     = `{"error":"too many requests"}`
	mpdStableUnavailable = `{"error":"playback unavailable"}`
)

// MPDKeyLimiter is the part of ratelimit.Limiter the stable route uses.
type MPDKeyLimiter interface {
	Allow(key string) bool
	Exhausted(key string) bool
}

// mpdPlaybackTokenLife is twice the recording's length plus five minutes, so a
// viewer can pause, between 15 minutes and an hour. An unknown length (0) gets
// 15 minutes.
func mpdPlaybackTokenLife(durationSeconds int) time.Duration {
	return time.Duration(min(max(2*durationSeconds+300, 900), 3600)) * time.Second
}

// validPlaybackToken accepts only randomProof's form: 64 lowercase hex characters.
func validPlaybackToken(token string) bool {
	if len(token) != 64 {
		return false
	}
	for i := 0; i < len(token); i++ {
		if !isLowerHexDigit(token[i]) {
			return false
		}
	}
	return true
}

func isLowerHexDigit(c byte) bool { return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' }

// mpdStableHeaders runs first, so every answer from the stable route, a 429
// included, keeps the URL out of caches and out of Referer headers.
func mpdStableHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// StablePlayback serves GET and HEAD on /api/mpd/playback/{playbackToken}, with
// no credential but the token. Each request that passes every check answers 302
// to a newly signed five-minute link to the token's recording video. tokens is
// keyed on the token's digest, misses on the client address.
func (a *MPDAdapter) StablePlayback(tokens, misses MPDKeyLimiter) http.Handler {
	return mpdStableHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.stablePlayback(w, r, tokens, misses)
	}))
}

func (a *MPDAdapter) stablePlayback(w http.ResponseWriter, r *http.Request, tokens, misses MPDKeyLimiter) {
	video := mpdStableNoVideo
	// The token, the signed link and the reason for a refusal stay out of the
	// answer; the log line names the video, the outcome and the status.
	respond := func(status int, outcome string) {
		slog.Info("mpd stable playback", "video_id", video, "status", status, "outcome", outcome)
		body := ""
		switch status {
		case http.StatusNotFound:
			body = mpdStableNotFound
		case http.StatusTooManyRequests:
			w.Header().Set("Retry-After", "1")
			body = mpdStableLimited
		case http.StatusServiceUnavailable:
			body = mpdStableUnavailable
		}
		if body != "" {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
	spend := func(l MPDKeyLimiter, key string) bool { return !ratelimit.Enabled || l.Allow(key) }

	// The order: service switch; address limit; token form; token limit; lookup;
	// a miss, a failed lookup or a refused gate spends the address's bucket;
	// only then does a live, playable token spend its own; sign. A token's
	// bucket is read before the lookup but created only once the token has been
	// found live and playable, so guesses allocate nothing, and a gate refusal
	// looks like an unknown token to the limits as well as in the answer.
	if !a.cfg.Enabled {
		respond(http.StatusNotFound, "service off")
		return
	}
	address := httputil.ClientIP(r)
	if ratelimit.Enabled && misses.Exhausted(address) {
		respond(http.StatusTooManyRequests, "address limited")
		return
	}
	token := chi.URLParam(r, "playbackToken")
	if !validPlaybackToken(token) {
		spend(misses, address)
		respond(http.StatusNotFound, "malformed token")
		return
	}
	digest := tokenDigest(token)
	if ratelimit.Enabled && tokens.Exhausted(digest) {
		respond(http.StatusTooManyRequests, "token limited")
		return
	}
	var p mpdPlayable
	var tokenVideo string
	var tokenVersion int
	err := a.h.db.QueryRow(r.Context(), `SELECT t.video_id,t.media_version,`+mpdPlayableColumns+`
 FROM mpd_playback_tokens t JOIN mpd_video_state s ON s.video_id=t.video_id JOIN videos v ON v.id=s.video_id
 WHERE t.token_hash=$1 AND t.expires_at>now() AND t.tenant_id=$2 AND t.workspace_id=$3 AND `+mpdPlayableScope,
		digest, a.cfg.TenantID, a.cfg.WorkspaceID).Scan(append([]any{&tokenVideo, &tokenVersion}, p.dest()...)...)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// Unknown, expired, or no longer in the configured scope.
		spend(misses, address)
		respond(http.StatusNotFound, "no live token")
		return
	case err != nil:
		// Spent too, so a flood during a database fault stays bounded.
		spend(misses, address)
		respond(http.StatusServiceUnavailable, "lookup failed")
		return
	}
	video = tokenVideo
	if status, reason := p.refusal(tokenVersion, time.Now()); status != 0 {
		spend(misses, address)
		respond(http.StatusNotFound, reason)
		return
	}
	// One viewer scrubbing cannot starve the others.
	if !spend(tokens, digest) {
		respond(http.StatusTooManyRequests, "token limited")
		return
	}
	link, err := a.h.storage.GenerateDownloadURLNoStore(knownMPDObject(r.Context(), p.file, true), p.file, mpdPlaybackExpiry)
	if err != nil {
		respond(http.StatusServiceUnavailable, "signing failed")
		return
	}
	w.Header().Set("Location", link)
	respond(http.StatusFound, "redirected")
}
