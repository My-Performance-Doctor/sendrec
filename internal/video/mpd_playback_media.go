package video

import (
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
// managed object link.
const mpdPlaybackExpiry = 5 * time.Minute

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

// PlaybackMedia signs short-lived links to a recording's media for mpd-api, which
// plays it to signed-in patients. It hands out only what the patient link would
// show: the media version the caller holds, ready, normalized MP4, published and
// open. It opens no playback session and records no view. Signed links are never
// logged.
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
	var media, duration int
	var deleted, expires *time.Time
	var ready, mp4, published, protected, emailGate, currentLegacy bool
	var mode, file string
	var thumbnail, transcript *string
	err := a.h.db.QueryRow(r.Context(), `SELECT s.media_version,s.deleted_at,v.status='ready',
 v.ios_normalized AND v.content_type='video/mp4',s.published,v.share_password IS NOT NULL,v.email_gate_enabled,v.share_expires_at,
 s.access_mode,CASE WHEN s.access_mode='legacy_link_only'
 THEN EXISTS(SELECT 1 FROM mpd_current_legacy_links l WHERE l.video_id=s.video_id) ELSE false END,
 v.file_key,NULLIF(v.thumbnail_key,''),NULLIF(v.transcript_key,''),v.duration
 FROM mpd_video_state s JOIN videos v ON v.id=s.video_id
 WHERE s.video_id=$1 AND s.tenant_id=$2 AND v.organization_id=$3
 AND EXISTS(SELECT 1 FROM mpd_managed_workspaces w WHERE w.organization_id=$3 AND w.tenant_id=s.tenant_id)`,
		id, a.cfg.TenantID, a.cfg.WorkspaceID).
		Scan(&media, &deleted, &ready, &mp4, &published, &protected, &emailGate, &expires, &mode, &currentLegacy, &file, &thumbnail, &transcript, &duration)
	switch {
	case errors.Is(err, pgx.ErrNoRows) || err == nil && deleted != nil:
		outcome(404, "recording unavailable")
		return
	case err != nil:
		// An operational failure is not a missing recording: the caller may retry.
		respond(503, "lookup failed", "media unavailable")
		return
	case !ready:
		outcome(409, "recording not ready")
		return
	case media != request.MediaVersion:
		outcome(409, "stale media version")
		return
	case !mp4:
		outcome(409, "recording not normalized")
		return
	}
	switch patientLinkClosed(published, deleted, expires, time.Now()) {
	case linkUnpublished:
		outcome(409, "recording not published")
		return
	case linkExpired:
		outcome(409, "recording link expired")
		return
	}
	// The patient link is closed too when a password-required recording lost its
	// password or a legacy link is no longer current. The email gate asks the
	// viewer for an address before playing, which this request cannot give.
	if managedLinkBlocked(mode, protected, currentLegacy) || emailGate {
		outcome(409, "recording link closed")
		return
	}
	// Taken before signing, so every link outlives the time given.
	body := MPDPlaybackMedia{VideoID: id, MediaVersion: media, ContentType: "video/mp4",
		ExpiresAt: time.Now().UTC().Truncate(time.Second).Add(mpdPlaybackExpiry)}
	if duration > 0 {
		body.DurationSeconds = &duration
	}
	sign := func(key string) (string, error) {
		return a.h.storage.GenerateDownloadURL(r.Context(), key, mpdPlaybackExpiry)
	}
	if body.VideoURL, err = sign(file); err == nil && thumbnail != nil {
		body.PosterURL = new(string)
		*body.PosterURL, err = sign(*thumbnail)
	}
	if err == nil && transcript != nil {
		body.TranscriptURL = new(string)
		*body.TranscriptURL, err = sign(*transcript)
	}
	if err != nil {
		outcome(503, "media unavailable")
		return
	}
	outcome(200, "signed")
	w.Header().Set("Cache-Control", "no-store")
	httputil.WriteJSON(w, 200, body)
}
