package video

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/sendrec/sendrec/internal/httputil"
	"github.com/sendrec/sendrec/internal/storage"
)

const resultPlaybackPath = mpdStablePlaybackPath + "result/"

type resultStorage interface {
	IdentifyObject(context.Context, string) (storage.ObjectIdentity, error)
	OpenPinned(context.Context, storage.ObjectIdentity, int64, int64, bool) (io.ReadCloser, error)
}

// resultStore never falls back to signed links when the configured store cannot stream.
func (a *MPDAdapter) resultStore() (resultStorage, bool) {
	store := a.h.storage
	if bounded, ok := store.(boundedMPDStorage); ok {
		store = bounded.ObjectStorage
	}
	reader, ok := store.(resultStorage)
	return reader, ok
}

type resultRecording struct {
	mpdPlayable
	revision string
}

type resultSelection struct {
	VideoID      string `json:"videoId"`
	MediaVersion int    `json:"mediaVersion"`
	AssetID      string `json:"assetId"`
}

// recording resolves the current publication, without holding a connection during service or storage calls.
func (a *MPDAdapter) recording(ctx context.Context, id string) (resultRecording, int) {
	var p resultRecording
	err := a.h.db.QueryRow(ctx, `SELECT s.result_revision,`+mpdPlayableColumns+`
 FROM mpd_video_state s JOIN videos v ON v.id=s.video_id
 WHERE s.video_id=$1 AND s.result_policy IS NOT NULL AND s.media_version=v.media_version AND `+mpdRecordingScope,
		id, a.cfg.TenantID, a.cfg.WorkspaceID).Scan(append([]any{&p.revision}, p.dest()...)...)
	if err != nil {
		return p, resultFailure(err)
	}
	if status, _ := p.refusal(p.media, time.Now()); status != 0 {
		return p, 404
	}
	return p, 0
}

func resultFailure(err error) int {
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, storage.ErrObjectNotFound) {
		return 404
	}
	return 503
}

// seal covers the whole recording, including an added, replaced or removed derivative.
// Object paths and validators stay private. Re-publication produces a different selection.
func (p resultRecording) seal(ctx context.Context, reader resultStorage, id string) (resultSelection, map[string]storage.ObjectIdentity, int) {
	keys := map[string]*string{"video": &p.file, "poster": p.thumbnail, "captions": p.transcript}
	assets := make(map[string]storage.ObjectIdentity, len(keys))
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for kind, key := range keys {
		if key == nil {
			continue
		}
		ref, err := reader.IdentifyObject(ctx, *key)
		if err != nil {
			return resultSelection{}, nil, resultFailure(err)
		}
		media, _, err := mime.ParseMediaType(ref.ContentType)
		if err != nil || ref.Key != *key || ref.Size <= 0 || ref.ETag == "" ||
			(kind == "video" && media != "video/mp4") ||
			(kind == "poster" && !thumbnailUploadTypes[media]) ||
			(kind == "captions" && media != "text/vtt") {
			return resultSelection{}, nil, 404
		}
		assets[kind] = ref
	}
	content, err := json.Marshal([]any{id, p.media, p.revision, assets})
	if err != nil {
		return resultSelection{}, nil, 503
	}
	return resultSelection{id, p.media, tokenDigest(string(content))}, assets, 0
}

// ResultAssets identifies a clinician's selection without issuing a media credential.
func (a *MPDAdapter) ResultAssets(w http.ResponseWriter, r *http.Request) {
	id, ok := canonicalUUID(chi.URLParam(r, "videoId"))
	if !ok {
		w.WriteHeader(404)
		return
	}
	reader, ok := a.resultStore()
	if !ok || a.cfg.ResultAuthority == nil {
		w.WriteHeader(503)
		return
	}
	p, status := a.recording(r.Context(), id)
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	binding, _, status := p.seal(r.Context(), reader, id)
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	httputil.WriteJSON(w, 200, binding)
}

type resultRequest struct {
	resultDecision
	ExpiresAt time.Time `json:"expiresAt"`
}

type resultMedia struct {
	MPDPlaybackMedia
	GrantID    string `json:"grantId"`
	ApprovalID string `json:"approvalId"`
	AssetID    string `json:"assetId"`
}

