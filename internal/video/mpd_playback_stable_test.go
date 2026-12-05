package video

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sendrec/sendrec/internal/database"
	"github.com/sendrec/sendrec/internal/ratelimit"
)

// countingLimiter wraps a real limiter and records every key it creates a bucket
// for. Only Allow creates one; Exhausted reads.
type countingLimiter struct {
	*ratelimit.Limiter
	buckets map[string]bool
}

func newCountingLimiter(burst int) *countingLimiter {
	return &countingLimiter{ratelimit.NewLimiter(1e-9, burst), map[string]bool{}}
}

func (l *countingLimiter) Allow(key string) bool {
	l.buckets[key] = true
	return l.Limiter.Allow(key)
}

func stableRequest(a *MPDAdapter, method, token string, tokens, misses MPDKeyLimiter) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, mpdStablePlaybackPath+token, nil)
	r = withURLParam(r, "playbackToken", token)
	w := httptest.NewRecorder()
	a.StablePlayback(tokens, misses).ServeHTTP(w, r)
	return w
}

// stableGet uses fresh limiters, for tests that are not about the limits.
func stableGet(a *MPDAdapter, token string) *httptest.ResponseRecorder {
	return stableRequest(a, http.MethodGet, token, newCountingLimiter(40), newCountingLimiter(40))
}

