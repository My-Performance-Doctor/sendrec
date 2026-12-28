package video

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/sendrec/sendrec/internal/database"
	"github.com/sendrec/sendrec/internal/httputil"
)

type MPDServiceConfig struct {
	Enabled     bool
	WorkspaceID string
	TenantID    string
	// Hex SHA-256 verifiers, current and optionally previous during rotation.
	TokenHashes []string
	// ResultAuthority stays nil until the separate decision service is configured.
	ResultAuthority *ResultAuthority
	// Separate operator credential. An empty list disables legacy admission.
	LegacyPublicationTokenHashes []string
	// ProcessingProgress puts `processing` on the metadata response. Off by
	// default: mpd-api before its add-video-processing-progress refuses a
	// metadata field it does not know (add-mpd-processing-progress).
	ProcessingProgress bool
	// WatchShare adds video.playback_progress and watchedShare on
	// video.playback_completed (MPD-460). Off until mpd-api accepts them.
	WatchShare bool
	// ClinicZone dates recordings on the staff preview, from MPD_CLINIC_TIMEZONE; nil means
	// DefaultClinicZone.
	ClinicZone *time.Location
}

type MPDMetadata struct {
	VideoID           string     `json:"videoId"`
	OwnerStaffID      string     `json:"ownerStaffId"`
	TenantID          string     `json:"tenantId"`
	MediaVersion      int        `json:"mediaVersion"`
	Status            string     `json:"status"`
	Published         bool       `json:"published"`
	PublishedAt       *time.Time `json:"publishedAt"`
	PasswordProtected bool       `json:"passwordProtected"`
	WatchURL          *string    `json:"watchUrl"`
	EmbedURL          *string    `json:"embedUrl"`
	// Omitted for password-required recordings so existing consumers keep their wire format.
	AccessMode          string `json:"accessMode,omitempty"`
	recipientLinkClosed bool
	legacyWasPublished  bool
	// Only on the metadata read, and only while ProcessingProgress is on;
	// stored mutation receipts never carry it.
	Processing *MPDProcessing `json:"processing,omitempty"`
}

// mpd-api requires UTC. Both PostgreSQL reads and older receipts can carry a local offset.
func (m *MPDMetadata) normalizePublicationTime() {
	if m.PublishedAt != nil {
		*m.PublishedAt = m.PublishedAt.UTC()
	}
}

type MPDAdapter struct {
	h   *Handler
	cfg MPDServiceConfig
}

func (h *Handler) MPDAdapter(cfg MPDServiceConfig) *MPDAdapter { return &MPDAdapter{h: h, cfg: cfg} }

// bearerMatches reports whether the request's bearer token, at least 32 characters, hashes
// to one of the hex SHA-256 verifiers, compared in constant time.
func bearerMatches(r *http.Request, hashes []string) bool {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && matchesToken(token, hashes)
}

func matchesToken(token string, hashes []string) bool {
	sum := sha256.Sum256([]byte(token))
	matched := 0
	for _, hash := range hashes {
		raw, e := hex.DecodeString(hash)
		if e == nil && len(raw) == 32 {
			matched |= subtle.ConstantTimeCompare(raw, sum[:])
		}
	}
	return len(token) >= 32 && matched == 1
}

func (a *MPDAdapter) Authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.cfg.Enabled || !bearerMatches(r, a.cfg.TokenHashes) {
			httputil.WriteError(w, 401, "integration credential required")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}
func (a *MPDAdapter) metadata(ctx context.Context, db database.DBTX, id string) (MPDMetadata, error) {
	return a.readMetadata(ctx, db, id, nil)
}

