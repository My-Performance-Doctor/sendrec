package video

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/sendrec/sendrec/internal/httputil"
)

// mpdPlaybackExpiry is the same five-minute cap boundedMPDStorage puts on every
// managed object link: the poster, the captions and every stable URL redirect.
const mpdPlaybackExpiry = 5 * time.Minute

func (a *MPDAdapter) signPoster(ctx context.Context, key string) (string, error) {
	return a.h.storage.GenerateDownloadURLNoStore(knownMPDObject(ctx, key, true), key, mpdPlaybackExpiry)
}

type MPDPlaybackMedia struct {
	VideoID         string    `json:"videoId"`
	MediaVersion    int       `json:"mediaVersion"`
	ContentType     string    `json:"contentType"`
	VideoURL        string    `json:"videoUrl"`
	ExpiresAt       time.Time `json:"expiresAt"`
	DurationSeconds *int      `json:"durationSeconds"`
	PosterURL       *string   `json:"posterUrl"`
	TranscriptURL   *string   `json:"transcriptUrl"`
}

// mpdPlaybackInvalidID is logged in place of a path value that is not a UUID,
// which could be anything the caller sent, a share token included.
const mpdPlaybackInvalidID = "invalid"

// canonicalUUID accepts only the 36-character hyphenated form, in either case,
// and returns it in lower case.
func canonicalUUID(v string) (string, bool) {
	if len(v) != 36 {
		return "", false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return "", false
			}
		} else if !isHexDigit(c) {
			return "", false
		}
	}
	return strings.ToLower(v), true
}

