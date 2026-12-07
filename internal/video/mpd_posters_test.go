package video

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	objectstore "github.com/sendrec/sendrec/internal/storage"
)

const posterBatchPath = "/api/integrations/mpd/videos/posters"

func requestPosters(t *testing.T, a *MPDAdapter, targets []mpdPosterTarget) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string][]mpdPosterTarget{"videos": targets})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, posterBatchPath, bytes.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+strings.Repeat("s", 32))
	w := httptest.NewRecorder()
	a.Authenticate(http.HandlerFunc(a.Posters)).ServeHTTP(w, r)
	return w
}

type posterBatchDB struct {
	pgx.Tx
	queries int
}

func (db *posterBatchDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	db.queries++
	return db.Tx.Query(ctx, query, args...)
}

func TestMPDPostersSignsOnlyPlayableThumbnailsInOneRead(t *testing.T) {
	a, allowed, _, db := seedPlayable(t)
	clone := func() string {
		t.Helper()
		id := mustID(t, db, `INSERT INTO videos(user_id,organization_id,title,file_key,share_token,status,
			share_password,ios_normalized,content_type,duration,thumbnail_key,transcript_key)
			SELECT user_id,organization_id,title,file_key,substr(replace(gen_random_uuid()::text,'-',''),1,16),
			 status,share_password,ios_normalized,content_type,duration,thumbnail_key,transcript_key
			FROM videos WHERE id=$1 RETURNING id`, allowed)
		mustExec(t, db, `UPDATE mpd_video_state SET published=true,published_at=now() WHERE video_id=$1`, id)
		return id
	}
	targets := []mpdPosterTarget{
		{VideoID: allowed, MediaVersion: 1},
		{VideoID: strings.ToUpper(allowed), MediaVersion: 1},
		{VideoID: clone(), MediaVersion: 2},
		{VideoID: "66666666-6666-4666-8666-666666666666", MediaVersion: 1},
	}
	for _, update := range []string{
		`UPDATE mpd_video_state SET tenant_id=gen_random_uuid() WHERE video_id=$1`,
		`UPDATE videos SET status='processing' WHERE id=$1`,
		`UPDATE mpd_video_state SET published=false,published_at=NULL WHERE video_id=$1`,
		`UPDATE mpd_video_state SET deleted_at=now() WHERE video_id=$1`,
		`UPDATE videos SET thumbnail_key=NULL WHERE id=$1`,
		`UPDATE videos SET email_gate_enabled=true WHERE id=$1`,
		`UPDATE videos SET share_expires_at=now()-interval '1 minute' WHERE id=$1`,
		`UPDATE videos SET ios_normalized=false WHERE id=$1`,
	} {
		id := clone()
		mustExec(t, db, update, id)
		targets = append(targets, mpdPosterTarget{VideoID: id, MediaVersion: 1})
	}

	ctx := context.Background()
	tx, err := db.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	readOnly := &posterBatchDB{Tx: tx}
	a.h.db = readOnly
	logs := captureLogs(t)
	before := time.Now().UTC()
	w := requestPosters(t, a, targets)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || readOnly.queries != 1 {
		t.Fatalf("status %d, cache %q, queries %d", w.Code, w.Header().Get("Cache-Control"), readOnly.queries)
	}
	var payload map[string][]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil || len(payload) != 1 || len(payload["posters"]) != 1 {
		t.Fatal("expected one poster and no other response fields")
	}
	rawPoster := payload["posters"][0]
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(rawPoster, &fields); err != nil || len(fields) != 5 {
		t.Fatalf("expected five poster fields, got %d (%v)", len(fields), err)
	}
	var poster mpdPoster
	if err := json.Unmarshal(rawPoster, &poster); err != nil ||
		poster.VideoID != allowed || poster.MediaVersion != 1 || poster.DurationSeconds == nil ||
		*poster.DurationSeconds != 42 || poster.PosterURL != "https://storage.test/synthetic.jpg" ||
		poster.ExpiresAt.Before(before.Add(mpdPlaybackExpiry-time.Second)) ||
		poster.ExpiresAt.After(time.Now().Add(mpdPlaybackExpiry)) {
		t.Fatal("unexpected poster metadata or lifetime")
	}
	if signed := playbackSigner(a).durations; len(signed) != 1 || signed[0] != mpdPlaybackExpiry {
		t.Fatal("only the allowed thumbnail may be signed for five minutes")
	}
	if !strings.Contains(logs.String(), "returned=1") || strings.Contains(logs.String(), "storage.test") {
		t.Fatal("batch logs should carry counts and no media URL")
	}
}

