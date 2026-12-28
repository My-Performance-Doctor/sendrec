package video

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pashagolub/pgxmock/v5"
	objectstore "github.com/sendrec/sendrec/internal/storage"
)

const (
	posterBatchPath       = "/api/integrations/mpd/videos/posters"
	missingPosterID       = "6666666a-6666-4666-8666-66666666666b"
	invalidPosterResponse = `{"error":"invalid poster request"}`
	posterUnavailable     = `{"error":"media unavailable"}`
	emptyPosterBatch      = `{"posters":[]}`
)

func requestPosters(t *testing.T, a *MPDAdapter, targets []mpdPosterTarget) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string][]mpdPosterTarget{"videos": targets})
	if err != nil {
		t.Fatal(err)
	}
	return requestPosterBody(a, string(body))
}

func requestPosterBody(a *MPDAdapter, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, posterBatchPath, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+strings.Repeat("s", 32))
	w := httptest.NewRecorder()
	a.Authenticate(http.HandlerFunc(a.Posters)).ServeHTTP(w, r)
	return w
}

type posterBatchDB struct {
	pgx.Tx
	statements []string
}

func (db *posterBatchDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	db.statements = append(db.statements, query)
	return db.Tx.Query(ctx, query, args...)
}

func (db *posterBatchDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	db.statements = append(db.statements, query)
	return db.Tx.QueryRow(ctx, query, args...)
}

func (db *posterBatchDB) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	db.statements = append(db.statements, query)
	return db.Tx.Exec(ctx, query, args...)
}

func TestMPDPostersSignsOnlyPlayableThumbnailsInOneRead(t *testing.T) {
	a, source, _, db := seedPlayable(t)
	clone := func(id string) string {
		t.Helper()
		mustExec(t, db, `INSERT INTO videos(id,user_id,organization_id,title,file_key,share_token,status,
			share_password,ios_normalized,content_type,duration,thumbnail_key,transcript_key)
			SELECT $2,user_id,organization_id,title,file_key,substr(replace(gen_random_uuid()::text,'-',''),1,16),
			 status,share_password,ios_normalized,content_type,duration,thumbnail_key,transcript_key
			FROM videos WHERE id=$1`, source, id)
		mustExec(t, db, `UPDATE mpd_video_state SET published=true,published_at=now() WHERE video_id=$1`, id)
		return id
	}
	const allowed = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	clone(allowed)
	targets := []mpdPosterTarget{
		{VideoID: strings.ToUpper(allowed), MediaVersion: 1},
		{VideoID: source, MediaVersion: 2},
	}
	for i, update := range []string{
		`UPDATE mpd_video_state SET tenant_id=gen_random_uuid() WHERE video_id=$1`,
		`UPDATE videos SET status='processing' WHERE id=$1`,
		`UPDATE mpd_video_state SET published=false,published_at=NULL WHERE video_id=$1`,
		`UPDATE mpd_video_state SET deleted_at=now() WHERE video_id=$1`,
		`UPDATE videos SET thumbnail_key=NULL WHERE id=$1`,
		`UPDATE videos SET email_gate_enabled=true WHERE id=$1`,
		`UPDATE videos SET share_expires_at=now()-interval '1 minute' WHERE id=$1`,
		`UPDATE videos SET ios_normalized=false WHERE id=$1`,
	} {
		id := clone(fmt.Sprintf("bbbbbbbb-bbbb-4bbb-8bbb-%012x", i))
		mustExec(t, db, update, id)
		targets = append(targets, mpdPosterTarget{VideoID: id, MediaVersion: 1})
	}
	for i := len(targets); i < 50; i++ {
		targets = append(targets, mpdPosterTarget{VideoID: fmt.Sprintf("cccccccc-cccc-4ccc-8ccc-%012x", i), MediaVersion: 1})
	}

	ctx := context.Background()
	tx, err := db.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	readOnly := &posterBatchDB{Tx: tx}
	a.h.db = readOnly
	before := time.Now().UTC()
	w := requestPosters(t, a, targets)
	if len(readOnly.statements) != 1 || !strings.HasPrefix(strings.ToUpper(strings.TrimSpace(readOnly.statements[0])), "SELECT ") {
		t.Fatalf("50-item batch executed %d statements, want one SELECT: %q", len(readOnly.statements), readOnly.statements)
	}
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d, cache %q, body %s", w.Code, w.Header().Get("Cache-Control"), w.Body.String())
	}
	var payload map[string][]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil || len(payload) != 1 || len(payload["posters"]) != 1 {
		t.Fatalf("expected one poster and no other response fields: %s", w.Body.String())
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
		t.Fatalf("unexpected poster metadata or lifetime: %s", rawPoster)
	}
	if signed := playbackSigner(a).durations; len(signed) != 1 || signed[0] != mpdPlaybackExpiry {
		t.Fatal("only the allowed thumbnail may be signed for five minutes")
	}
}

