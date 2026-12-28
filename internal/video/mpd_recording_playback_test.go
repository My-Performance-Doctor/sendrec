package video

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/sendrec/sendrec/internal/auth"
	"github.com/sendrec/sendrec/internal/mpd"
)

// playbackStore lets the workers read the bytes accepted by the synthetic PUT.
// The standalone client drill deliberately refuses that download.
type playbackStore struct{ *recordingHTTPStorage }

// DownloadToFile supplies each background job with its own copy of the upload.
func (s playbackStore) DownloadToFile(ctx context.Context, key, path string) error {
	return s.memStorage.DownloadToFile(ctx, key, path)
}

// TestMPDRecordingPlayback follows one upload through the real handlers, database
// and background conversion. Identity and object storage stay in process.
func TestMPDRecordingPlayback(t *testing.T) {
	if os.Getenv("CI") != "" && os.Getenv("TEST_DATABASE_URL") == "" {
		t.Fatal("the playback check requires PostgreSQL in CI")
	}
	t.Setenv("TRANSCRIPTION_ENABLED", "false")
	t.Run("MP4", func(t *testing.T) { checkPrivatePlayback(t, "mp4", 1) })
	t.Run("WebM", func(t *testing.T) { checkPrivatePlayback(t, "webm", 2) })
}

// checkPrivatePlayback downloads the published version and then revokes access.
func checkPrivatePlayback(t *testing.T, format string, channels int) {
	t.Helper()
	db := accountDB(t)
	source := playbackFixture(t, format, channels)
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}

	_, user, org := seedManagedLifecycle(t, db, "ready")
	p := &mpd.Principal{
		UserID: user, OrganizationID: org,
		Capabilities: mpd.Capabilities{Record: true, Read: true, ManageOwn: true},
	}
	err = db.QueryRow(t.Context(), "SELECT staff_id,tenant_id FROM mpd_external_identities WHERE user_id=$1 AND organization_id=$2", user, org).Scan(&p.StaffID, &p.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := auth.ContextWithOrg(auth.ContextWithUserID(t.Context(), user), org, p.Capabilities.Role())
	ctx = mpd.ContextWithPrincipal(ctx, p)
	store := playbackStore{&recordingHTTPStorage{
		memStorage: newMemStorage(map[string]string{}), origin: "https://objects.test",
		types: map[string]string{}, grants: map[string]recordingObjectGrant{},
	}}
	objects := chi.NewRouter()
	objects.Handle("/objects/{proof}", store)
	h := NewHandler(db, store, "https://sendrec.example.test", 1<<20, 0, 0, 0, randomProof(), true)
	h.BoundMPDMediaURLs()
	adapter := h.MPDAdapter(MPDServiceConfig{
		Enabled: true, WorkspaceID: org, TenantID: p.TenantID,
		TokenHashes: syntheticTokenHashes(), ProcessingProgress: true,
	})

	create := httptest.NewRecorder()
	contentType := "video/" + format
	body := fmt.Sprintf(`{"duration":2,"contentType":%q,"fileSize":%d}`, contentType, len(data))
	h.Create(create, httptest.NewRequestWithContext(ctx, "POST", "/api/videos", strings.NewReader(body)))
	var video createResponse
	if create.Code != 201 || json.Unmarshal(create.Body.Bytes(), &video) != nil || video.ID == "" ||
		!video.Managed || video.Published || video.MediaVersion != 1 || !strings.HasPrefix(video.UploadURL, store.origin+"/objects/") {
		t.Fatalf("create private upload: status %d", create.Code)
	}
	put := httptest.NewRequest("PUT", video.UploadURL, bytes.NewReader(data))
	put.Header.Set("Content-Type", contentType)
	for name, value := range video.UploadHeaders {
		put.Header.Set(name, value)
	}
	uploaded := httptest.NewRecorder()
	objects.ServeHTTP(uploaded, put)
	if uploaded.Code != 204 {
		t.Fatalf("upload: status %d", uploaded.Code)
	}

	finish := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(ctx, "PATCH", "/api/videos/"+video.ID, strings.NewReader(`{"status":"ready"}`))
	h.Update(finish, withURLParam(req, "id", video.ID))
	if finish.Code != 204 {
		t.Fatalf("finalize: status %d", finish.Code)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		info := metadataRead(adapter, video.ID)
		if info["videoId"] != video.ID || info["mediaVersion"] != float64(1) || info["published"] != false {
			t.Fatal("conversion lost the private recording or changed its version")
		}
		processing, _ := info["processing"].(map[string]any)
		conversion, _ := processing["conversion"].(map[string]any)
		if conversion["state"] == "done" {
			break
		}
		if (conversion["state"] != "pending" && conversion["state"] != "running") || time.Now().After(deadline) {
			t.Fatalf("conversion did not finish: %v", conversion["state"])
		}
		time.Sleep(50 * time.Millisecond)
	}

	assertPrivate := func() {
		t.Helper()
		if w := playbackRequest(adapter, video.ID, `{"mediaVersion":1}`); w.Code != 409 || bytes.Contains(w.Body.Bytes(), []byte("videoUrl")) {
			t.Fatalf("private playback: status %d", w.Code)
		}
	}
	protected := fmt.Sprintf(`{"mediaVersion":1,"password":%q}`, randomProof())
	if w := adapterRequest(adapter, video.ID, "password", protected, "1", "protect"); w.Code != 200 {
		t.Fatalf("protect: status %d", w.Code)
	}
	assertPrivate()
	if w := adapterRequest(adapter, video.ID, "publication", `{"mediaVersion":1,"published":true}`, "2", "publish"); w.Code != 200 {
		t.Fatalf("publish: status %d", w.Code)
	}
	token := mintToken(t, adapter, video.ID)
	redirect := stableGet(adapter, token)
	assertStableHeaders(t, redirect)
	if redirect.Code != 302 || !strings.HasPrefix(redirect.Header().Get("Location"), store.origin+"/objects/") {
		t.Fatalf("play: status %d", redirect.Code)
	}
	download := httptest.NewRecorder()
	objects.ServeHTTP(download, httptest.NewRequest("GET", redirect.Header().Get("Location"), nil))
	if download.Code != 200 {
		t.Fatalf("fetch converted recording: status %d", download.Code)
	}
	if got := download.Header().Get("Cache-Control"); got != "private, no-store" {
		t.Fatalf("private playback cache policy: %q", got)
	}
	file := t.TempDir() + "/delivered.mp4"
	if err := os.WriteFile(file, download.Body.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	checkPlaybackQuality(t, source, file, channels)

	// Unpublishing must stop the stable URL issuing new object links. It
	// cannot recall the short-lived object link already given to a player.
	if w := adapterRequest(adapter, video.ID, "publication", `{"mediaVersion":1,"published":false}`, "3", "unpublish"); w.Code != 200 {
		t.Fatalf("unpublish: status %d", w.Code)
	}
	denied := stableGet(adapter, token)
	if denied.Code != 404 || denied.Header().Get("Location") != "" || denied.Body.String() != mpdStableNotFound {
		t.Fatalf("revoked playback: status %d", denied.Code)
	}
	assertStableHeaders(t, denied)
	assertPrivate()
}
