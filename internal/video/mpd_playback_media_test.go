package video

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sendrec/sendrec/internal/database"
)

// recordingSigner records the lifetime it is asked to sign each key for, and
// fails for one key when told to.
type recordingSigner struct {
	ObjectStorage
	mu        sync.Mutex
	durations []time.Duration
	failKey   string
}

func (s *recordingSigner) GenerateDownloadURL(ctx context.Context, key string, expiry time.Duration) (string, error) {
	if err := s.record(key, expiry); err != nil {
		return "", err
	}
	return s.ObjectStorage.GenerateDownloadURL(ctx, key, expiry)
}

func (s *recordingSigner) GenerateDownloadURLNoStore(ctx context.Context, key string, expiry time.Duration) (string, error) {
	if err := s.record(key, expiry); err != nil {
		return "", err
	}
	return s.ObjectStorage.GenerateDownloadURLNoStore(ctx, key, expiry)
}

func (s *recordingSigner) record(key string, expiry time.Duration) error {
	s.mu.Lock()
	s.durations = append(s.durations, expiry)
	s.mu.Unlock()
	if key == s.failKey {
		return errors.New("synthetic signing failure")
	}
	return nil
}

func playbackSigner(a *MPDAdapter) *recordingSigner {
	return a.h.storage.(*recordingSigner)
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &logs
}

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
	a.h.storage = &recordingSigner{ObjectStorage: a.h.storage}
	return a, id, exec, db
}

