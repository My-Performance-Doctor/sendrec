package video

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sendrec/sendrec/internal/auth"
	"github.com/sendrec/sendrec/internal/httputil"
	"github.com/sendrec/sendrec/migrations"
)

const syntheticLegacyOperator = "synthetic-operator-token-for-legacy"
const syntheticLegacyVimeo = "100001"
const syntheticLegacyOwner = "22222222-2222-4222-8222-222222222222"

func seedLegacyLink(t *testing.T) (*pgxpool.Pool, *Handler, *MPDAdapter, string, string) {
	t.Helper()
	db, h, a, id, token := seedManagedAdapter(t)
	sum := sha256.Sum256([]byte(syntheticLegacyOperator))
	a.cfg.LegacyPublicationTokenHashes = []string{hex.EncodeToString(sum[:])}
	mustExec(t, db, `INSERT INTO mpd_vimeo_imports(vimeo_video_id,video_id) VALUES($1,$2)`, syntheticLegacyVimeo, id)
	return db, h, a, id, token
}

func legacyRequest(a *MPDAdapter, id string, input mpdAccessMutation, work, key, credential string) *httptest.ResponseRecorder {
	payload, _ := json.Marshal(input)
	r := httptest.NewRequest(http.MethodPut, "/api/integrations/mpd/videos/"+id+"/publication", strings.NewReader(string(payload)))
	r = withURLParam(r, "videoId", id)
	r.Header.Set("Authorization", "Bearer "+strings.Repeat("s", 32))
	r.Header.Set("X-MPD-Legacy-Publication-Token", credential)
	r.Header.Set("X-MPD-Work-Version", work)
	r.Header.Set("Idempotency-Key", key)
	w := httptest.NewRecorder()
	a.Authenticate(http.HandlerFunc(a.Publication)).ServeHTTP(w, r)
	return w
}

func legacyInput(a *MPDAdapter, published bool) mpdAccessMutation {
	return mpdAccessMutation{MediaVersion: 1, Published: &published, AccessMode: legacyLinkOnly,
		OwnerStaffID: syntheticLegacyOwner, TenantID: a.cfg.TenantID, VimeoVideoID: syntheticLegacyVimeo, SourcePrivacy: "unlisted"}
}

