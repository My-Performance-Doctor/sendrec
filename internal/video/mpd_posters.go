package video

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/sendrec/sendrec/internal/httputil"
)

const mpdPosterBatchLimit = 50

type mpdPosterTarget struct {
	VideoID      string `json:"videoId"`
	MediaVersion int    `json:"mediaVersion"`
}

type mpdPoster struct {
	mpdPosterTarget
	PosterURL       string    `json:"posterUrl"`
	ExpiresAt       time.Time `json:"expiresAt"`
	DurationSeconds *int      `json:"durationSeconds"`
}

// Posters signs thumbnails for recordings this credential can play, without
// opening playback or writing to the database.
func (a *MPDAdapter) Posters(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Videos []mpdPosterTarget `json:"videos"`
	}
	result := struct {
		Posters []mpdPoster `json:"posters"`
	}{Posters: []mpdPoster{}}
	respond := func(status int, message string) {
		if status != 200 {
			slog.Info("mpd posters", "requested", len(request.Videos), "returned", 0, "status", status)
			httputil.WriteError(w, status, message)
			return
		}
		slog.Info("mpd posters", "requested", len(request.Videos), "returned", len(result.Posters), "status", status)
		httputil.WriteJSON(w, status, result)
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	dec.DisallowUnknownFields()
	if dec.Decode(&request) != nil || len(request.Videos) == 0 || len(request.Videos) > mpdPosterBatchLimit || dec.Decode(new(any)) != io.EOF {
		respond(400, "invalid poster request")
		return
	}
	ids := make([]string, 0, len(request.Videos))
	versions := make(map[string]int, len(request.Videos))
	for _, video := range request.Videos {
		id, ok := canonicalUUID(video.VideoID)
		if !ok || video.MediaVersion < 1 {
			respond(400, "invalid poster request")
			return
		}
		if version, exists := versions[id]; !exists {
			ids = append(ids, id)
			versions[id] = video.MediaVersion
		} else if version != video.MediaVersion {
			// Conflicting versions leave no unambiguous target for this ID.
			versions[id] = 0
		}
	}
	ctx := r.Context()
	rows, err := a.h.db.Query(ctx, `SELECT s.video_id::text,`+mpdPlayableColumns+`
 FROM mpd_video_state s JOIN videos v ON v.id=s.video_id
 WHERE s.video_id=ANY($1::text[]::uuid[]) AND `+mpdPlayableScope, ids, a.cfg.TenantID, a.cfg.WorkspaceID)
	if err != nil {
		respond(503, "media unavailable")
		return
	}
	defer rows.Close()
	type candidate struct {
		id string
		mpdPlayable
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(append([]any{&c.id}, c.dest()...)...); err != nil {
			respond(503, "media unavailable")
			return
		}
		candidates = append(candidates, c)
	}
	if rows.Err() != nil {
		respond(503, "media unavailable")
		return
	}
	rows.Close()

	for _, c := range candidates {
		now := time.Now()
		if status, _ := c.refusal(versions[c.id], now); status != 0 || c.thumbnail == nil {
			continue
		}
		url, err := a.h.storage.GenerateDownloadURL(ctx, *c.thumbnail, mpdPlaybackExpiry)
		if err != nil {
			respond(503, "media unavailable")
			return
		}
		poster := mpdPoster{
			mpdPosterTarget: mpdPosterTarget{VideoID: c.id, MediaVersion: c.media},
			PosterURL:       url,
			ExpiresAt:       now.Add(mpdPlaybackExpiry).UTC().Truncate(time.Second),
		}
		if c.duration > 0 {
			poster.DurationSeconds = &c.duration
		}
		result.Posters = append(result.Posters, poster)
	}
	respond(200, "")
}