func TestMPDPlaybackMediaSignsPublishedMedia(t *testing.T) {
	a, id, _, db := seedPlayable(t)
	logs := captureLogs(t)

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
		"posterUrl": "https://storage.test/synthetic.jpg", "transcriptUrl": "https://storage.test/synthetic.vtt"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	// videoUrl is the stable URL on this host, and expiresAt its token's expiry:
	// 15 minutes for a 42-second recording.
	token, ok := strings.CutPrefix(got["videoUrl"].(string), "https://sendrec.example.test/api/mpd/playback/")
	if !ok || !validPlaybackToken(token) {
		t.Fatalf("videoUrl %v", got["videoUrl"])
	}
	expires, err := time.Parse(time.RFC3339, got["expiresAt"].(string))
	if err != nil || !strings.HasSuffix(got["expiresAt"].(string), "Z") || expires.After(before.Add(15*time.Minute)) || expires.Before(before.Add(14*time.Minute)) {
		t.Fatalf("expiresAt %v (%v)", got["expiresAt"], err)
	}
	if len(got) != 8 {
		t.Fatalf("unexpected fields: %v", got)
	}
	if d := playbackSigner(a).durations; len(d) != 2 || d[0] != 300*time.Second || d[1] != 300*time.Second {
		t.Fatalf("signed for %v, want 300s for the poster and the captions", d)
	}
	var sessions, views int
	if err := db.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM mpd_playback_sessions),(SELECT count(*) FROM video_views)`).Scan(&sessions, &views); err != nil || sessions+views != 0 {
		t.Fatalf("opened %d sessions and %d views (%v)", sessions, views, err)
	}
	if strings.Contains(logs.String(), "storage.test") || strings.Contains(logs.String(), token) ||
		strings.Contains(logs.String(), mpdStablePlaybackPath) || !strings.Contains(logs.String(), "video_id="+id) {
		t.Fatalf("log must name the video and hold no link, token or stable URL: %s", logs.String())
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
		{"zero version", ``, `{"mediaVersion":0}`, 400, "invalid playback request"},
		{"not ready", `UPDATE videos SET status='processing' WHERE id=$1`, `{"mediaVersion":1}`, 409, "recording not ready"},
		{"deleted", `UPDATE mpd_video_state SET deleted_at=now() WHERE video_id=$1`, `{"mediaVersion":1}`, 404, "recording unavailable"},
		{"unpublished", `UPDATE mpd_video_state SET published=false,published_at=NULL WHERE video_id=$1`, `{"mediaVersion":1}`, 409, "recording not published"},
		{"expired", `UPDATE videos SET share_expires_at=now()-interval '1 minute' WHERE id=$1`, `{"mediaVersion":1}`, 409, "recording link expired"},
		{"stale media", ``, `{"mediaVersion":2}`, 409, "stale media version"},
		{"not normalized", `UPDATE videos SET ios_normalized=false WHERE id=$1`, `{"mediaVersion":1}`, 409, "recording not normalized"},
		{"not mp4", `UPDATE videos SET content_type='video/webm' WHERE id=$1`, `{"mediaVersion":1}`, 409, "recording not normalized"},
		// Removing the password also unpublishes, as it does for the patient link.
		{"password removal unpublishes", `UPDATE videos SET share_password=NULL WHERE id=$1`, `{"mediaVersion":1}`, 409, "recording not published"},
		// Published again without a password: the patient link stays closed.
		{"password required without a password", `UPDATE videos SET share_password=NULL WHERE id=$1;
			UPDATE mpd_video_state SET published=true,published_at=now() WHERE video_id=$1`, `{"mediaVersion":1}`, 409, "recording link closed"},
		// The watch page would ask for an email first, which this request cannot give.
		{"email gate", `UPDATE videos SET email_gate_enabled=true WHERE id=$1`, `{"mediaVersion":1}`, 409, "recording link closed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, id, exec := seedPlayableRecording(t)
			for _, statement := range strings.Split(c.setup, ";") {
				if statement = strings.TrimSpace(statement); statement != "" {
					exec(statement)
				}
			}
			w := playbackRequest(a, id, c.body)
			if w.Code != c.want || !strings.Contains(w.Body.String(), `"error":"`+c.message+`"`) {
				t.Fatalf("%d %s, want %d %q", w.Code, w.Body.String(), c.want, c.message)
			}
			if strings.Contains(w.Body.String(), "storage.test") {
				t.Fatal("refusal carried a link")
			}
			if len(playbackSigner(a).durations) != 0 {
				t.Fatal("signed before refusing")
			}
		})
	}
}

// Every recording the credential may not see gets the same 404 body, so the
// answer does not tell an unknown recording from someone else's.
func TestMPDPlaybackMediaStaysInItsWorkspace(t *testing.T) {
	foreignTenant := func(a *MPDAdapter) *MPDAdapter {
		return a.h.MPDAdapter(MPDServiceConfig{Enabled: true, WorkspaceID: a.cfg.WorkspaceID, TenantID: "44444444-4444-4444-8444-444444444444", TokenHashes: a.cfg.TokenHashes})
	}
	cases := []struct {
		name  string
		setup func(a *MPDAdapter, id string, exec func(string, ...any)) (*MPDAdapter, string)
	}{
		{"unknown", func(a *MPDAdapter, _ string, _ func(string, ...any)) (*MPDAdapter, string) {
			return a, "66666666-6666-4666-8666-666666666666"
		}},
		{"not a UUID", func(a *MPDAdapter, _ string, _ func(string, ...any)) (*MPDAdapter, string) {
			return a, "synthetic-share-token"
		}},
		{"other tenant", func(a *MPDAdapter, id string, _ func(string, ...any)) (*MPDAdapter, string) {
			return foreignTenant(a), id
		}},
		{"other workspace", func(a *MPDAdapter, id string, _ func(string, ...any)) (*MPDAdapter, string) {
			return a.h.MPDAdapter(MPDServiceConfig{Enabled: true, WorkspaceID: "55555555-5555-4555-8555-555555555555", TenantID: a.cfg.TenantID, TokenHashes: a.cfg.TokenHashes}), id
		}},
		{"no managed workspace binding", func(a *MPDAdapter, id string, exec func(string, ...any)) (*MPDAdapter, string) {
			exec(`UPDATE mpd_managed_workspaces SET tenant_id='77777777-7777-4777-8777-777777777777' WHERE organization_id=(SELECT organization_id FROM videos WHERE id=$1)`)
			return a, id
		}},
		{"tombstone", func(a *MPDAdapter, id string, exec func(string, ...any)) (*MPDAdapter, string) {
			exec(`UPDATE mpd_video_state SET deleted_at=now() WHERE video_id=$1`)
			return a, id
		}},
		// Scope is checked before any 409: another tenant's unpublished recording is
		// unavailable, not unpublished.
		{"other tenant, unpublished", func(a *MPDAdapter, id string, exec func(string, ...any)) (*MPDAdapter, string) {
			exec(`UPDATE mpd_video_state SET published=false,published_at=NULL WHERE video_id=$1`)
			return foreignTenant(a), id
		}},
	}
	var first string
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a, id, exec := seedPlayableRecording(t)
			adapter, target := c.setup(a, id, exec)
			w := playbackRequest(adapter, target, `{"mediaVersion":1}`)
			if w.Code != 404 {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}
			if n := len(playbackSigner(a).durations); n != 0 {
				t.Fatalf("signed %d links before refusing", n)
			}
			if first == "" {
				first = w.Body.String()
			} else if w.Body.String() != first {
				t.Fatalf("body %q differs from %q", w.Body.String(), first)
			}
		})
	}
	a, id, _ := seedPlayableRecording(t)
	r := httptest.NewRequest("POST", "/api/integrations/mpd/videos/"+id+"/playback", strings.NewReader(`{"mediaVersion":1}`))
	r = withURLParam(r, "videoId", id)
	w := httptest.NewRecorder()
	a.Authenticate(http.HandlerFunc(a.PlaybackMedia)).ServeHTTP(w, r)
	if w.Code != 401 || len(playbackSigner(a).durations) != 0 {
		t.Fatalf("no credential: %d, signed %d", w.Code, len(playbackSigner(a).durations))
	}
}

// A value in the path that is not a UUID is never logged: it could be a share token.
func TestMPDPlaybackMediaLogsOnlyAValidatedID(t *testing.T) {
	h := NewHandler(failingDB{}, &recordingSigner{}, "https://sendrec.example.test", 0, 0, 0, 0, "synthetic-hmac-key", true)
	a := h.MPDAdapter(MPDServiceConfig{Enabled: true, WorkspaceID: "55555555-5555-4555-8555-555555555555", TenantID: "44444444-4444-4444-8444-444444444444", TokenHashes: syntheticTokenHashes()})
	logs := captureLogs(t)
	for _, body := range []string{`{"mediaVersion":1}`, `{"mediaVersion":"x"}`} {
		w := playbackRequest(a, "syntheticsharetoken", body)
		if w.Code != 404 && w.Code != 400 {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
	if strings.Contains(logs.String(), "syntheticsharetoken") || strings.Count(logs.String(), "video_id="+mpdPlaybackInvalidID) != 2 {
		t.Fatalf("log must hold the placeholder, not the path: %s", logs.String())
	}
	// A rejected body is logged too, with the validated ID and no body content.
	logs.Reset()
	const id = "6666666A-6666-4666-8666-666666666666"
	if w := playbackRequest(a, id, `{"mediaVersion":1,"note":"synthetic-secret"}`); w.Code != 400 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(logs.String(), "video_id="+strings.ToLower(id)) || !strings.Contains(logs.String(), "status=400") || strings.Contains(logs.String(), "synthetic-secret") {
		t.Fatalf("rejected request log: %s", logs.String())
	}
}

// Only the canonical form reaches the database or the log, lower-cased.
func TestMPDPlaybackMediaAcceptsOnlyCanonicalUUIDs(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"canonical lower", "6666666a-6666-4666-8666-666666666666", "6666666a-6666-4666-8666-666666666666"},
		{"canonical upper", "6666666A-6666-4666-8666-66666666666B", "6666666a-6666-4666-8666-66666666666b"},
		{"unhyphenated", "6666666a666646668666666666666666", mpdPlaybackInvalidID},
		{"braces", "{6666666a-6666-4666-8666-666666666666}", mpdPlaybackInvalidID},
		{"URN", "urn:uuid:6666666a-6666-4666-8666-666666666666", mpdPlaybackInvalidID},
		{"wrong separators", "6666666a_6666-4666-8666-666666666666", mpdPlaybackInvalidID},
		{"separator moved", "6666666-a6666-4666-8666-666666666666", mpdPlaybackInvalidID},
		{"not hex", "6666666g-6666-4666-8666-666666666666", mpdPlaybackInvalidID},
		{"too short", "6666666a-6666-4666-8666-66666666666", mpdPlaybackInvalidID},
		{"too long", "6666666a-6666-4666-8666-6666666666666", mpdPlaybackInvalidID},
	} {
		t.Run(c.name, func(t *testing.T) {
			var asked []any
			h := NewHandler(noRowsDB{seen: &asked}, &recordingSigner{}, "https://sendrec.example.test", 0, 0, 0, 0, "synthetic-hmac-key", true)
			a := h.MPDAdapter(MPDServiceConfig{Enabled: true, WorkspaceID: "55555555-5555-4555-8555-555555555555", TenantID: "44444444-4444-4444-8444-444444444444", TokenHashes: syntheticTokenHashes()})
			logs := captureLogs(t)
			w := playbackRequest(a, c.in, `{"mediaVersion":1}`)
			if w.Code != 404 || strings.TrimSpace(w.Body.String()) != `{"error":"recording unavailable"}` {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}
			if !strings.Contains(logs.String(), "video_id="+c.want+" ") {
				t.Fatalf("log: %s", logs.String())
			}
			if c.want == mpdPlaybackInvalidID {
				if len(asked) != 0 || strings.Contains(logs.String(), c.in) {
					t.Fatalf("invalid ID reached the lookup (%v) or the log", asked)
				}
			} else if len(asked) == 0 || asked[0] != c.want {
				t.Fatalf("looked up %v, want %s", asked, c.want)
			}
		})
	}
}

// What the decoder does with repeated and differently spelled keys: unknown
// fields are refused, the name matches in any case, a repeated key takes its
// last value, a later null keeps an earlier integer, and an earlier value of the
// wrong type is refused even when a later one is good. A body that passes
// reaches the lookup, here a miss.
func TestMPDPlaybackMediaBodyDecoding(t *testing.T) {
	h := NewHandler(noRowsDB{}, &recordingSigner{}, "https://sendrec.example.test", 0, 0, 0, 0, "synthetic-hmac-key", true)
	a := h.MPDAdapter(MPDServiceConfig{Enabled: true, WorkspaceID: "55555555-5555-4555-8555-555555555555", TenantID: "44444444-4444-4444-8444-444444444444", TokenHashes: syntheticTokenHashes()})
	for body, want := range map[string]int{
		`{"mediaVersion":1}`:                     404,
		`{"MEDIAVERSION":1}`:                     404,
		`{"mediaVersion":0,"mediaVersion":1}`:    404,
		`{"mediaVersion":1,"mediaVersion":0}`:    400,
		`{"mediaVersion":1,"mediaVersion":null}`: 404,
		`{"mediaVersion":"1","mediaVersion":1}`:  400,
		`{"mediaVersion":1,"other":1}`:           400,
		`{"mediaVersion":1} {}`:                  400,
	} {
		if w := playbackRequest(a, "66666666-6666-4666-8666-666666666666", body); w.Code != want {
			t.Errorf("%s: %d, want %d", body, w.Code, want)
		}
	}
}

// failingDB fails every lookup the way a lost connection or a timeout would.
type failingDB struct{ database.DBTX }

func (failingDB) QueryRow(context.Context, string, ...any) pgx.Row { return failingRow{} }

type failingRow struct{}

func (failingRow) Scan(...any) error { return errors.New("synthetic connection failure") }

// noRowsDB finds nothing, and records the first argument of each lookup when asked.
type noRowsDB struct {
	database.DBTX
	seen *[]any
}

func (d noRowsDB) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	if d.seen != nil && len(args) > 0 {
		*d.seen = append(*d.seen, args[0])
	}
	return noRows{}
}

type noRows struct{}

func (noRows) Scan(...any) error { return pgx.ErrNoRows }

func syntheticTokenHashes() []string {
	sum := sha256.Sum256([]byte(strings.Repeat("s", 32)))
	return []string{hex.EncodeToString(sum[:])}
}

// A database failure is a 503 the caller may retry, logged apart from a miss.
func TestMPDPlaybackMediaTellsAFailedLookupFromAMiss(t *testing.T) {
	for _, c := range []struct {
		db      database.DBTX
		status  int
		body    string
		outcome string
	}{
		{failingDB{}, 503, `{"error":"media unavailable"}`, `outcome="lookup failed"`},
		{noRowsDB{}, 404, `{"error":"recording unavailable"}`, `outcome="recording unavailable"`},
	} {
		h := NewHandler(c.db, &recordingSigner{}, "https://sendrec.example.test", 0, 0, 0, 0, "synthetic-hmac-key", true)
		a := h.MPDAdapter(MPDServiceConfig{Enabled: true, WorkspaceID: "55555555-5555-4555-8555-555555555555", TenantID: "44444444-4444-4444-8444-444444444444", TokenHashes: syntheticTokenHashes()})
		logs := captureLogs(t)
		w := playbackRequest(a, "66666666-6666-4666-8666-666666666666", `{"mediaVersion":1}`)
		if w.Code != c.status || strings.TrimSpace(w.Body.String()) != c.body {
			t.Fatalf("%d %s, want %d %s", w.Code, w.Body.String(), c.status, c.body)
		}
		if !strings.Contains(logs.String(), c.outcome) || strings.Contains(logs.String(), "synthetic connection failure") {
			t.Fatalf("log: %s", logs.String())
		}
	}
}

// A signing failure gives no links at all, not the ones signed before it, and
// mints no token.
func TestMPDPlaybackMediaSigningFailureGivesNoLinks(t *testing.T) {
	a, id, _, db := seedPlayable(t)
	playbackSigner(a).failKey = "synthetic.vtt"
	w := playbackRequest(a, id, `{"mediaVersion":1}`)
	if w.Code != 503 || strings.TrimSpace(w.Body.String()) != `{"error":"media unavailable"}` {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if len(playbackSigner(a).durations) != 2 {
		t.Fatalf("signer called %d times, want the poster then the failing captions", len(playbackSigner(a).durations))
	}
	if n := playbackTokenRows(t, db); n != 0 {
		t.Fatalf("a failed request wrote %d token rows", n)
	}
}

// A legacy link-only recording plays while its admission is current and is
// refused once the admission no longer matches the recording.
func TestMPDPlaybackMediaFollowsLegacyAdmission(t *testing.T) {
	db, _, a, id, _ := seedLegacyLink(t)
	mustExec(t, db, `UPDATE videos SET ios_normalized=true,content_type='video/mp4' WHERE id=$1`, id)
	a.h.storage = &recordingSigner{ObjectStorage: a.h.storage}
	readLegacyResponse(t, legacyRequest(a, id, legacyInput(a, true), "1", "publish", syntheticLegacyOperator), 200)
	if w := playbackRequest(a, id, `{"mediaVersion":1}`); w.Code != 200 {
		t.Fatalf("current admission: %d %s", w.Code, w.Body.String())
	}
	mustExec(t, db, `UPDATE mpd_video_state SET legacy_link_tenant=gen_random_uuid() WHERE video_id=$1`, id)
	signed := len(playbackSigner(a).durations)
	w := playbackRequest(a, id, `{"mediaVersion":1}`)
	if w.Code != 409 || !strings.Contains(w.Body.String(), `"error":"recording link closed"`) {
		t.Fatalf("stale admission: %d %s", w.Code, w.Body.String())
	}
	if n := len(playbackSigner(a).durations) - signed; n != 0 {
		t.Fatalf("signed %d links for a stale admission", n)
	}
}
