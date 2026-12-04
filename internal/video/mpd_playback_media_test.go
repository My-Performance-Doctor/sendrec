package video

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func playbackRequest(a *MPDAdapter, id, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/integrations/mpd/videos/"+id+"/playback", strings.NewReader(body))
	r = withURLParam(r, "videoId", id)
	r.Header.Set("Authorization", "Bearer "+strings.Repeat("s", 32))
	w := httptest.NewRecorder()
	a.Authenticate(http.HandlerFunc(a.PlaybackMedia)).ServeHTTP(w, r)
	return w
}

// seedPlayableRecording is a ready, normalized, protected and published recording
// with a poster and captions.
func seedPlayableRecording(t *testing.T) (*MPDAdapter, string, func(string, ...any)) {
	a, id, exec, _ := seedPlayable(t)
	return a, id, exec
}

func seedPlayable(t *testing.T) (*MPDAdapter, string, func(string, ...any), *pgxpool.Pool) {
	t.Helper()
	db, _, a, id, _ := seedManagedAdapter(t)
	exec := func(sql string, args ...any) { mustExec(t, db, sql, append([]any{id}, args...)...) }
	exec(`UPDATE videos SET share_password='synthetic-hash',ios_normalized=true,content_type='video/mp4',duration=42,
		thumbnail_key='synthetic.jpg',transcript_key='synthetic.vtt' WHERE id=$1`)
	exec(`UPDATE mpd_video_state SET published=true,published_at=now() WHERE video_id=$1`)
	return a, id, exec, db
}

func TestMPDPlaybackMediaSignsPublishedMedia(t *testing.T) {
	a, id, _, db := seedPlayable(t)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(previous)

	before := time.Now().UTC()
	w := playbackRequest(a, id, `{"mediaVersion":1}`)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control %q", w.Header().Get("Cache-Control"))
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"videoId": id, "mediaVersion": 1.0, "contentType": "video/mp4", "durationSeconds": 42.0,
		"videoUrl": "https://storage.test/synthetic.mp4", "posterUrl": "https://storage.test/synthetic.jpg",
		"transcriptUrl": "https://storage.test/synthetic.vtt"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	expires, err := time.Parse(time.RFC3339, got["expiresAt"].(string))
	if err != nil || !strings.HasSuffix(got["expiresAt"].(string), "Z") || expires.After(before.Add(5*time.Minute)) || expires.Before(before.Add(4*time.Minute)) {
		t.Fatalf("expiresAt %v (%v)", got["expiresAt"], err)
	}
	if len(got) != 8 {
		t.Fatalf("unexpected fields: %v", got)
	}
	var sessions, views int
	if err := db.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM mpd_playback_sessions),(SELECT count(*) FROM video_views)`).Scan(&sessions, &views); err != nil || sessions+views != 0 {
		t.Fatalf("opened %d sessions and %d views (%v)", sessions, views, err)
	}
	if strings.Contains(logs.String(), "storage.test") || !strings.Contains(logs.String(), "video_id="+id) {
		t.Fatalf("log must name the video and no link: %s", logs.String())
	}
}

func TestMPDPlaybackMediaNullsWhatIsMissing(t *testing.T) {
	a, id, exec := seedPlayableRecording(t)
	exec(`UPDATE videos SET duration=0,thumbnail_key=NULL,transcript_key=NULL WHERE id=$1`)
	w := playbackRequest(a, id, `{"mediaVersion":1}`)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"durationSeconds", "posterUrl", "transcriptUrl"} {
		if v, ok := got[k]; !ok || v != nil {
			t.Errorf("%s = %v, want null", k, v)
		}
	}
}

func TestMPDPlaybackMediaRefusals(t *testing.T) {
	for _, c := range []struct {
		name, setup, body string
		want              int
		message           string
	}{
		{"no body", ``, ``, 400, "invalid playback request"},
		{"unknown field", ``, `{"mediaVersion":1,"extra":true}`, 400, "invalid playback request"},
		{"not ready", `UPDATE videos SET status='processing' WHERE id=$1`, `{"mediaVersion":1}`, 409, "recording not ready"},
		{"deleted", `UPDATE mpd_video_state SET deleted_at=now() WHERE video_id=$1`, `{"mediaVersion":1}`, 404, "recording unavailable"},
		{"unpublished", `UPDATE mpd_video_state SET published=false,published_at=NULL WHERE video_id=$1`, `{"mediaVersion":1}`, 409, "recording not published"},
		{"expired", `UPDATE videos SET share_expires_at=now()-interval '1 minute' WHERE id=$1`, `{"mediaVersion":1}`, 409, "recording link expired"},
		{"stale media", ``, `{"mediaVersion":2}`, 409, "stale media version"},
		{"not normalized", `UPDATE videos SET ios_normalized=false WHERE id=$1`, `{"mediaVersion":1}`, 409, "recording not normalized"},
		{"not mp4", `UPDATE videos SET content_type='video/webm' WHERE id=$1`, `{"mediaVersion":1}`, 409, "recording not normalized"},
		// Removing the password takes the recording down, as it does the patient link.
		{"password removed", `UPDATE videos SET share_password=NULL WHERE id=$1`, `{"mediaVersion":1}`, 409, "recording not published"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, id, exec := seedPlayableRecording(t)
			if c.setup != "" {
				exec(c.setup)
			}
			w := playbackRequest(a, id, c.body)
			if w.Code != c.want || !strings.Contains(w.Body.String(), `"error":"`+c.message+`"`) {
				t.Fatalf("%d %s, want %d %q", w.Code, w.Body.String(), c.want, c.message)
			}
			if strings.Contains(w.Body.String(), "storage.test") {
				t.Fatal("refusal carried a link")
			}
		})
	}
}

func TestMPDPlaybackMediaStaysInItsWorkspace(t *testing.T) {
	a, id, _ := seedPlayableRecording(t)
	for name, adapter := range map[string]*MPDAdapter{
		"other tenant":    a.h.MPDAdapter(MPDServiceConfig{Enabled: true, WorkspaceID: a.cfg.WorkspaceID, TenantID: "44444444-4444-4444-8444-444444444444", TokenHashes: a.cfg.TokenHashes}),
		"other workspace": a.h.MPDAdapter(MPDServiceConfig{Enabled: true, WorkspaceID: "55555555-5555-4555-8555-555555555555", TenantID: a.cfg.TenantID, TokenHashes: a.cfg.TokenHashes}),
	} {
		if w := playbackRequest(adapter, id, `{"mediaVersion":1}`); w.Code != 404 {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if w := playbackRequest(a, "66666666-6666-4666-8666-666666666666", `{"mediaVersion":1}`); w.Code != 404 {
		t.Fatalf("unknown video: %d %s", w.Code, w.Body.String())
	}
	r := httptest.NewRequest("POST", "/api/integrations/mpd/videos/"+id+"/playback", strings.NewReader(`{"mediaVersion":1}`))
	r = withURLParam(r, "videoId", id)
	w := httptest.NewRecorder()
	a.Authenticate(http.HandlerFunc(a.PlaybackMedia)).ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatalf("no credential: %d", w.Code)
	}
}