func (a *MPDAdapter) readMetadata(ctx context.Context, db database.DBTX, id string, captionShape *string) (MPDMetadata, error) {
	var m MPDMetadata
	var share, mode string
	var currentLegacy bool
	query := `SELECT s.video_id,s.owner_staff_id,s.tenant_id,s.media_version,
 CASE WHEN s.deleted_at IS NOT NULL THEN 'deleted' WHEN v.status='ready' THEN 'ready' ELSE 'processing' END,
 s.published,s.published_at,COALESCE(v.share_password IS NOT NULL,false),
 CASE WHEN s.result_policy='exclusive' THEN '' ELSE COALESCE(v.share_token,'') END,s.access_mode,CASE WHEN s.access_mode='legacy_link_only'
 THEN EXISTS(SELECT 1 FROM mpd_current_legacy_links l WHERE l.video_id=s.video_id) ELSE false END`
	dest := []any{&m.VideoID, &m.OwnerStaffID, &m.TenantID, &m.MediaVersion, &m.Status, &m.Published, &m.PublishedAt, &m.PasswordProtected, &share, &mode, &currentLegacy}
	if captionShape != nil {
		// Classify the basename in the same snapshot as the media version. The
		// optional hex suffix is the one replacementFileKey adds to a WebVTT.
		query += `, CASE
 WHEN s.deleted_at IS NOT NULL OR COALESCE(v.transcript_key,'')='' THEN 'absent'
 WHEN regexp_replace(v.transcript_key,'^.*/','') ~ ('^' || s.video_id::text || '([.][0-9a-f]{12})?[.]vtt$') THEN 'video_uuid'
 ELSE 'other' END`
		dest = append(dest, captionShape)
	}
	query += `
 FROM mpd_video_state s LEFT JOIN videos v ON v.id=s.video_id
 WHERE s.video_id=$1 AND s.tenant_id=$2 AND EXISTS(SELECT 1 FROM mpd_managed_workspaces w WHERE w.organization_id=$3 AND w.tenant_id=s.tenant_id) AND (v.organization_id=$3 OR s.deleted_at IS NOT NULL)`
	err := db.QueryRow(ctx, query, id, a.cfg.TenantID, a.cfg.WorkspaceID).Scan(dest...)
	m.normalizePublicationTime()
	if currentLegacy {
		m.AccessMode = legacyLinkOnly
	}
	m.recipientLinkClosed = managedLinkBlocked(mode, m.PasswordProtected, currentLegacy)
	m.legacyWasPublished = mode == legacyLinkOnly && m.Published
	if mode == legacyLinkOnly && m.recipientLinkClosed {
		m.Published = false
		m.PublishedAt = nil
	}
	if err == nil && m.Published && m.Status != "deleted" && share != "" && !m.recipientLinkClosed {
		m.WatchURL, m.EmbedURL = a.links(share)
	}
	return m, err
}

// links are a published video's watch and embed links on the current BASE_URL.
func (a *MPDAdapter) links(share string) (*string, *string) {
	watch := WatchLink(a.h.baseURL, share)
	embed := a.h.baseURL + "/embed/" + share
	return &watch, &embed
}

// currentLinks returns the original publication time in UTC and links on the current
// BASE_URL. Keep each stored path and reject a replaced token. Never rewrite the receipt.
func (a *MPDAdapter) currentLinks(ctx context.Context, db database.DBTX, id string, receipt []byte) ([]byte, error) {
	var m MPDMetadata
	if err := json.Unmarshal(receipt, &m); err != nil {
		return nil, err
	}
	m.normalizePublicationTime()
	if m.WatchURL == nil && m.EmbedURL == nil {
		if m.PublishedAt != nil {
			return json.Marshal(m)
		}
		return receipt, nil
	}
	var share string
	var protected, currentLegacy bool
	if err := db.QueryRow(ctx, `SELECT share_token,share_password IS NOT NULL,
		CASE WHEN $2 THEN EXISTS(SELECT 1 FROM mpd_current_legacy_links WHERE video_id=$1) ELSE false END
		FROM videos WHERE id=$1 AND NOT EXISTS(SELECT 1 FROM mpd_video_state WHERE video_id=$1 AND result_policy='exclusive')`, id, m.AccessMode == legacyLinkOnly).
		Scan(&share, &protected, &currentLegacy); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errMutationRefused{409, "stale publication receipt"}
		}
		return nil, err
	}
	if managedLinkBlocked(m.AccessMode, protected, currentLegacy) {
		return nil, errMutationRefused{409, "stale publication receipt"}
	}
	var err error
	if m.WatchURL, err = a.rebase(m.WatchURL, "/"+share, "/watch/"+share); err == nil {
		m.EmbedURL, err = a.rebase(m.EmbedURL, "/embed/"+share)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(m)
}