func isHexDigit(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

// mpdPlayable is what the MPD media routes read of a recording, in one row.
type mpdPlayable struct {
	media, duration                                            int
	deleted, expires                                           *time.Time
	ready, mp4, published, protected, emailGate, currentLegacy bool
	mode, file                                                 string
	thumbnail, transcript                                      *string
}

// mpdPlayableColumns and mpdPlayableScope are shared by the media lookups.
// The stable route joins them to its token row. $2 and $3 are the
// configured tenant and workspace.
const mpdPlayableColumns = `s.media_version,s.deleted_at,v.status='ready',
 v.ios_normalized AND v.content_type='video/mp4',s.published,v.share_password IS NOT NULL,v.email_gate_enabled,v.share_expires_at,
 s.access_mode,CASE WHEN s.access_mode='legacy_link_only'
 THEN EXISTS(SELECT 1 FROM mpd_current_legacy_links l WHERE l.video_id=s.video_id) ELSE false END,
 v.file_key,NULLIF(v.thumbnail_key,''),NULLIF(v.transcript_key,''),v.duration`

const mpdPlayableScope = `s.result_policy IS NULL AND ` + mpdRecordingScope

const mpdRecordingScope = `s.tenant_id=$2 AND v.organization_id=$3
 AND EXISTS(SELECT 1 FROM mpd_managed_workspaces w WHERE w.organization_id=$3 AND w.tenant_id=s.tenant_id)`

func (p *mpdPlayable) dest() []any {
	return []any{&p.media, &p.deleted, &p.ready, &p.mp4, &p.published, &p.protected, &p.emailGate, &p.expires,
		&p.mode, &p.currentLegacy, &p.file, &p.thumbnail, &p.transcript, &p.duration}
}

// refusal is the shared media gate: why the patient link would
// not play this recording at mediaVersion, as the playback route's status and
// message, or 0 when it would.
func (p *mpdPlayable) refusal(mediaVersion int, now time.Time) (int, string) {
	switch {
	case p.deleted != nil:
		return 404, "recording unavailable"
	case !p.ready:
		return 409, "recording not ready"
	case p.media != mediaVersion:
		return 409, "stale media version"
	case !p.mp4:
		return 409, "recording not normalized"
	}
	switch patientLinkClosed(p.published, p.deleted, p.expires, now) {
	case linkUnpublished:
		return 409, "recording not published"
	case linkExpired:
		return 409, "recording link expired"
	}
	// The patient link is closed too when a password-required recording lost its
	// password or a legacy link is no longer current. The email gate asks the
	// viewer for an address before playing, which neither route can give.
	if managedLinkBlocked(p.mode, p.protected, p.currentLegacy) || p.emailGate {
		return 409, "recording link closed"
	}
	return 0, ""
}

// PlaybackMedia gives mpd-api what it needs to play a recording to signed-in
// patients: a stable playback URL on this host, and short-lived links to the
// poster and captions. It hands out only what the patient link would show: the
// media version the caller holds, ready, normalized MP4, published and open. It
// opens no playback session and records no view. Neither the stable URL nor a
// signed link is ever logged.
func (a *MPDAdapter) PlaybackMedia(w http.ResponseWriter, r *http.Request) {
	id, ok := canonicalUUID(chi.URLParam(r, "videoId"))
	if !ok {
		id = mpdPlaybackInvalidID
	}
	var request struct {
		MediaVersion int `json:"mediaVersion"`
	}
	// log names the outcome; status and message are what the caller sees.
	respond := func(status int, log, message string) {
		slog.Info("mpd playback media", "video_id", id, "media_version", request.MediaVersion, "status", status, "outcome", log)
		if status != 200 {
			httputil.WriteError(w, status, message)
		}
	}
	outcome := func(status int, message string) { respond(status, message, message) }
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if dec.Decode(&request) != nil || request.MediaVersion < 1 || dec.Decode(new(any)) != io.EOF {
		request.MediaVersion = 0
		outcome(400, "invalid playback request")
		return
	}
	if id == mpdPlaybackInvalidID {
		outcome(404, "recording unavailable")
		return
	}
	var p mpdPlayable
	err := a.h.db.QueryRow(r.Context(), `SELECT `+mpdPlayableColumns+`
 FROM mpd_video_state s JOIN videos v ON v.id=s.video_id
 WHERE s.video_id=$1 AND `+mpdPlayableScope, id, a.cfg.TenantID, a.cfg.WorkspaceID).Scan(p.dest()...)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		outcome(404, "recording unavailable")
		return
	case err != nil:
		// An operational failure is not a missing recording: the caller may retry.
		respond(503, "lookup failed", "media unavailable")
		return
	}
	if status, message := p.refusal(request.MediaVersion, time.Now()); status != 0 {
		outcome(status, message)
		return
	}
	body := MPDPlaybackMedia{VideoID: id, MediaVersion: p.media, ContentType: "video/mp4"}
	if p.duration > 0 {
		body.DurationSeconds = &p.duration
	}
	if p.thumbnail != nil {
		body.PosterURL = new(string)
		*body.PosterURL, err = a.signPoster(r.Context(), *p.thumbnail)
	}
	if err == nil && p.transcript != nil {
		body.TranscriptURL = new(string)
		*body.TranscriptURL, err = a.h.storage.GenerateDownloadURLNoStore(knownMPDObject(r.Context(), *p.transcript, true), *p.transcript, mpdPlaybackExpiry)
	}
	if err != nil {
		outcome(503, "media unavailable")
		return
	}
	// The token is written last, so a refused request leaves no row behind.
	token := randomProof()
	var expires time.Time
	err = a.h.db.QueryRow(r.Context(), `INSERT INTO mpd_playback_tokens(token_hash,video_id,media_version,tenant_id,workspace_id,expires_at)
 SELECT $1,s.video_id,s.media_version,s.tenant_id,$5,now()+$6::integer*interval '1 second'
 FROM mpd_video_state s WHERE s.video_id=$2 AND s.media_version=$3 AND s.tenant_id=$4
 AND s.result_policy IS NULL AND s.published AND s.deleted_at IS NULL FOR SHARE RETURNING expires_at`,
		tokenDigest(token), id, p.media, a.cfg.TenantID, a.cfg.WorkspaceID, int(mpdPlaybackTokenLife(p.duration).Seconds())).Scan(&expires)
	if err != nil {
		respond(503, "token not stored", "media unavailable")
		return
	}
	// A BASE_URL with a trailing slash would give a doubled slash, which neither
	// plays nor matches the access log's redaction.
	body.VideoURL = strings.TrimRight(a.h.baseURL, "/") + mpdStablePlaybackPath + token
	// Rounded down, so the caller never holds the token past the row's expiry.
	body.ExpiresAt = expires.UTC().Truncate(time.Second)
	outcome(200, "signed")
	w.Header().Set("Cache-Control", "no-store")
	httputil.WriteJSON(w, 200, body)
}