func TestMPDPostersOmitsOutOfScopeRecordingsLikeMissing(t *testing.T) {
	a, id, _, db := seedPlayable(t)
	checkOmitted := func(t *testing.T, a *MPDAdapter) {
		t.Helper()
		for _, target := range []string{missingPosterID, id} {
			w := requestPosters(t, a, []mpdPosterTarget{{VideoID: target, MediaVersion: 1}})
			if w.Code != 200 || strings.TrimSpace(w.Body.String()) != emptyPosterBatch {
				t.Fatalf("got %d %s, want 200 %s", w.Code, strings.TrimSpace(w.Body.String()), emptyPosterBatch)
			}
		}
		if n := len(playbackSigner(a).durations); n != 0 {
			t.Fatalf("signed %d posters for omitted recordings", n)
		}
	}

	// The recording keeps its original tenant when its workspace is rebound.
	mustExec(t, db, `UPDATE mpd_managed_workspaces SET tenant_id=gen_random_uuid() WHERE organization_id=$1`, a.cfg.WorkspaceID)
	t.Run("workspace moved to another tenant", func(t *testing.T) { checkOmitted(t, a) })

	// A tenant can have one managed workspace. Bind a different workspace to
	// the original tenant and leave the recording in its original workspace.
	otherWorkspace := mustID(t, db, `INSERT INTO organizations(name,slug) VALUES('Other synthetic workspace','other-synthetic') RETURNING id`)
	mustExec(t, db, `INSERT INTO mpd_managed_workspaces(organization_id,tenant_id,issuer,enabled,seat_limit)
		VALUES($1,$2,'https://issuer.example.test',true,10)`, otherWorkspace, a.cfg.TenantID)
	cfg := a.cfg
	cfg.WorkspaceID = otherWorkspace
	t.Run("same tenant other workspace", func(t *testing.T) { checkOmitted(t, a.h.MPDAdapter(cfg)) })
}