// rebase puts a stored link on the current BASE_URL when its path is one of paths.
func (a *MPDAdapter) rebase(link *string, paths ...string) (*string, error) {
	if link == nil {
		return nil, nil
	}
	u, err := url.Parse(*link)
	if err != nil || !slices.Contains(paths, u.Path) || u.RawQuery != "" || u.Fragment != "" {
		return nil, errMutationRefused{409, "stale publication receipt"}
	}
	rebased := a.h.baseURL + u.Path
	return &rebased, nil
}
func (a *MPDAdapter) Metadata(w http.ResponseWriter, r *http.Request) {
	var captionShape *string
	if r.URL.Query().Get("caption") == "1" {
		captionShape = new(string)
	}
	m, err := a.readMetadata(r.Context(), a.h.db, chi.URLParam(r, "videoId"), captionShape)
	if err != nil {
		httputil.WriteError(w, 404, "recording unavailable")
		return
	}
	if a.cfg.ProcessingProgress && m.Status != "deleted" {
		if row, err := a.processingRow(r.Context(), a.h.db, m.VideoID); err == nil {
			m.Processing = processingOf(row)
		}
	}
	if captionShape != nil {
		w.Header().Set("X-MPD-Caption-Shape", *captionShape)
	}
	httputil.WriteJSON(w, 200, m)
}
func (a *MPDAdapter) Transcript(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "videoId")
	var media, generation int
	var segmentsJSON []byte
	err := a.h.db.QueryRow(r.Context(), `SELECT s.media_version,s.transcript_version,v.transcript_json FROM mpd_video_state s JOIN videos v ON v.id=s.video_id WHERE s.video_id=$1 AND s.tenant_id=$2 AND v.organization_id=$3 AND s.deleted_at IS NULL AND v.transcript_status='ready' AND s.transcript_version>0`, id, a.cfg.TenantID, a.cfg.WorkspaceID).Scan(&media, &generation, &segmentsJSON)
	if err != nil {
		httputil.WriteError(w, 409, "transcript unavailable")
		return
	}
	var segments []TranscriptSegment
	if len(segmentsJSON) > 1000000 || json.Unmarshal(segmentsJSON, &segments) != nil {
		httputil.WriteError(w, 409, "transcript unavailable")
		return
	}
	vtt := segmentsToVTT(segments)
	if len(vtt) > 1000000 {
		httputil.WriteError(w, 413, "transcript too large")
		return
	}
	httputil.WriteJSON(w, 200, map[string]any{"videoId": id, "mediaVersion": media, "transcriptVersion": generation, "vtt": vtt})
}
func (a *MPDAdapter) Password(w http.ResponseWriter, r *http.Request) { a.mutate(w, r, "password") }
func (a *MPDAdapter) Publication(w http.ResponseWriter, r *http.Request) {
	a.mutate(w, r, "publication")
}

const (
	legacyLinkOnly   = "legacy_link_only"
	passwordRequired = "password_required"
)

type mpdAccessMutation struct {
	MediaVersion  int     `json:"mediaVersion"`
	Password      *string `json:"password,omitempty"`
	Published     *bool   `json:"published,omitempty"`
	AccessMode    string  `json:"accessMode,omitempty"`
	OwnerStaffID  string  `json:"ownerStaffId,omitempty"`
	TenantID      string  `json:"tenantId,omitempty"`
	VimeoVideoID  string  `json:"vimeoVideoId,omitempty"`
	SourcePrivacy string  `json:"sourcePrivacy,omitempty"`
}

func (a *MPDAdapter) mutate(w http.ResponseWriter, r *http.Request, operation string) {
	var request mpdAccessMutation
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if dec.Decode(&request) != nil || request.MediaVersion < 1 || dec.Decode(new(any)) != io.EOF {
		httputil.WriteError(w, 400, "invalid mutation")
		return
	}
	if operation == "publication" && request.Published == nil || operation == "password" && request.Published != nil || request.Password != nil && (len(*request.Password) == 0 || len(*request.Password) > 72) {
		httputil.WriteError(w, 400, "invalid mutation")
		return
	}
	if operation == "publication" && request.AccessMode == passwordRequired {
		// An explicit default and an omitted mode have the same receipt identity.
		request.AccessMode = ""
	}
	legacy := request.AccessMode != "" || request.OwnerStaffID != "" || request.TenantID != "" ||
		request.VimeoVideoID != "" || request.SourcePrivacy != ""
	if legacy {
		if operation != "publication" || request.AccessMode != legacyLinkOnly || request.Password != nil ||
			request.OwnerStaffID == "" || request.TenantID == "" || request.VimeoVideoID == "" ||
			*request.Published && request.SourcePrivacy != "unlisted" {
			httputil.WriteError(w, 400, "invalid legacy publication")
			return
		}
		token := r.Header.Get("X-MPD-Legacy-Publication-Token")
		if !matchesToken(token, a.cfg.LegacyPublicationTokenHashes) || matchesToken(token, a.cfg.TokenHashes) {
			httputil.WriteError(w, 401, "operator credential required")
			return
		}
		request.OwnerStaffID = strings.ToLower(request.OwnerStaffID)
		request.TenantID = strings.ToLower(request.TenantID)
		if !*request.Published {
			request.SourcePrivacy = ""
		}
	}
	body, _ := json.Marshal(request)
	a.fenced(w, r, operation, request.MediaVersion, body, func(ctx context.Context, tx pgx.Tx, id string, media int) (any, error) {
		if operation == "password" {
			var encoded *string
			if request.Password != nil {
				value, e := hashSharePassword(*request.Password)
				if e != nil {
					return nil, errMutationRefused{503, "password unavailable"}
				}
				encoded = &value
			}
			_, err := tx.Exec(ctx, `UPDATE videos SET share_password=$2,updated_at=now() WHERE id=$1`, id, encoded)
			return map[string]any{"mediaVersion": media, "passwordProtected": encoded != nil}, err
		}
		if legacy {
			return a.legacyPublication(ctx, tx, id, request)
		}
		if err := publishManaged(ctx, tx, id, media, *request.Published); err != nil {
			return nil, err
		}
		return a.metadata(ctx, tx, id)
	})
}