// IssueResultPlayback issues one opaque token per asset after both services agree on this grant.
func (a *MPDAdapter) IssueResultPlayback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req resultRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
		w.WriteHeader(400)
		return
	}
	id, valid := canonicalUUID(chi.URLParam(r, "videoId"))
	_, grant := canonicalUUID(req.GrantID)
	_, approval := canonicalUUID(req.ApprovalID)
	if !valid || req.VideoID != id || !grant || !approval || req.MediaVersion < 1 || !validPlaybackToken(req.AssetID) ||
		!req.ExpiresAt.After(time.Now()) {
		w.WriteHeader(400)
		return
	}
	reader, ok := a.resultStore()
	origin, err := url.Parse(a.h.baseURL)
	if !ok || a.cfg.ResultAuthority == nil || err != nil || origin.Scheme != "https" || origin.Hostname() == "" ||
		origin.User != nil || origin.RawQuery != "" || origin.Fragment != "" || (origin.Path != "" && origin.Path != "/") {
		w.WriteHeader(503)
		return
	}
	p, status := a.recording(ctx, id)
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	if req.MediaVersion != p.media {
		w.WriteHeader(404)
		return
	}
	binding, assets, status := p.seal(ctx, reader, id)
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	if binding.AssetID != req.AssetID {
		w.WriteHeader(404)
		return
	}
	if status := a.cfg.ResultAuthority.check(ctx, req.resultDecision); status != 0 {
		w.WriteHeader(status)
		return
	}

	expiry := req.ExpiresAt
	if p.expires != nil && p.expires.Before(expiry) {
		expiry = *p.expires
	}
	expiry = expiry.UTC().Truncate(time.Second)
	if !expiry.After(time.Now()) {
		w.WriteHeader(404)
		return
	}
	links := make(map[string]string, len(assets))
	hashes, kinds := []string{}, []string{}
	for kind := range assets {
		proof := randomProof()
		links[kind] = "https://" + origin.Host + resultPlaybackPath + proof
		hashes = append(hashes, tokenDigest(proof))
		kinds = append(kinds, kind)
	}
	// Lock the exact revision for this single statement. A concurrent closure either wins
	// before insertion or retires the inserted tokens in the same transaction as the edit.
	// Compute the lifetime against the same clock as issued_at and return the stored deadline.
	var stored time.Time
	err = a.h.db.QueryRow(ctx, `WITH current AS (
 SELECT s.video_id FROM mpd_video_state s JOIN videos v ON v.id=s.video_id
 WHERE s.video_id=$1 AND `+mpdRecordingScope+` AND s.result_revision=$4 AND s.published AND s.deleted_at IS NULL
 AND $5::timestamptz>now() FOR SHARE OF s
 )
 INSERT INTO mpd_result_tokens(token_hash,kind,video_id,tenant_id,workspace_id,revision,expires_at,
 grant_id,approval_id,media_version,asset_id)
 SELECT token_hash,kind,video_id,$2,$3,$4,
 LEAST($5,date_trunc('second',now()+$12::integer * interval '1 second')),
 $6,$7,$8,$9 FROM current CROSS JOIN
 unnest($10::text[],$11::text[]) AS u(token_hash,kind) RETURNING expires_at`,
		id, a.cfg.TenantID, a.cfg.WorkspaceID, p.revision, expiry, req.GrantID, req.ApprovalID, p.media, req.AssetID, hashes, kinds, int(mpdPlaybackTokenLife(p.duration).Seconds())).Scan(&stored)
	if err != nil {
		w.WriteHeader(resultFailure(err))
		return
	}
	body := resultMedia{MPDPlaybackMedia: MPDPlaybackMedia{VideoID: id, MediaVersion: p.media, ContentType: "video/mp4",
		ExpiresAt: stored.UTC(), VideoURL: links["video"]}, GrantID: req.GrantID, ApprovalID: req.ApprovalID, AssetID: req.AssetID}
	if p.duration > 0 {
		body.DurationSeconds = &p.duration
	}
	if poster := links["poster"]; poster != "" {
		body.PosterURL = &poster
	}
	if captions := links["captions"]; captions != "" {
		body.TranscriptURL = &captions
	}
	httputil.WriteJSON(w, 200, body)
}