func TestMPDPostersLookupFailure(t *testing.T) {
	db, err := pgxmock.NewPool()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := MPDServiceConfig{Enabled: true, TokenHashes: syntheticTokenHashes(),
		WorkspaceID: "55555555-5555-4555-8555-555555555555", TenantID: "44444444-4444-4444-8444-444444444444"}
	signer := &recordingSigner{}
	a := (&Handler{db: db, storage: signer}).MPDAdapter(cfg)
	db.ExpectQuery("SELECT").WithArgs([]string{missingPosterID}, cfg.TenantID, cfg.WorkspaceID).
		WillReturnError(errors.New("synthetic connection failure"))

	w := requestPosters(t, a, []mpdPosterTarget{{VideoID: missingPosterID, MediaVersion: 1}})
	if w.Code != 503 || strings.TrimSpace(w.Body.String()) != posterUnavailable || len(signer.durations) != 0 {
		t.Fatalf("got %d %s and %d signing calls, want 503 %s and no signing", w.Code, strings.TrimSpace(w.Body.String()), len(signer.durations), posterUnavailable)
	}
	if err := db.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestMPDPostersSigningFailure(t *testing.T) {
	a, id, _ := seedPlayableRecording(t)
	signer := playbackSigner(a)
	signer.failKey = "synthetic.jpg"
	w := requestPosters(t, a, []mpdPosterTarget{{VideoID: id, MediaVersion: 1}})
	if w.Code != 503 || strings.TrimSpace(w.Body.String()) != posterUnavailable || len(signer.durations) != 1 {
		t.Fatalf("got %d %s and %d signing calls, want 503 %s after a signing attempt", w.Code, strings.TrimSpace(w.Body.String()), len(signer.durations), posterUnavailable)
	}
}

func TestMPDPostersBodyValidation(t *testing.T) {
	a, _, _ := seedPlayableRecording(t)
	const target = `{"videoId":"` + missingPosterID + `","mediaVersion":1}`
	const valid = `{"videos":[` + target + `]}`
	const bodyLimit = 8 * 1024
	for _, c := range []struct {
		name, body string
		status     int
		want       string
	}{
		{"no body", "", 400, invalidPosterResponse},
		{"malformed JSON", `{"videos":[`, 400, invalidPosterResponse},
		{"wrong top-level type", `[` + target + `]`, 400, invalidPosterResponse},
		{"missing videos", `{}`, 400, invalidPosterResponse},
		{"null videos", `{"videos":null}`, 400, invalidPosterResponse},
		{"empty list", `{"videos":[]}`, 400, invalidPosterResponse},
		{"unknown body field", `{"videos":[` + target + `],"extra":true}`, 400, invalidPosterResponse},
		{"unknown entry field", `{"videos":[{"videoId":"` + missingPosterID + `","mediaVersion":1,"extra":true}]}`, 400, invalidPosterResponse},
		{"wrong version type", `{"videos":[{"videoId":"` + missingPosterID + `","mediaVersion":"1","mediaVersion":1}]}`, 400, invalidPosterResponse},
		{"zero version", `{"videos":[{"videoId":"` + missingPosterID + `","mediaVersion":0}]}`, 400, invalidPosterResponse},
		{"non-UUID ID", `{"videos":[{"videoId":"synthetic-id","mediaVersion":1}]}`, 400, invalidPosterResponse},
		{"too many entries", `{"videos":[` + strings.Repeat(target+",", 50) + target + `]}`, 400, invalidPosterResponse},
		{"trailing JSON", valid + ` {}`, 400, invalidPosterResponse},
		{"at body limit", valid + strings.Repeat(" ", bodyLimit-len(valid)), 200, emptyPosterBatch},
		{"over body limit", valid + strings.Repeat(" ", bodyLimit-len(valid)+1), 400, invalidPosterResponse},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := requestPosterBody(a, c.body)
			if w.Code != c.status || strings.TrimSpace(w.Body.String()) != c.want {
				t.Fatalf("got %d %s, want %d %s", w.Code, strings.TrimSpace(w.Body.String()), c.status, c.want)
			}
		})
	}
}

func TestMPDPostersLogsOnlyCountsAndStatus(t *testing.T) {
	a, id, _ := seedPlayableRecording(t)
	logs := captureLogs(t)
	for _, c := range []struct {
		name, body, fields string
		status             int
	}{
		{"successful batch", `{"videos":[{"videoId":"` + id + `","mediaVersion":1},{"videoId":"` + missingPosterID + `","mediaVersion":1}]}`,
			"requested=2 returned=1 status=200", 200},
		{"invalid ID", `{"videos":[{"videoId":"synthetic-id","mediaVersion":1}]}`,
			"requested=1 returned=0 status=400", 400},
	} {
		t.Run(c.name, func(t *testing.T) {
			logs.Reset()
			w := requestPosterBody(a, c.body)
			_, fields, found := strings.Cut(strings.TrimSpace(logs.String()), ` msg="mpd posters" `)
			if w.Code != c.status || !found || fields != c.fields {
				t.Fatalf("got status %d and log %q, want status %d and fields %q", w.Code, logs.String(), c.status, c.fields)
			}
		})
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
	checkOverride(*playback.TranscriptURL, "private, no-store")

	token := strings.TrimPrefix(playback.VideoURL, a.h.baseURL+mpdStablePlaybackPath)
	redirect := stableGet(a, token)
	if redirect.Code != 302 || redirect.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected a no-store stable redirect, status %d", redirect.Code)
	}
	checkOverride(redirect.Header().Get("Location"), "private, no-store")
}
