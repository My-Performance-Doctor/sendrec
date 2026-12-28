package video

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/sendrec/sendrec/internal/httputil"
	"github.com/sendrec/sendrec/internal/ratelimit"
)

type resultTicket struct {
	resultDecision
	kind      string
	recording resultRecording
}

// ticket joins the current gate on every read. Only this workspace can redeem the credential.
func (a *MPDAdapter) ticket(ctx context.Context, digest string) (resultTicket, int) {
	var t resultTicket
	args := []any{&t.VideoID, &t.GrantID, &t.ApprovalID, &t.AssetID, &t.MediaVersion, &t.kind, &t.recording.revision}
	err := a.h.db.QueryRow(ctx, `SELECT t.video_id,t.grant_id,t.approval_id,t.asset_id,t.media_version,t.kind,t.revision,`+mpdPlayableColumns+`
 FROM mpd_result_tokens t JOIN mpd_video_state s ON s.video_id=t.video_id JOIN videos v ON v.id=s.video_id
 WHERE t.token_hash=$1 AND t.tenant_id=$2 AND t.workspace_id=$3 AND t.expires_at>now()
 AND t.revision=s.result_revision AND v.media_version=s.media_version AND `+mpdRecordingScope,
		digest, a.cfg.TenantID, a.cfg.WorkspaceID).Scan(append(args, t.recording.dest()...)...)
	if err != nil {
		return t, resultFailure(err)
	}
	if status, _ := t.recording.refusal(t.MediaVersion, time.Now()); status != 0 {
		return t, 404
	}
	return t, 0
}

// ResultPlayback streams the authorised selection. No shared URL or storage redirect can bypass a later decision.
func (a *MPDAdapter) ResultPlayback(tokens, misses MPDKeyLimiter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if !a.cfg.Enabled {
			w.WriteHeader(404)
			return
		}
		address := httputil.ClientIP(r)
		limited := func() { w.Header().Set("Retry-After", "1"); w.WriteHeader(429) }
		if ratelimit.Enabled && misses.Exhausted(address) {
			limited()
			return
		}
		deny := func(status int) {
			if ratelimit.Enabled {
				misses.Allow(address)
			}
			w.WriteHeader(status)
		}
		proof := chi.URLParam(r, "playbackToken")
		if !validPlaybackToken(proof) {
			deny(404)
			return
		}
		digest := tokenDigest(proof)
		if ratelimit.Enabled && tokens.Exhausted(digest) {
			limited()
			return
		}
		t, status := a.ticket(r.Context(), digest)
		if status != 0 {
			deny(status)
			return
		}
		if ratelimit.Enabled && !tokens.Allow(digest) {
			limited()
			return
		}
		a.deliver(w, r, t, digest)
	})
}

// deliver rechecks the issuer before reading storage, and the local revision after waiting on both.
func (a *MPDAdapter) deliver(w http.ResponseWriter, r *http.Request, t resultTicket, digest string) {
	ctx := r.Context()
	if status := a.cfg.ResultAuthority.check(ctx, t.resultDecision); status != 0 {
		w.WriteHeader(status)
		return
	}
	reader, ok := a.resultStore()
	if !ok {
		w.WriteHeader(503)
		return
	}
	binding, assets, status := t.recording.seal(ctx, reader, t.VideoID)
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	ref, found := assets[t.kind]
	if !found || binding.AssetID != t.AssetID {
		w.WriteHeader(404)
		return
	}

	start, end, partial, valid := resultRange(r, ref.Size)
	if !valid {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", ref.Size))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	var body io.ReadCloser
	if r.Method != http.MethodHead {
		var err error
		body, err = reader.OpenPinned(ctx, ref, start, end, partial)
		if err != nil {
			w.WriteHeader(resultFailure(err))
			return
		}
		defer func() { _ = body.Close() }()
	}
	current, status := a.ticket(ctx, digest)
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	if current.resultDecision != t.resultDecision || current.recording.revision != t.recording.revision || current.kind != t.kind {
		w.WriteHeader(404)
		return
	}

	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Type", ref.ContentType)
	w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
	if partial {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, ref.Size))
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.WriteHeader(http.StatusOK)
	}
	if body != nil {
		// A broken upstream must be observable as a truncated response. Do not append an error body.
		if _, err := io.CopyN(&activeTransfer{writer: w, controller: http.NewResponseController(w)}, body, end-start+1); err != nil {
			panic(http.ErrAbortHandler)
		}
	}
}

// activeTransfer keeps the server's two-minute write limit for a stalled viewer.
// Reset it as the player makes progress, so a long response can finish.
type activeTransfer struct {
	writer     io.Writer
	controller *http.ResponseController
	next       time.Time
}

func (t *activeTransfer) Write(p []byte) (int, error) {
	now := time.Now()
	if !now.Before(t.next) {
		if err := t.controller.SetWriteDeadline(now.Add(2 * time.Minute)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return 0, err
		}
		t.next = now.Add(30 * time.Second)
	}
	return t.writer.Write(p)
}

// resultRange supports one inclusive byte range. HEAD describes the whole representation.
func resultRange(r *http.Request, size int64) (start, end int64, partial, valid bool) {
	ranges := r.Header.Values("Range")
	if r.Method == http.MethodHead || len(ranges) == 0 || r.Header.Get("If-Range") != "" {
		return 0, size - 1, false, true
	}
	unit, value, ok := strings.Cut(ranges[0], "=")
	first, last, dash := strings.Cut(value, "-")
	if len(ranges) != 1 || !ok || !strings.EqualFold(unit, "bytes") || !dash {
		return
	}
	number := func(v string) (int64, bool) {
		n, err := strconv.ParseUint(v, 10, 63)
		return int64(n), err == nil
	}
	if first == "" {
		suffix, ok := number(last)
		if !ok || suffix == 0 {
			return
		}
		return max(0, size-suffix), size - 1, true, true
	}
	start, ok = number(first)
	if !ok || start >= size {
		return
	}
	end = size - 1
	if last != "" {
		end, ok = number(last)
		if !ok || end < start {
			return
		}
	}
	return start, min(end, size-1), true, true
}