func publishManaged(ctx context.Context, tx pgx.Tx, id string, expectedVersion int, published bool) error {
	var version int
	var ready, protected, admitted bool
	err := tx.QueryRow(ctx, `SELECT s.media_version,v.status='ready',v.share_password IS NOT NULL,s.access_mode='legacy_link_only'
		FROM videos v JOIN mpd_video_state s ON s.video_id=v.id WHERE v.id=$1 AND s.deleted_at IS NULL FOR UPDATE OF s,v`, id).
		Scan(&version, &ready, &protected, &admitted)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && version != expectedVersion {
		return errMutationRefused{409, "stale recording work"}
	}
	if err != nil {
		return err
	}
	if published && admitted {
		return errMutationRefused{409, "legacy link changes require the migration operator"}
	}
	if published && (!ready || !protected) {
		return errMutationRefused{409, "recording must be ready and protected before publication"}
	}
	_, err = tx.Exec(ctx, `UPDATE mpd_video_state SET published=$2,published_at=CASE WHEN $2 THEN COALESCE(published_at,now()) ELSE NULL END WHERE video_id=$1`, id, published)
	return err
}

func (a *MPDAdapter) legacyPublication(ctx context.Context, tx pgx.Tx, id string, req mpdAccessMutation) (MPDMetadata, error) {
	var matches, eligible, published, admitted, current bool
	err := tx.QueryRow(ctx, `SELECT s.owner_staff_id::text=$2 AND s.tenant_id::text=$3 AND v.media_version=$4
		 AND EXISTS (SELECT 1 FROM mpd_vimeo_imports i WHERE i.video_id=v.id AND i.vimeo_video_id=$5
		     AND (NOT $6 OR i.imported_media_version=$4))
		 AND EXISTS (SELECT 1 FROM mpd_managed_workspaces w WHERE w.organization_id=v.organization_id AND w.tenant_id=s.tenant_id),
		 v.status='ready' AND v.share_password IS NULL AND NOT v.email_gate_enabled
		 AND (v.share_expires_at IS NULL OR v.share_expires_at>now()),
		 s.published,s.access_mode='legacy_link_only',EXISTS(SELECT 1 FROM mpd_current_legacy_links l WHERE l.video_id=v.id)
		FROM videos v JOIN mpd_video_state s ON s.video_id=v.id WHERE v.id=$1`,
		id, req.OwnerStaffID, req.TenantID, req.MediaVersion, req.VimeoVideoID, *req.Published).Scan(&matches, &eligible, &published, &admitted, &current)
	if err != nil {
		return MPDMetadata{}, err
	}
	if !matches || *req.Published && (!eligible || published && !current) || !*req.Published && published && !admitted {
		return MPDMetadata{}, errMutationRefused{409, "legacy publication does not match the recording"}
	}
	switch {
	case !*req.Published:
		_, err = tx.Exec(ctx, `UPDATE mpd_video_state SET published=false,published_at=NULL WHERE video_id=$1`, id)
	case !current:
		// An import's pre-publication token may already have been seen. Mint a
		// fresh bearer before granting access for the first time or after revoke.
		_, err = tx.Exec(ctx, `UPDATE videos SET share_token=mpd_new_legacy_share_token() WHERE id=$1`, id)
		if err == nil {
			_, err = tx.Exec(ctx, `UPDATE mpd_video_state
			 SET published=true,published_at=now(),access_mode='legacy_link_only',legacy_link_version=media_version,
			     legacy_link_owner=owner_staff_id,legacy_link_tenant=tenant_id,legacy_link_vimeo_id=$2
			 WHERE video_id=$1`, id, req.VimeoVideoID)
		}
	}
	if err != nil {
		return MPDMetadata{}, err
	}
	return a.metadata(ctx, tx, id)
}