func readLegacyResponse(t *testing.T, w *httptest.ResponseRecorder, want int) MPDMetadata {
	t.Helper()
	if w.Code != want {
		t.Fatalf("publication returned %d, want %d: %s", w.Code, want, w.Body.String())
	}
	var m MPDMetadata
	if want == 200 {
		if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func renewLegacy(h *Handler, token string) *httptest.ResponseRecorder {
	w, _ := renewWithFingerprint(h, token)
	return w
}

func renewWithFingerprint(h *Handler, token string) (*httptest.ResponseRecorder, string) {
	router := chi.NewRouter()
	router.With(h.MPDPublicAccess).Get("/api/watch/{shareToken}/renew", h.RenewWatchMedia)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/watch/"+token+"/renew", nil)
	ctx, fingerprint := httputil.CapturePathFingerprint(r.Context())
	router.ServeHTTP(w, r.WithContext(ctx))
	return w, *fingerprint
}

func checkRenewDenial(t *testing.T, h *Handler, token string) {
	t.Helper()
	w, fingerprint := renewWithFingerprint(h, token)
	if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "videoUrl") {
		t.Fatalf("renew returned %d, want 404 with no media: %s", w.Code, w.Body.String())
	}
	if fingerprint != "" {
		t.Fatal("a denied renewal recorded a fingerprint")
	}
}

func TestMPDLegacyAdmissionAndRollback(t *testing.T) {
	db, h, a, id, original := seedLegacyLink(t)
	publish, revoke := legacyInput(a, true), legacyInput(a, false)
	const owner = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	mustExec(t, db, `UPDATE mpd_video_state SET owner_staff_id=$2 WHERE video_id=$1`, id, owner)
	publish.OwnerStaffID, revoke.OwnerStaffID = strings.ToUpper(owner), strings.ToUpper(owner)
	for _, c := range []struct {
		name   string
		change func(*mpdAccessMutation)
		want   int
	}{
		{"unknown mode", func(r *mpdAccessMutation) { r.AccessMode = "link_only" }, 400},
		{"protected mode carrying legacy proof", func(r *mpdAccessMutation) { r.AccessMode = passwordRequired }, 400},
		{"password or unknown privacy", func(r *mpdAccessMutation) { r.SourcePrivacy = "password" }, 400},
		{"empty privacy", func(r *mpdAccessMutation) { r.SourcePrivacy = "" }, 400},
		{"wrong owner", func(r *mpdAccessMutation) { r.OwnerStaffID = a.cfg.TenantID }, 409},
		{"wrong tenant", func(r *mpdAccessMutation) { r.TenantID = syntheticLegacyOwner }, 409},
		{"unrelated provenance", func(r *mpdAccessMutation) { r.VimeoVideoID = "100002" }, 409},
		{"wrong version", func(r *mpdAccessMutation) { r.MediaVersion = 2 }, 409},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := publish
			c.change(&req)
			readLegacyResponse(t, legacyRequest(a, id, req, "1", "publish", syntheticLegacyOperator), c.want)
		})
	}
	readLegacyResponse(t, legacyRequest(a, id, publish, "1", "publish", ""), 401)
	readLegacyResponse(t, legacyRequest(a, id, publish, "1", "publish", strings.Repeat("s", 32)), 401)
	mustExec(t, db, `UPDATE videos SET share_password='synthetic-protected' WHERE id=$1`, id)
	readLegacyResponse(t, legacyRequest(a, id, publish, "1", "publish", syntheticLegacyOperator), 409)
	mustExec(t, db, `UPDATE videos SET share_password=NULL WHERE id=$1`, id)

	// An ambiguous older publish cannot land after a newer rollback acknowledges an unpublished row.
	revoke.SourcePrivacy = "private"
	readLegacyResponse(t, legacyRequest(a, id, revoke, "2", "early-revoke", syntheticLegacyOperator), 200)
	readLegacyResponse(t, legacyRequest(a, id, publish, "1", "publish", syntheticLegacyOperator), 409)
	checkRenewDenial(t, h, original)

	first := readLegacyResponse(t, legacyRequest(a, id, publish, "3", "publish", syntheticLegacyOperator), 200)
	if first.AccessMode != legacyLinkOnly || first.PasswordProtected || !first.Published || first.MediaVersion != 1 ||
		first.OwnerStaffID != owner || first.TenantID != a.cfg.TenantID || first.WatchURL == nil || first.EmbedURL == nil {
		t.Fatalf("publication did not confirm the exact grant: %+v", first)
	}
	token := strings.TrimPrefix(*first.EmbedURL, h.baseURL+"/embed/")
	if token == original {
		t.Fatal("publication reused the import token")
	}
	checkRenewDenial(t, h, original)
	page := withURLParam(httptest.NewRequest(http.MethodGet, "/watch/"+token, nil), "shareToken", token)
	watch := httptest.NewRecorder()
	h.MPDPublicAccess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !legacyLinkRequest(r.Context()) {
			t.Error("legacy watch could send an ordinary email or webhook")
		}
		w.WriteHeader(204)
	})).ServeHTTP(watch, page)
	if watch.Code != 204 {
		t.Fatalf("admitted watch did not reach the page handler: %d", watch.Code)
	}
	if m := metadataRead(a, id); m["accessMode"] != legacyLinkOnly || m["passwordProtected"] != false || m["watchUrl"] != *first.WatchURL {
		t.Fatalf("metadata did not confirm publication: %v", m)
	}
	retry := readLegacyResponse(t, legacyRequest(a, id, publish, "3", "publish", syntheticLegacyOperator), 200)
	if retry.WatchURL == nil || *retry.WatchURL != *first.WatchURL {
		t.Fatal("idempotent publication minted another token")
	}
	store := &expiryStorage{mockStorage: &mockStorage{}}
	h.storage = store
	mustExec(t, db, `UPDATE videos SET transcript_key='synthetic.vtt' WHERE id=$1`, id)
	outboxCount := func() int {
		t.Helper()
		var count int
		if err := db.QueryRow(context.Background(), `SELECT count(*) FROM mpd_event_outbox WHERE video_id=$1`, id).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	eventsBefore := outboxCount()
	h.storage = &mockStorage{downloadErr: errors.New("synthetic signing failure")}
	failed, failureFingerprint := renewWithFingerprint(h, token)
	if failed.Code != 503 || failureFingerprint != "" {
		t.Fatalf("failed signer returned status %d and fingerprint %q", failed.Code, failureFingerprint)
	}
	h.storage = store
	w, fingerprint := renewWithFingerprint(h, token)
	digest := sha256.Sum256([]byte(token))
	if fingerprint != hex.EncodeToString(digest[:16]) {
		t.Fatal("the admitted renewal did not produce the operator fingerprint")
	}
	var media struct {
		Version    int    `json:"mediaVersion"`
		Video      string `json:"videoUrl"`
		Transcript string `json:"transcriptUrl"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &media) != nil ||
		media.Version != 1 || media.Video == "" || media.Transcript == "" ||
		w.Header().Get("Cache-Control") != "no-store" || len(store.expiries) != 2 ||
		store.expiries[0] != 5*time.Minute || store.expiries[1] != 5*time.Minute {
		t.Fatalf("renewal did not return five-minute media for the exact version: %d %s", w.Code, w.Body.String())
	}
	if exists(t, db, `SELECT 1 FROM video_views WHERE video_id=$1`, id) ||
		exists(t, db, `SELECT 1 FROM mpd_playback_sessions WHERE video_id=$1`, id) || outboxCount() != eventsBefore {
		t.Fatal("renewal registered a watch or emitted an event")
	}

	dead := readLegacyResponse(t, legacyRequest(a, id, revoke, "4", "revoke", syntheticLegacyOperator), 200)
	if dead.AccessMode != "" || dead.Published || dead.WatchURL != nil || dead.EmbedURL != nil {
		t.Fatalf("revoke returned live metadata: %+v", dead)
	}
	revokeRetry := readLegacyResponse(t, legacyRequest(a, id, revoke, "4", "revoke", syntheticLegacyOperator), 200)
	if revokeRetry.Published || revokeRetry.WatchURL != nil {
		t.Fatal("retry did not return the revoke receipt")
	}
	checkRenewDenial(t, h, token)
	readLegacyResponse(t, legacyRequest(a, id, publish, "5", "publish", syntheticLegacyOperator), 409)
	second := readLegacyResponse(t, legacyRequest(a, id, publish, "5", "publish-again", syntheticLegacyOperator), 200)
	if second.WatchURL == nil || *second.WatchURL == *first.WatchURL {
		t.Fatal("republish reused a revoked token")
	}
	checkRenewDenial(t, h, token)
}

func TestMPDLegacyRenewalDenials(t *testing.T) {
	for _, c := range []struct {
		name string
		sql  string
	}{
		{"unrelated token", ""},
		{"wrong tenant", `UPDATE mpd_video_state SET legacy_link_tenant=gen_random_uuid() WHERE video_id=$1`},
		{"wrong version", `UPDATE mpd_video_state SET legacy_link_version=legacy_link_version+1 WHERE video_id=$1`},
		{"unpublished", ""},
		{"expired", `UPDATE videos SET share_expires_at=now()+interval '1 second' WHERE id=$1`},
		{"expired by staff", `UPDATE videos SET share_expires_at=now() WHERE id=$1`},
		{"deleted", `UPDATE videos SET status='deleted' WHERE id=$1`},
		{"media changed", `UPDATE videos SET status='processing' WHERE id=$1`},
		{"password added", `UPDATE videos SET share_password='synthetic-protected' WHERE id=$1`},
		{"email gate added", `UPDATE videos SET email_gate_enabled=true WHERE id=$1`},
	} {
		t.Run(c.name, func(t *testing.T) {
			db, h, a, id, original := seedLegacyLink(t)
			checkRenewDenial(t, h, original)
			if c.name == "unpublished" {
				return
			}
			m := readLegacyResponse(t, legacyRequest(a, id, legacyInput(a, true), "1", "publish", syntheticLegacyOperator), 200)
			if m.EmbedURL == nil {
				t.Fatal("missing embed URL")
			}
			token := strings.TrimPrefix(*m.EmbedURL, h.baseURL+"/embed/")
			if c.sql == "" {
				token = "unrelatedsynthetic"
			} else {
				mustExec(t, db, c.sql, id)
			}
			if c.name == "expired" {
				time.Sleep(time.Second)
				if !exists(t, db, `SELECT 1 FROM videos WHERE id=$1 AND share_token=$2 AND share_expires_at<now()`, id, token) {
					t.Fatal("expired fixture lost its token before expiry")
				}
				if m := metadataRead(a, id); m["published"] != false || m["watchUrl"] != nil || m["accessMode"] != nil {
					t.Fatalf("expired grant appears published: %v", m)
				}
			}
			checkRenewDenial(t, h, token)
			if c.name == "expired" || c.name == "expired by staff" {
				mustExec(t, db, `UPDATE videos SET share_expires_at=NULL WHERE id=$1`, id)
				checkRenewDenial(t, h, token)
			}
			if c.name == "media changed" {
				mustExec(t, db, `UPDATE videos SET status='ready' WHERE id=$1`, id)
				if m := metadataRead(a, id); m["published"] != false || m["accessMode"] != nil {
					t.Fatalf("failed edit restored the grant: %v", m)
				}
				next := legacyInput(a, true)
				next.MediaVersion = 2
				readLegacyResponse(t, legacyRequest(a, id, next, "2", "new-version", syntheticLegacyOperator), 409)
				revoke := legacyInput(a, false)
				revoke.MediaVersion, revoke.SourcePrivacy = 2, ""
				readLegacyResponse(t, legacyRequest(a, id, revoke, "2", "revoke-new-version", syntheticLegacyOperator), 200)
			}
		})
	}
}

func TestMPDLegacySchemaRollbackRetiresActiveLink(t *testing.T) {
	db, _, a, id, _ := seedLegacyLink(t)
	m := readLegacyResponse(t, legacyRequest(a, id, legacyInput(a, true), "1", "publish", syntheticLegacyOperator), 200)
	if m.EmbedURL == nil {
		t.Fatal("missing embed URL")
	}
	token := strings.TrimPrefix(*m.EmbedURL, a.h.baseURL+"/embed/")
	script, err := migrations.FS.ReadFile("000086_mpd_legacy_link_access.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, string(script))
	if !exists(t, db, `SELECT 1 FROM mpd_video_state s JOIN videos v ON v.id=s.video_id
		WHERE s.video_id=$1 AND NOT s.published AND v.share_token<>$2`, id, token) {
		t.Fatal("rollback left a link open under the previous schema")
	}
}

func TestMPDLegacyThumbnailCompletesAPendingPreReleaseUpload(t *testing.T) {
	db, h, a, id, token := seedLegacyLink(t)
	var owner string
	if err := db.QueryRow(context.Background(), `SELECT user_id FROM videos WHERE id=$1`, id).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	oldKey := replacementFileKey(thumbnailFileKey(owner, token), ".jpg")
	if err := recordReplacementAttempt(context.Background(), db, oldKey); err != nil {
		t.Fatal(err)
	}
	h.storage = newMemStorage(map[string]string{oldKey: "synthetic jpeg"})
	body, _ := json.Marshal(map[string]any{"thumbnailKey": oldKey, "mediaVersion": 1})
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(body)))
	ctx := auth.ContextWithOrg(auth.ContextWithUserID(r.Context(), owner), a.cfg.WorkspaceID, "admin")
	w := httptest.NewRecorder()
	h.CompleteThumbnail(w, withURLParam(r.WithContext(ctx), "id", id))
	if w.Code != http.StatusNoContent {
		t.Fatalf("pre-release upload could not complete: %d %s", w.Code, w.Body.String())
	}
}

func TestMPDOrdinaryPublicationCannotGrantLegacyMode(t *testing.T) {
	db, h, a, id, token := seedLegacyLink(t)
	w := adapterRequest(a, id, "publication", `{"mediaVersion":1,"published":true}`, "1", "ordinary")
	readLegacyResponse(t, w, 409)
	// An older binary with its guard off could already have set this flag.
	mustExec(t, db, `UPDATE mpd_video_state SET published=true WHERE video_id=$1`, id)
	if m := metadataRead(a, id); m["accessMode"] != nil || m["watchUrl"] != nil || m["embedUrl"] != nil {
		t.Fatal("metadata advertised a passwordless recording without a grant")
	}
	checkRenewDenial(t, h, token)
	if !exists(t, db, `SELECT 1 FROM mpd_video_state WHERE video_id=$1 AND access_mode='password_required'`, id) {
		t.Fatal("recording did not retain the default policy")
	}
}

func TestMPDLegacyImportIsHiddenFromListAndSearch(t *testing.T) {
	db, h, a, id, _ := seedLegacyLink(t)
	readLegacyResponse(t, legacyRequest(a, id, legacyInput(a, true), "1", "publish", syntheticLegacyOperator), 200)
	var owner string
	if err := db.QueryRow(context.Background(), `SELECT user_id FROM videos WHERE id=$1`, id).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	ctx := auth.ContextWithOrg(auth.ContextWithUserID(context.Background(), owner), a.cfg.WorkspaceID, "admin")
	for _, path := range []string{"/api/videos", "/api/videos?q=Synthetic"} {
		r := httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
		w := httptest.NewRecorder()
		h.List(w, r)
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != "[]" {
			t.Fatalf("list exposed the import: %d %s", w.Code, w.Body.String())
		}
	}

	dashboard := httptest.NewRecorder()
	h.AnalyticsDashboard(dashboard, httptest.NewRequest(http.MethodGet, "/api/analytics/dashboard", nil).WithContext(ctx))
	var result dashboardResponse
	if dashboard.Code != 200 || json.Unmarshal(dashboard.Body.Bytes(), &result) != nil || len(result.TopVideos) != 0 {
		t.Fatalf("dashboard exposed the import: %d %s", dashboard.Code, dashboard.Body.String())
	}

	playlist := mustID(t, db, `INSERT INTO playlists(user_id,title,share_token,is_shared)
		VALUES($1,'Synthetic playlist','synthetic-playlist',true) RETURNING id`, owner)
	other := mustID(t, db, `INSERT INTO videos(user_id,organization_id,title,file_key,share_token,status,share_password)
		VALUES($1,$2,'Protected control','synthetic.mp4','synthetic-protected','ready','synthetic-hash') RETURNING id`, owner, a.cfg.WorkspaceID)
	mustExec(t, db, `UPDATE mpd_video_state SET published=true WHERE video_id=$1`, other)
	mustExec(t, db, `INSERT INTO playlist_videos(playlist_id,video_id,position) VALUES($1,$2,0),($1,$3,1)`, playlist, other, id)
	router := chi.NewRouter()
	router.With(h.MPDPublicAccess).Get("/watch/playlist/{shareToken}", func(w http.ResponseWriter, r *http.Request) {
		videos, err := h.loadPlaylistVideos(r.Context(), playlist)
		if err != nil || len(videos) != 1 || videos[0].ID != other {
			t.Fatalf("playlist did not keep only the protected control: items=%v err=%v", videos, err)
		}
		w.WriteHeader(204)
	})
	req := httptest.NewRequest(http.MethodGet, "/watch/playlist/synthetic-playlist", nil)
	req.AddCookie(&http.Cookie{Name: watchCookieName("synthetic-protected"),
		Value: signWatchCookie(h.hmacSecret, "synthetic-protected", "synthetic-hash")})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != 204 {
		t.Fatalf("hidden recording blocked the rest of the playlist: %d %s", w.Code, w.Body.String())
	}
}