// mintToken asks the playback route for a stable URL and returns its token.
func mintToken(t *testing.T, a *MPDAdapter, id string) string {
	t.Helper()
	w := playbackRequest(a, id, `{"mediaVersion":1}`)
	if w.Code != 200 {
		t.Fatalf("playback %d %s", w.Code, w.Body.String())
	}
	var got struct {
		VideoURL string `json:"videoUrl"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	token, ok := strings.CutPrefix(got.VideoURL, a.h.baseURL+mpdStablePlaybackPath)
	if !ok || !validPlaybackToken(token) {
		t.Fatalf("videoUrl %q", got.VideoURL)
	}
	return token
}

func playbackTokenRows(t *testing.T, db *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM mpd_playback_tokens`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// assertStableHeaders checks what every answer from the stable route carries.
func assertStableHeaders(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("%d headers %v", w.Code, w.Header())
	}
}

// assertUniformRefusal checks the one 404 every refusal gets.
func assertUniformRefusal(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	assertStableHeaders(t, w)
	if w.Code != 404 || w.Body.String() != mpdStableNotFound || w.Header().Get("Location") != "" ||
		w.Header().Get("Content-Type") != "application/json" || len(w.Header()) != 3 {
		t.Fatalf("refusal %d %q %v", w.Code, w.Body.String(), w.Header())
	}
}

func TestMPDPlaybackTokenLife(t *testing.T) {
	for duration, want := range map[int]time.Duration{0: 900 * time.Second, 60: 900 * time.Second, 300: 900 * time.Second,
		600: 1500 * time.Second, 1650: 3600 * time.Second, 3000: 3600 * time.Second, -1: 900 * time.Second} {
		if got := mpdPlaybackTokenLife(duration); got != want {
			t.Errorf("life for %d s = %v, want %v", duration, got, want)
		}
	}
}

func TestValidPlaybackToken(t *testing.T) {
	good := strings.Repeat("0123456789abcdef", 4)
	if !validPlaybackToken(good) || !validPlaybackToken(randomProof()) {
		t.Fatal("refused a token of randomProof's form")
	}
	for _, bad := range []string{"", good[1:], good + "0", strings.ToUpper(good), good[:63] + "g", good[:63] + "-", good[:63] + "/"} {
		if validPlaybackToken(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
}

// A live token redirects every request, GET and HEAD alike, to a newly signed
// five-minute link, and opens no session and records no view or event.
func TestMPDStablePlaybackRedirects(t *testing.T) {
	a, id, _, db := seedPlayable(t)
	token := mintToken(t, a, id)
	signer := playbackSigner(a)
	minted := len(signer.durations)
	logs := captureLogs(t)
	var events int
	if err := db.QueryRow(context.Background(), `SELECT count(*) FROM mpd_event_outbox`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	for i, method := range []string{http.MethodGet, http.MethodGet, http.MethodHead} {
		w := stableRequest(a, method, token, newCountingLimiter(40), newCountingLimiter(40))
		assertStableHeaders(t, w)
		if w.Code != 302 || w.Header().Get("Location") != "https://storage.test/synthetic.mp4" || w.Body.Len() != 0 {
			t.Fatalf("%s %d %q %v", method, w.Code, w.Body.String(), w.Header())
		}
		if got := len(signer.durations) - minted; got != i+1 {
			t.Fatalf("%s: %d signings after %d requests", method, got, i+1)
		}
	}
	for _, d := range signer.durations[minted:] {
		if d != mpdPlaybackExpiry {
			t.Fatalf("signed the video for %v, want %v", d, mpdPlaybackExpiry)
		}
	}
	var sessions, views, after int
	if err := db.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM mpd_playback_sessions),(SELECT count(*) FROM video_views),
		(SELECT count(*) FROM mpd_event_outbox)`).Scan(&sessions, &views, &after); err != nil || sessions+views != 0 || after != events {
		t.Fatalf("opened %d sessions, %d views and %d events (%v)", sessions, views, after-events, err)
	}
	if strings.Contains(logs.String(), token) || strings.Contains(logs.String(), "storage.test") ||
		strings.Count(logs.String(), "video_id="+id) != 3 || strings.Count(logs.String(), "outcome=redirected") != 3 {
		t.Fatalf("log must name the video and hold no token or link: %s", logs.String())
	}
}

// The playback route's answer and the row behind it.
func TestMPDPlaybackMediaMintsAStoredToken(t *testing.T) {
	for _, c := range []struct {
		duration int
		life     time.Duration
	}{{0, 900 * time.Second}, {60, 900 * time.Second}, {600, 1500 * time.Second}, {3000, 3600 * time.Second}} {
		a, id, exec, db := seedPlayable(t)
		exec(`UPDATE videos SET duration=$2 WHERE id=$1`, c.duration)
		w := playbackRequest(a, id, `{"mediaVersion":1}`)
		var got struct {
			VideoURL  string    `json:"videoUrl"`
			ExpiresAt time.Time `json:"expiresAt"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		token := strings.TrimPrefix(got.VideoURL, "https://sendrec.example.test"+mpdStablePlaybackPath)
		var hash, video, tenant, workspace string
		var version int
		var issued, expires time.Time
		if err := db.QueryRow(context.Background(), `SELECT token_hash,video_id,media_version,tenant_id,workspace_id,issued_at,expires_at FROM mpd_playback_tokens`).
			Scan(&hash, &video, &version, &tenant, &workspace, &issued, &expires); err != nil {
			t.Fatal(err)
		}
		if hash != tokenDigest(token) || hash == token || video != id || version != 1 || tenant != a.cfg.TenantID || workspace != a.cfg.WorkspaceID {
			t.Fatalf("row %s %s %d %s %s", hash, video, version, tenant, workspace)
		}
		if expires.Sub(issued) != c.life {
			t.Errorf("%d s: life %v, want %v", c.duration, expires.Sub(issued), c.life)
		}
		// Never later than the row's expiry, and less than a second before it.
		if got.ExpiresAt.After(expires) || expires.Sub(got.ExpiresAt) >= time.Second {
			t.Errorf("expiresAt %v for a row expiring %v", got.ExpiresAt, expires)
		}
	}
}

// Each call mints a token of its own, and the first stays valid.
func TestMPDPlaybackMediaMintsANewTokenEachCall(t *testing.T) {
	a, id, _, db := seedPlayable(t)
	first, second := mintToken(t, a, id), mintToken(t, a, id)
	if first == second || playbackTokenRows(t, db) != 2 {
		t.Fatal("two calls did not give two tokens")
	}
	for _, token := range []string{first, second} {
		if w := stableGet(a, token); w.Code != 302 {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
}

// A refused playback request writes no token row.
func TestMPDPlaybackMediaRefusalsWriteNoToken(t *testing.T) {
	a, id, exec, db := seedPlayable(t)
	for _, body := range []string{``, `{"mediaVersion":2}`} {
		if w := playbackRequest(a, id, body); w.Code == 200 {
			t.Fatalf("%s: %d", body, w.Code)
		}
	}
	exec(`UPDATE mpd_video_state SET published=false,published_at=NULL WHERE video_id=$1`)
	if w := playbackRequest(a, id, `{"mediaVersion":1}`); w.Code != 409 {
		t.Fatalf("unpublished: %d", w.Code)
	}
	if n := playbackTokenRows(t, db); n != 0 {
		t.Fatalf("refusals wrote %d token rows", n)
	}
}

// Every gate the playback route applies refuses the stable URL with the one 404,
// signing nothing. Each case mints a token while the recording plays, then
// changes it.
func TestMPDStablePlaybackGates(t *testing.T) {
	reconfigure := func(a *MPDAdapter, change func(*MPDServiceConfig)) *MPDAdapter {
		cfg := a.cfg
		change(&cfg)
		return a.h.MPDAdapter(cfg)
	}
	for _, c := range []struct {
		name  string
		setup func(a *MPDAdapter, exec func(string, ...any)) *MPDAdapter
	}{
		{"other tenant", func(a *MPDAdapter, _ func(string, ...any)) *MPDAdapter {
			return reconfigure(a, func(c *MPDServiceConfig) { c.TenantID = "44444444-4444-4444-8444-444444444444" })
		}},
		{"other workspace", func(a *MPDAdapter, _ func(string, ...any)) *MPDAdapter {
			return reconfigure(a, func(c *MPDServiceConfig) { c.WorkspaceID = "55555555-5555-4555-8555-555555555555" })
		}},
		{"workspace no longer managed", func(a *MPDAdapter, exec func(string, ...any)) *MPDAdapter {
			exec(`UPDATE mpd_managed_workspaces SET tenant_id='77777777-7777-4777-8777-777777777777' WHERE organization_id=(SELECT organization_id FROM videos WHERE id=$1)`)
			return a
		}},
		{"service switched off", func(a *MPDAdapter, _ func(string, ...any)) *MPDAdapter {
			return reconfigure(a, func(c *MPDServiceConfig) { c.Enabled = false })
		}},
		{"deleted", runSQL(`UPDATE mpd_video_state SET deleted_at=now() WHERE video_id=$1`)},
		{"not ready", runSQL(`UPDATE videos SET status='processing' WHERE id=$1`)},
		{"other media version", runSQL(`UPDATE mpd_video_state SET media_version=media_version+1 WHERE video_id=$1`)},
		{"not normalized", runSQL(`UPDATE videos SET ios_normalized=false WHERE id=$1`)},
		{"not MP4", runSQL(`UPDATE videos SET content_type='video/webm' WHERE id=$1`)},
		{"unpublished", runSQL(`UPDATE mpd_video_state SET published=false,published_at=NULL WHERE video_id=$1`)},
		{"share expired", runSQL(`UPDATE videos SET share_expires_at=now()-interval '1 minute' WHERE id=$1`)},
		{"password required without a password", runSQL(`UPDATE videos SET share_password=NULL WHERE id=$1`,
			`UPDATE mpd_video_state SET published=true,published_at=now() WHERE video_id=$1`)},
		{"email gate on", runSQL(`UPDATE videos SET email_gate_enabled=true WHERE id=$1`)},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, id, exec := seedPlayableRecording(t)
			token := mintToken(t, a, id)
			if w := stableGet(a, token); w.Code != 302 {
				t.Fatalf("before: %d", w.Code)
			}
			signed := len(playbackSigner(a).durations)
			adapter := c.setup(a, exec)
			// A refused gate counts as a miss: it spends the address's bucket and
			// leaves the token without one, as an unknown token would.
			tokens, misses := newCountingLimiter(40), newCountingLimiter(40)
			assertUniformRefusal(t, stableRequest(adapter, http.MethodGet, token, tokens, misses))
			if n := len(playbackSigner(a).durations) - signed; n != 0 {
				t.Fatalf("signed %d links before refusing", n)
			}
			// The switched-off service refuses before it reads any limit.
			wantMisses := 1
			if !adapter.cfg.Enabled {
				wantMisses = 0
			}
			if len(tokens.buckets) != 0 || len(misses.buckets) != wantMisses {
				t.Fatalf("token buckets %d, address buckets %d", len(tokens.buckets), len(misses.buckets))
			}
		})
	}
}

func runSQL(statements ...string) func(*MPDAdapter, func(string, ...any)) *MPDAdapter {
	return func(a *MPDAdapter, exec func(string, ...any)) *MPDAdapter {
		for _, s := range statements {
			exec(s)
		}
		return a
	}
}

// A legacy link that is no longer current closes the stable URL too.
func TestMPDStablePlaybackFollowsLegacyAdmission(t *testing.T) {
	db, _, a, id, _ := seedLegacyLink(t)
	mustExec(t, db, `UPDATE videos SET ios_normalized=true,content_type='video/mp4' WHERE id=$1`, id)
	a.h.storage = &recordingSigner{ObjectStorage: a.h.storage}
	readLegacyResponse(t, legacyRequest(a, id, legacyInput(a, true), "1", "publish", syntheticLegacyOperator), 200)
	token := mintToken(t, a, id)
	if w := stableGet(a, token); w.Code != 302 {
		t.Fatalf("current admission: %d", w.Code)
	}
	mustExec(t, db, `UPDATE mpd_video_state SET legacy_link_tenant=gen_random_uuid() WHERE video_id=$1`, id)
	signed := len(playbackSigner(a).durations)
	assertUniformRefusal(t, stableGet(a, token))
	if len(playbackSigner(a).durations) != signed {
		t.Fatal("signed a link for a stale admission")
	}
}

// Unpublishing stops the very next request, and a new media version stops a
// token minted for the old one.
func TestMPDStablePlaybackRevocationTakesEffectOnTheNextRequest(t *testing.T) {
	for _, change := range []string{
		`UPDATE mpd_video_state SET published=false,published_at=NULL WHERE video_id=$1`,
		`UPDATE mpd_video_state SET media_version=2 WHERE video_id=$1`,
	} {
		a, id, exec := seedPlayableRecording(t)
		token := mintToken(t, a, id)
		if w := stableGet(a, token); w.Code != 302 {
			t.Fatalf("before: %d", w.Code)
		}
		exec(change)
		assertUniformRefusal(t, stableGet(a, token))
	}
}

// Unknown, malformed, expired and gated tokens get byte-identical answers.
func TestMPDStablePlaybackRefusalsAreIdentical(t *testing.T) {
	a, id, exec, db := seedPlayable(t)
	expired, gated := mintToken(t, a, id), mintToken(t, a, id)
	mustExec(t, db, `UPDATE mpd_playback_tokens SET issued_at=now()-interval '2 hours',expires_at=now()-interval '1 second' WHERE token_hash=$1`, tokenDigest(expired))
	// The expired token is refused by its own expiry while the recording still
	// plays: another token for it is still redirected.
	signed := len(playbackSigner(a).durations)
	assertUniformRefusal(t, stableGet(a, expired))
	if len(playbackSigner(a).durations) != signed {
		t.Fatal("signed a link for an expired token")
	}
	if w := stableGet(a, gated); w.Code != 302 {
		t.Fatalf("live: %d", w.Code)
	}
	exec(`UPDATE mpd_video_state SET published=false,published_at=NULL WHERE video_id=$1`)
	var first *httptest.ResponseRecorder
	for _, token := range []string{randomProof(), expired, gated, expired[:63], strings.ToUpper(expired), expired[:63] + "z"} {
		w := stableGet(a, token)
		assertUniformRefusal(t, w)
		if first == nil {
			first = w
		} else if w.Body.String() != first.Body.String() || len(w.Header()) != len(first.Header()) {
			t.Fatalf("%q differs from %q", w.Body.String(), first.Body.String())
		}
	}
}

// A signing failure is a 503 with no link.
func TestMPDStablePlaybackSigningFailure(t *testing.T) {
	a, id, _ := seedPlayableRecording(t)
	token := mintToken(t, a, id)
	playbackSigner(a).failKey = "synthetic.mp4"
	logs := captureLogs(t)
	w := stableGet(a, token)
	assertStableHeaders(t, w)
	if w.Code != 503 || w.Body.String() != mpdStableUnavailable || w.Header().Get("Location") != "" {
		t.Fatalf("%d %q %v", w.Code, w.Body.String(), w.Header())
	}
	if !strings.Contains(logs.String(), `outcome="signing failed"`) || strings.Contains(logs.String(), token) {
		t.Fatalf("log: %s", logs.String())
	}
}

// A token row whose own tenant or workspace is not the configured one is
// refused by those predicates alone, though its recording is in scope.
func TestMPDStablePlaybackRefusesAForgedRowFromAnotherScope(t *testing.T) {
	for _, c := range []struct{ tenant, workspace string }{
		{"44444444-4444-4444-8444-444444444444", ""},
		{"", "55555555-5555-4555-8555-555555555555"},
	} {
		a, id, _, db := seedPlayable(t)
		tenant, workspace := a.cfg.TenantID, a.cfg.WorkspaceID
		if c.tenant != "" {
			tenant = c.tenant
		}
		if c.workspace != "" {
			workspace = c.workspace
		}
		token := randomProof()
		mustExec(t, db, `INSERT INTO mpd_playback_tokens(token_hash,video_id,media_version,tenant_id,workspace_id,expires_at)
			VALUES($1,$2,1,$3,$4,now()+interval '15 minutes')`, tokenDigest(token), id, tenant, workspace)
		assertUniformRefusal(t, stableGet(a, token))
		if n := len(playbackSigner(a).durations); n != 0 {
			t.Fatalf("signed %d links for a forged row", n)
		}
		if w := stableGet(a, mintToken(t, a, id)); w.Code != 302 {
			t.Fatalf("the recording itself is in scope: %d", w.Code)
		}
	}
}

// A token that cannot be stored is a 503 with no link and no stable URL.
func TestMPDPlaybackMediaTokenInsertFailure(t *testing.T) {
	a, id, _, db := seedPlayable(t)
	mustExec(t, db, `ALTER TABLE mpd_playback_tokens ADD CONSTRAINT synthetic_refusal CHECK (false) NOT VALID`)
	logs := captureLogs(t)
	w := playbackRequest(a, id, `{"mediaVersion":1}`)
	if w.Code != 503 || strings.TrimSpace(w.Body.String()) != `{"error":"media unavailable"}` {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(logs.String(), `outcome="token not stored"`) {
		t.Fatalf("log: %s", logs.String())
	}
}

// A BASE_URL with a trailing slash still gives one slash before the path.
func TestMPDPlaybackMediaTrimsTheBaseURL(t *testing.T) {
	a, id, _ := seedPlayableRecording(t)
	a.h.baseURL = "https://sendrec.example.test/"
	w := playbackRequest(a, id, `{"mediaVersion":1}`)
	var got struct {
		VideoURL string `json:"videoUrl"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	token, ok := strings.CutPrefix(got.VideoURL, "https://sendrec.example.test/api/mpd/playback/")
	if !ok || !validPlaybackToken(token) {
		t.Fatalf("videoUrl %q", got.VideoURL)
	}
}

// The checks below need no database: they stop before the lookup or fake it.

func fakeStableAdapter(db database.DBTX, enabled bool) *MPDAdapter {
	h := NewHandler(db, &recordingSigner{}, "https://sendrec.example.test", 0, 0, 0, 0, "synthetic-hmac-key", true)
	return h.MPDAdapter(MPDServiceConfig{Enabled: enabled, WorkspaceID: "55555555-5555-4555-8555-555555555555",
		TenantID: "44444444-4444-4444-8444-444444444444", TokenHashes: syntheticTokenHashes()})
}

func stableFrom(a *MPDAdapter, address, token string, tokens, misses MPDKeyLimiter) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, mpdStablePlaybackPath+token, nil)
	r.RemoteAddr = address
	r = withURLParam(r, "playbackToken", token)
	w := httptest.NewRecorder()
	a.StablePlayback(tokens, misses).ServeHTTP(w, r)
	return w
}

// A malformed token is refused by its form: no lookup, no bucket of its own, and
// neither the token nor anything but the placeholder in the log.
func TestMPDStablePlaybackRefusesMalformedTokensBeforeTheLookup(t *testing.T) {
	var asked []any
	a := fakeStableAdapter(noRowsDB{seen: &asked}, true)
	tokens, misses := newCountingLimiter(40), newCountingLimiter(40)
	logs := captureLogs(t)
	good := strings.Repeat("0123456789abcdef", 4)
	malformed := []string{"short", good[1:], good + "0", strings.ToUpper(good), good[:63] + "g", "synthetic-share-token"}
	for _, token := range malformed {
		assertUniformRefusal(t, stableRequest(a, http.MethodGet, token, tokens, misses))
	}
	if len(asked) != 0 || len(tokens.buckets) != 0 || len(misses.buckets) != 1 {
		t.Fatalf("lookups %d, token buckets %d, address buckets %d", len(asked), len(tokens.buckets), len(misses.buckets))
	}
	for _, token := range malformed {
		if strings.Contains(logs.String(), token) {
			t.Fatalf("logged %q: %s", token, logs.String())
		}
	}
	if strings.Count(logs.String(), "video_id="+mpdStableNoVideo+" status=404") != len(malformed) {
		t.Fatalf("log: %s", logs.String())
	}
}

// A storm of well-formed tokens that match no row spends only the address's
// bucket: the token limiter's bucket count stays at zero.
func TestMPDStablePlaybackUnknownTokensAllocateNothing(t *testing.T) {
	var asked []any
	a := fakeStableAdapter(noRowsDB{seen: &asked}, true)
	tokens, misses := newCountingLimiter(40), newCountingLimiter(1000)
	logs := captureLogs(t)
	sent := make([]string, 500)
	for i := range sent {
		sent[i] = randomProof()
		assertUniformRefusal(t, stableRequest(a, http.MethodGet, sent[i], tokens, misses))
	}
	if len(asked) != len(sent) || asked[0] != tokenDigest(sent[0]) {
		t.Fatalf("looked up %d tokens, by %v", len(asked), asked[0])
	}
	if len(tokens.buckets) != 0 || len(misses.buckets) != 1 {
		t.Fatalf("token buckets %d, address buckets %d", len(tokens.buckets), len(misses.buckets))
	}
	for _, token := range sent {
		if strings.Contains(logs.String(), token) {
			t.Fatal("logged a token")
		}
	}
}

// An address that has spent its miss bucket is refused before any lookup, for a
// well-formed or a malformed token, while another address is still looked up.
func TestMPDStablePlaybackLimitsGuessingByAddress(t *testing.T) {
	var asked []any
	a := fakeStableAdapter(noRowsDB{seen: &asked}, true)
	tokens, misses := newCountingLimiter(40), newCountingLimiter(3)
	const first, second = "198.51.100.10:1234", "198.51.100.20:1234"
	for i := 0; i < 3; i++ {
		assertUniformRefusal(t, stableFrom(a, first, randomProof(), tokens, misses))
	}
	for _, token := range []string{randomProof(), "malformed"} {
		w := stableFrom(a, first, token, tokens, misses)
		assertStableHeaders(t, w)
		if w.Code != 429 || w.Header().Get("Retry-After") != "1" || w.Body.String() != `{"error":"too many requests"}` ||
			w.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("%d %q %v", w.Code, w.Body.String(), w.Header())
		}
	}
	if len(asked) != 3 || len(tokens.buckets) != 0 {
		t.Fatalf("lookups %d, token buckets %d", len(asked), len(tokens.buckets))
	}
	assertUniformRefusal(t, stableFrom(a, second, randomProof(), tokens, misses))
	if len(asked) != 4 {
		t.Fatalf("another address was not looked up: %d", len(asked))
	}
}

// A failed lookup is a 503 the player may retry, logged apart from a miss. It
// spends the address's bucket, so a flood during a database fault stays bounded,
// and creates no bucket for the token.
func TestMPDStablePlaybackTellsAFailedLookupFromAMiss(t *testing.T) {
	a := fakeStableAdapter(failingDB{}, true)
	tokens, misses := newCountingLimiter(40), newCountingLimiter(40)
	logs := captureLogs(t)
	token := randomProof()
	w := stableRequest(a, http.MethodGet, token, tokens, misses)
	assertStableHeaders(t, w)
	if w.Code != 503 || w.Body.String() != mpdStableUnavailable || w.Header().Get("Location") != "" {
		t.Fatalf("%d %q %v", w.Code, w.Body.String(), w.Header())
	}
	if !strings.Contains(logs.String(), `outcome="lookup failed"`) || strings.Contains(logs.String(), token) ||
		strings.Contains(logs.String(), "synthetic connection failure") || len(tokens.buckets) != 0 || len(misses.buckets) != 1 {
		t.Fatalf("log: %s", logs.String())
	}
}

// With the service switched off every stable URL gets the one 404, unread.
func TestMPDStablePlaybackRefusesWhenTheServiceIsOff(t *testing.T) {
	var asked []any
	a := fakeStableAdapter(noRowsDB{seen: &asked}, false)
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		assertUniformRefusal(t, stableRequest(a, method, randomProof(), newCountingLimiter(40), newCountingLimiter(40)))
	}
	if len(asked) != 0 {
		t.Fatalf("looked up %d tokens", len(asked))
	}
}