func TestMPDPostersCapsIDsBeforeCollapsingDuplicates(t *testing.T) {
	a, id, exec := seedPlayableRecording(t)
	exec(`UPDATE videos SET duration=0 WHERE id=$1`)
	targets := make([]mpdPosterTarget, mpdPosterBatchLimit+1)
	for i := range targets {
		targets[i] = mpdPosterTarget{VideoID: id, MediaVersion: 1}
	}
	if w := requestPosters(t, a, targets); w.Code != 400 || len(playbackSigner(a).durations) != 0 {
		t.Fatalf("over limit: status %d", w.Code)
	}
	if w := requestPosters(t, a, targets[:mpdPosterBatchLimit]); w.Code != 200 ||
		len(playbackSigner(a).durations) != 1 || !strings.Contains(w.Body.String(), `"durationSeconds":null`) {
		t.Fatalf("at limit: status %d", w.Code)
	}
	targets[1].MediaVersion++
	if w := requestPosters(t, a, targets[:2]); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"posters":[]}` {
		t.Fatalf("conflicting versions: status %d", w.Code)
	}
	a.cfg.Enabled = false
	if w := requestPosters(t, a, targets[:1]); w.Code != 401 {
		t.Fatalf("service disabled: status %d", w.Code)
	}
}

func TestMPDPostersPresignNoStoreForBothRoutes(t *testing.T) {
	a, id, _ := seedPlayableRecording(t)
	storage, err := objectstore.New(context.Background(), objectstore.Config{
		Endpoint: "https://storage.example.test", Bucket: "synthetic",
		AccessKey: "synthetic-access", SecretKey: "synthetic-secret",
	})
	if err != nil {
		t.Fatal("could not create S3 signer")
	}
	a.h.storage = storage
	a.h.BoundMPDMediaURLs()

	checkOverride := func(link, want string) {
		t.Helper()
		parsed, err := url.Parse(link)
		if err != nil || parsed.Host != "storage.example.test" {
			t.Fatal("expected a link on the storage host")
		}
		query := parsed.Query()
		const key = "response-cache-control"
		if query.Get(key) != want || query.Has(key) != (want != "") {
			t.Errorf("unexpected cache override, wanted %q", want)
		}
	}

	batch := requestPosters(t, a, []mpdPosterTarget{{VideoID: id, MediaVersion: 1}})
	var posters struct{ Posters []mpdPoster }
	if batch.Code != 200 || json.Unmarshal(batch.Body.Bytes(), &posters) != nil || len(posters.Posters) != 1 {
		t.Fatalf("expected one batch poster, status %d", batch.Code)
	}
	checkOverride(posters.Posters[0].PosterURL, "private, no-store")

	detail := playbackRequest(a, id, `{"mediaVersion":1}`)
	var playback MPDPlaybackMedia
	if detail.Code != 200 || json.Unmarshal(detail.Body.Bytes(), &playback) != nil ||
		playback.PosterURL == nil || playback.TranscriptURL == nil {
		t.Fatalf("expected a playback poster and captions, status %d", detail.Code)
	}
	checkOverride(*playback.PosterURL, "private, no-store")
	checkOverride(*playback.TranscriptURL, "")

	token := strings.TrimPrefix(playback.VideoURL, a.h.baseURL+mpdStablePlaybackPath)
	redirect := stableGet(a, token)
	if redirect.Code != 302 || redirect.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected a no-store stable redirect, status %d", redirect.Code)
	}
	checkOverride(redirect.Header().Get("Location"), "")
}