// errMutationRefused is a refusal a mutation's effect makes in its own words,
// after the fence passed, so nothing it began is kept.
type errMutationRefused struct {
	status  int
	message string
}

func (e errMutationRefused) Error() string { return e.message }

// fenced applies one integration mutation under the recording's work fence,
// once per idempotency key. A retry with the same key and body returns the
// stored response without applying it again.
func (a *MPDAdapter) fenced(w http.ResponseWriter, r *http.Request, operation string, mediaVersion int, body []byte, apply func(context.Context, pgx.Tx, string, int) (any, error)) {
	work, err := strconv.ParseInt(r.Header.Get("X-MPD-Work-Version"), 10, 64)
	key := r.Header.Get("Idempotency-Key")
	if err != nil || work <= 0 || len(key) == 0 || len(key) > 200 {
		httputil.WriteError(w, 400, "mutation identity required")
		return
	}
	digest := hmac.New(sha256.New, deriveCookieKey(a.h.hmacSecret, "mpd-receipt"))
	digest.Write(body)
	hash := hex.EncodeToString(digest.Sum(nil))
	id := chi.URLParam(r, "videoId")
	beginner, ok := a.h.db.(interface {
		Begin(context.Context) (pgx.Tx, error)
	})
	if !ok {
		httputil.WriteError(w, 503, "transaction unavailable")
		return
	}
	tx, err := beginner.Begin(r.Context())
	if err != nil {
		httputil.WriteError(w, 503, "transaction unavailable")
		return
	}
	defer func() { _ = tx.Rollback(r.Context()) }()
	var currentWork int64
	var media int
	err = tx.QueryRow(r.Context(), `SELECT s.work_version,s.media_version FROM mpd_video_state s JOIN videos v ON v.id=s.video_id WHERE s.video_id=$1 AND s.tenant_id=$2 AND v.organization_id=$3 AND s.deleted_at IS NULL FOR UPDATE OF s,v`, id, a.cfg.TenantID, a.cfg.WorkspaceID).Scan(&currentWork, &media)
	if err != nil {
		httputil.WriteError(w, 404, "recording unavailable")
		return
	}
	// An old worker must not mutate, even if its HTTP request was delayed in transit.
	if work < currentWork || media != mediaVersion {
		httputil.WriteError(w, 409, "stale recording work")
		return
	}
	var oldHash string
	var receipt []byte
	err = tx.QueryRow(r.Context(), `SELECT request_hash,response FROM mpd_adapter_receipts WHERE video_id=$1 AND operation=$2 AND effect_key=$3`, id, operation, key).Scan(&oldHash, &receipt)
	if err == nil {
		if oldHash != hash {
			httputil.WriteError(w, 409, "idempotency conflict")
			return
		}
		if operation == "publication" {
			receipt, err = a.currentLinks(r.Context(), tx, id, receipt)
		}
		var refused errMutationRefused
		if errors.As(err, &refused) {
			httputil.WriteError(w, refused.status, refused.message)
			return
		}
		// Advancing the work fence never reapplies the original side effect.
		if err == nil {
			_, err = tx.Exec(r.Context(), `UPDATE mpd_video_state SET work_version=$2 WHERE video_id=$1`, id, work)
		}
		if err == nil {
			err = tx.Commit(r.Context())
		}
		if err != nil {
			httputil.WriteError(w, 503, "transaction unavailable")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(receipt)
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		httputil.WriteError(w, 503, "transaction unavailable")
		return
	}
	result, err := apply(r.Context(), tx, id, media)
	var refused errMutationRefused
	if errors.As(err, &refused) {
		httputil.WriteError(w, refused.status, refused.message)
		return
	}
	if err == nil {
		_, err = tx.Exec(r.Context(), `UPDATE mpd_video_state SET work_version=$2 WHERE video_id=$1`, id, work)
	}
	if err == nil {
		receipt, err = json.Marshal(result)
	}
	if err == nil {
		_, err = tx.Exec(r.Context(), `INSERT INTO mpd_adapter_receipts(video_id,operation,effect_key,request_hash,response) VALUES($1,$2,$3,$4,$5)`, id, operation, key, hash, receipt)
	}
	if err == nil {
		err = tx.Commit(r.Context())
	}
	if err != nil {
		httputil.WriteError(w, 503, "transaction unavailable")
		return
	}
	httputil.WriteJSON(w, 200, result)
}
