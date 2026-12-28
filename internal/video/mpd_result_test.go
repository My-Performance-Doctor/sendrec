package video

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sendrec/sendrec/internal/storage"
)

const (
	resultGrantA   = "aaaaaaa1-0000-4000-8000-000000000001"
	resultGrantB   = "aaaaaaa2-0000-4000-8000-000000000002"
	resultApproval = "bbbbbbbb-0000-4000-8000-000000000001"
)

type resultFixture struct {
	a                               *MPDAdapter
	id                              string
	exec                            func(string, ...any)
	calls, decision, reads          atomic.Int32
	swap, replace, refuse, badRange atomic.Bool
	closeDuring                     atomic.Bool
	pilot                           string
}

// newResultFixture runs the real SQL and S3 client against three synthetic objects and a TLS authority.
func newResultFixture(t *testing.T, policy string) *resultFixture {
	t.Helper()
	a, id, exec := seedPlayableRecording(t)
	f := &resultFixture{a: a, id: id, exec: exec}
	f.pilot = mintToken(t, a, id)
	if policy != "" {
		exec(`UPDATE mpd_video_state SET result_policy=$2 WHERE video_id=$1`, policy)
	}
	bearer := strings.Repeat("a", 32)
	authority := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var d resultDecision
		f.calls.Add(1)
		if r.URL.Path != resultDecisionPath || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+bearer ||
			r.Header.Get("Cache-Control") != "no-store" || json.NewDecoder(r.Body).Decode(&d) != nil ||
			d.ApprovalID != resultApproval || d.VideoID != id || d.MediaVersion != 1 || !validPlaybackToken(d.AssetID) ||
			(d.GrantID != resultGrantA && d.GrantID != resultGrantB) {
			t.Error("wrong authority request")
			w.WriteHeader(403)
			return
		}
		if f.closeDuring.Swap(false) {
			if _, err := a.h.db.Exec(r.Context(), `UPDATE mpd_video_state SET published=false WHERE video_id=$1`, id); err != nil {
				t.Error(err)
			}
		}
		if d.GrantID == resultGrantA {
			if status := int(f.decision.Load()); status != 0 {
				if status == 307 {
					w.Header().Set("Location", "/redirect")
				}
				w.WriteHeader(status)
				return
			}
		}
		w.WriteHeader(204)
	}))
	t.Cleanup(authority.Close)
	auth, err := NewResultAuthority(a.cfg, authority.URL, bearer)
	if err != nil {
		t.Fatal(err)
	}
	auth.client.Transport = authority.Client().Transport
	a.cfg.ResultAuthority = auth

	objects := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f.refuse.Load() {
			w.WriteHeader(403)
			return
		}
		var body, content string
		switch r.URL.Path {
		case "/synthetic/synthetic.mp4":
			body, content = "0123456789", "video/mp4"
		case "/synthetic/synthetic.jpg":
			body, content = "poster", "image/jpeg"
		case "/synthetic/synthetic.vtt":
			body, content = "WEBVTT", "text/vtt"
		default:
			w.WriteHeader(404)
			return
		}
		tag := `"original"`
		if f.replace.Load() && content == "image/jpeg" {
			tag = `"changed"`
		}
		if r.Method == "GET" {
			f.reads.Add(1)
			if r.Header.Get("If-Match") != tag {
				t.Error("read omitted pinned condition")
				w.WriteHeader(412)
				return
			}
			if f.swap.Load() {
				w.WriteHeader(412)
				return
			}
			if f.badRange.Load() {
				r.Header.Del("Range")
			}
		}
		w.Header().Set("Content-Type", content)
		w.Header().Set("ETag", tag)
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	}))
	t.Cleanup(objects.Close)
	store, err := storage.New(context.Background(), storage.Config{Endpoint: objects.URL, Bucket: "synthetic", AccessKey: "synthetic", SecretKey: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	a.h.storage = store
	a.h.BoundMPDMediaURLs()
	return f
}

func (f *resultFixture) service(input *resultRequest) *httptest.ResponseRecorder {
	method, action, handler := "GET", "result-assets", f.a.ResultAssets
	if input != nil {
		method, action, handler = "POST", "result-playback", f.a.IssueResultPlayback
	}
	raw, _ := json.Marshal(input)
	req := httptest.NewRequest(method, "/api/integrations/mpd/videos/"+f.id+"/"+action, bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+strings.Repeat("s", 32))
	w := httptest.NewRecorder()
	f.a.Authenticate(http.HandlerFunc(handler)).ServeHTTP(w, withURLParam(req, "videoId", f.id))
	return w
}

// selection is a decision tied to the revision staff saw.
func (f *resultFixture) selection(t *testing.T, grant string) resultRequest {
	t.Helper()
	var selection resultSelection
	w := f.service(nil)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &selection) != nil ||
		selection.VideoID != f.id || selection.MediaVersion != 1 || !validPlaybackToken(selection.AssetID) ||
		strings.Contains(w.Body.String(), "synthetic") {
		t.Fatalf("selection status %d", w.Code)
	}
	return resultRequest{resultDecision{grant, resultApproval, f.id, 1, selection.AssetID}, time.Now().Add(3 * time.Minute)}
}

func (f *resultFixture) issue(t *testing.T, req resultRequest) resultMedia {
	t.Helper()
	w := f.service(&req)
	var issued resultMedia
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &issued) != nil || issued.VideoID != req.VideoID ||
		issued.MediaVersion != req.MediaVersion || issued.AssetID != req.AssetID || issued.GrantID != req.GrantID ||
		issued.ApprovalID != req.ApprovalID || issued.ExpiresAt.After(req.ExpiresAt) ||
		issued.PosterURL == nil || issued.TranscriptURL == nil || issued.DurationSeconds == nil || *issued.DurationSeconds != 42 ||
		w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("issue status %d", w.Code)
	}
	return issued
}

func (f *resultFixture) get(t *testing.T, method, link, part string, want int, body string) http.Header {
	t.Helper()
	token, ok := strings.CutPrefix(link, "https://sendrec.example.test"+resultPlaybackPath)
	if !ok || !validPlaybackToken(token) {
		t.Fatal("expected opaque credential on configured origin")
	}
	r := withURLParam(httptest.NewRequest(method, link, nil), "playbackToken", token)
	if part != "" {
		r.Header.Set("Range", part)
	}
	w := httptest.NewRecorder()
	f.a.ResultPlayback(newCountingLimiter(40), newCountingLimiter(40)).ServeHTTP(w, r)
	if w.Code != want || w.Body.String() != body || w.Header().Get("Location") != "" ||
		w.Header().Get("Cache-Control") != "private, no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" ||
		w.Header().Get("ETag") != "" {
		t.Fatalf("delivery status %d, bytes %d, want %d and %d bytes", w.Code, w.Body.Len(), want, len(body))
	}
	return w.Header()
}

func TestMPDResultReadsAndWithdrawal(t *testing.T) {
	f := newResultFixture(t, "independent")
	logs := captureLogs(t)
	first := f.selection(t, resultGrantA)
	a, b := f.issue(t, first), f.issue(t, f.selection(t, resultGrantB))
	calls := f.calls.Load()
	headers := f.get(t, "GET", a.VideoURL, "", 200, "0123456789")
	if headers.Get("Content-Length") != "10" || headers.Get("Content-Type") != "video/mp4" || headers.Get("Accept-Ranges") != "bytes" {
		t.Fatal("full metadata")
	}
	h := f.get(t, "HEAD", a.VideoURL, "", 200, "")
	if h.Get("Content-Length") != "10" || f.reads.Load() != 1 {
		t.Fatal("HEAD read a body or lost length")
	}
	h = f.get(t, "GET", a.VideoURL, "bytes=2-4", 206, "234")
	if h.Get("Content-Range") != "bytes 2-4/10" || h.Get("Content-Length") != "3" {
		t.Fatal("partial metadata")
	}
	f.get(t, "GET", a.VideoURL, "bytes=7-", 206, "789")
	f.get(t, "GET", a.VideoURL, "bytes=-2", 206, "89")
	f.get(t, "GET", *a.PosterURL, "", 200, "poster")
	f.get(t, "GET", *a.TranscriptURL, "", 200, "WEBVTT")
	if f.calls.Load() != calls+7 {
		t.Fatal("a successful request skipped authority")
	}
	for _, part := range []string{"bytes=0-1,2-3", "bytes=+3-", "bytes=-0", "bytes=10-", "bytes=5-3", "bytes=9999999999999999999999999-", "items=1-2"} {
		if h = f.get(t, "GET", a.VideoURL, part, 416, ""); h.Get("Content-Range") != "bytes */10" {
			t.Fatal("unsatisfied range")
		}
	}
	reads := f.reads.Load()
	f.decision.Store(403)
	for _, link := range []string{a.VideoURL, *a.PosterURL, *a.TranscriptURL} {
		f.get(t, "GET", link, "", 404, "")
		f.get(t, "GET", link, "bytes=0-1", 404, "")
		f.get(t, "HEAD", link, "", 404, "")
	}
	if f.service(&first).Code != 404 || f.reads.Load() != reads {
		t.Fatal("closed grant was reissued or read")
	}
	f.get(t, "GET", b.VideoURL, "bytes=5-7", 206, "567")
	if strings.Contains(logs.String(), first.GrantID) || strings.Contains(logs.String(), first.AssetID) ||
		strings.Contains(logs.String(), resultPlaybackPath) {
		t.Fatal("credential in logs")
	}
}

func TestMPDResultCutoverAndRepublication(t *testing.T) {
	f := newResultFixture(t, "")
	if f.service(nil).Code != 404 {
		t.Fatal("unclassified share admitted")
	}
	f.exec(`UPDATE mpd_video_state SET result_policy='exclusive' WHERE video_id=$1`)
	assertUniformRefusal(t, stableGet(f.a, f.pilot))
	if playbackRequest(f.a, f.id, `{"mediaVersion":1}`).Code != 404 ||
		strings.TrimSpace(requestPosters(t, f.a, []mpdPosterTarget{{f.id, 1}}).Body.String()) != emptyPosterBatch {
		t.Fatal("legacy contract handed out media")
	}
	req := f.selection(t, resultGrantA)
	old := f.issue(t, req)
	f.exec(`UPDATE mpd_video_state SET published=false,published_at=NULL WHERE video_id=$1`)
	f.get(t, "GET", old.VideoURL, "", 404, "")
	f.exec(`UPDATE mpd_video_state SET published=true,published_at=now() WHERE video_id=$1`)
	f.get(t, "GET", old.VideoURL, "", 404, "")
	if f.service(&req).Code != 404 {
		t.Fatal("republication revived approval")
	}
	next := f.selection(t, resultGrantB)
	if next.AssetID == req.AssetID {
		t.Fatal("repeated revision")
	}
	fresh := f.issue(t, next)
	f.get(t, "GET", fresh.VideoURL, "", 200, "0123456789")
	f.exec(`UPDATE videos SET thumbnail_key=NULL WHERE id=$1`)
	f.exec(`UPDATE videos SET thumbnail_key='synthetic.jpg' WHERE id=$1`)
	f.get(t, "GET", fresh.VideoURL, "", 404, "")
	if f.service(&next).Code != 404 {
		t.Fatal("restoring a key revived the old approval")
	}
}

func TestMPDResultFailuresNeverRedirect(t *testing.T) {
	f := newResultFixture(t, "exclusive")
	req := f.selection(t, resultGrantA)
	issued := f.issue(t, req)
	for _, status := range []int32{200, 401, 429, 503, 307} {
		f.decision.Store(status)
		f.get(t, "GET", issued.VideoURL, "bytes=0-2", 503, "")
		if f.service(&req).Code != 503 {
			t.Fatal("non-decision issued a credential")
		}
	}
	f.decision.Store(0)
	f.replace.Store(true)
	f.get(t, "GET", issued.VideoURL, "", 404, "")
	if f.service(&req).Code != 404 {
		t.Fatal("poster replaced in place")
	}
	f.replace.Store(false)
	f.refuse.Store(true)
	f.get(t, "GET", issued.VideoURL, "", 503, "")
	f.refuse.Store(false)
	f.badRange.Store(true)
	f.get(t, "GET", issued.VideoURL, "bytes=0-1", 503, "")
	f.badRange.Store(false)
	f.swap.Store(true)
	f.get(t, "GET", issued.VideoURL, "", 404, "")
	f.swap.Store(false)
	f.a.cfg.ResultAuthority = nil
	f.get(t, "HEAD", issued.VideoURL, "", 503, "")
	if f.service(&req).Code != 503 {
		t.Fatal("disabled authority issued media")
	}
	f.a.cfg.Enabled = false
	f.get(t, "GET", issued.VideoURL, "", 404, "")
	assertUniformRefusal(t, stableGet(f.a, f.pilot))
}

func TestMPDResultAuthorityConfig(t *testing.T) {
	cfg := MPDServiceConfig{TokenHashes: []string{tokenDigest(strings.Repeat("s", 32))}}
	secret := strings.Repeat("a", 32)
	if auth, err := NewResultAuthority(cfg, "", ""); auth != nil || err != nil {
		t.Fatal("expected disabled by default")
	}
	for _, origin := range []string{"", "http://authority.test", "https://user@authority.test", "https://host.test/elsewhere", "https://host.test?query", "https://host.test#fragment"} {
		if _, err := NewResultAuthority(cfg, origin, secret); err == nil {
			t.Fatal("unsafe authority origin")
		}
	}
	for _, token := range []string{"", strings.Repeat("s", 32), "short"} {
		if _, err := NewResultAuthority(cfg, "https://authority.test", token); err == nil {
			t.Fatal("unsafe authority token")
		}
	}
}
func TestMPDResultScopeExpiryAndMidRequestWithdrawal(t *testing.T) {
	f := newResultFixture(t, "exclusive")
	req := f.selection(t, resultGrantA)
	media := f.issue(t, req)
	original := f.a.cfg
	f.a.cfg.WorkspaceID = "77777777-7777-4777-8777-777777777777"
	f.get(t, "GET", media.VideoURL, "", 404, "")
	f.a.cfg = original
	f.exec(`UPDATE mpd_result_tokens SET issued_at=now()-interval '2 minutes',expires_at=now()-interval '1 minute' WHERE video_id=$1`)
	f.get(t, "HEAD", media.VideoURL, "", 404, "")
	media = f.issue(t, req)
	f.closeDuring.Store(true)
	f.get(t, "GET", media.VideoURL, "bytes=0-3", 404, "")
	f.exec(`UPDATE mpd_video_state SET published=true WHERE video_id=$1`)
	req = f.selection(t, resultGrantB)
	f.closeDuring.Store(true)
	if w := f.service(&req); w.Code != 404 || w.Body.Len() != 0 {
		t.Fatal("concurrent withdrawal issued a link")
	}
	var live bool
	if err := f.a.h.db.QueryRow(t.Context(), `SELECT EXISTS(SELECT 1 FROM mpd_result_tokens WHERE video_id=$1)`, f.id).Scan(&live); err != nil || live {
		t.Fatal("credential left live")
	}
}

func TestMPDResultIndependentShareAndExclusiveCutover(t *testing.T) {
	f := newResultFixture(t, "independent")
	var share string
	if err := f.a.h.db.QueryRow(t.Context(), `SELECT share_token FROM videos WHERE id=$1`, f.id).Scan(&share); err != nil {
		t.Fatal(err)
	}
	f.decision.Store(403)
	check := func(cookie bool, action string, status int) {
		t.Helper()
		r := withURLParam(httptest.NewRequest("GET", "/api/watch/"+share+action, nil), "shareToken", share)
		if cookie {
			r.AddCookie(&http.Cookie{Name: watchCookieName(share), Value: signWatchCookie(f.a.h.hmacSecret, share, "synthetic-hash")})
		}
		w := httptest.NewRecorder()
		f.a.h.MPDPublicAccess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if action == "/download" {
				f.a.h.WatchDownload(w, r)
				return
			}
			w.WriteHeader(204)
		})).ServeHTTP(w, r)
		if w.Code != status || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("share status %d, want %d", w.Code, status)
		}
	}
	check(true, "", 204)
	check(false, "", 403)
	check(true, "/download", 403)
	f.exec(`UPDATE mpd_video_state SET result_policy='exclusive' WHERE video_id=$1`)
	check(true, "", 404)
	if _, err := f.a.h.db.Exec(t.Context(), `UPDATE mpd_video_state SET result_policy=NULL WHERE video_id=$1`, f.id); err == nil {
		t.Fatal("cutover silently reversed")
	}
	f.a.cfg.ResultAuthority = nil
	check(true, "/renew", 404)
}

func TestMPDResultRequestLimits(t *testing.T) {
	f := newResultFixture(t, "exclusive")
	req := f.selection(t, resultGrantA)
	video := f.issue(t, req)
	token := strings.TrimPrefix(video.VideoURL, "https://sendrec.example.test"+resultPlaybackPath)
	handler := f.a.ResultPlayback(newCountingLimiter(1), newCountingLimiter(1))
	for _, tc := range []struct {
		proof string
		want  int
	}{{token, 200}, {token, 429}, {"bad", 404}, {"bad", 429}} {
		r := withURLParam(httptest.NewRequest("GET", resultPlaybackPath+tc.proof, nil), "playbackToken", tc.proof)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.want || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("status %d, want %d", w.Code, tc.want)
		}
	}
}

func TestMPDResultLongRecordingUsesStoredExpiry(t *testing.T) {
	f := newResultFixture(t, "independent")
	f.exec(`UPDATE videos SET duration=3600 WHERE id=$1`)
	req := f.selection(t, resultGrantA)
	req.ExpiresAt = time.Now().Add(2 * time.Hour)
	w := f.service(&req)
	var issued resultMedia
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &issued) != nil {
		t.Fatalf("long recording status %d", w.Code)
	}
	var matches bool
	if err := f.a.h.db.QueryRow(t.Context(), `SELECT count(*)=3 AND bool_and(expires_at=$2 AND expires_at=date_trunc('second',issued_at+interval '1 hour')) FROM mpd_result_tokens WHERE video_id=$1`, f.id, issued.ExpiresAt).Scan(&matches); err != nil || !matches {
		t.Fatal("links outlived stored expiry")
	}
}

func TestMPDResultExclusiveReplayRefusesOldReceipt(t *testing.T) {
	f := newResultFixture(t, "")
	const publish = `{"published":true,"mediaVersion":1}`
	if w := adapterRequest(f.a, f.id, "publication", publish, "1", "earlier"); w.Code != 200 {
		t.Fatalf("publish %d", w.Code)
	}
	f.exec(`UPDATE mpd_video_state SET result_policy='exclusive' WHERE video_id=$1`)
	if w := adapterRequest(f.a, f.id, "publication", publish, "1", "earlier"); w.Code != 409 || strings.Contains(w.Body.String(), "watchUrl") {
		t.Fatalf("retired credential replay %d", w.Code)
	}
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	calls int
}

func (d *deadlineRecorder) SetWriteDeadline(time.Time) error { d.calls++; return nil }

func TestMPDResultProgressExtendsWriteDeadline(t *testing.T) {
	d := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	body := &activeTransfer{writer: d, controller: http.NewResponseController(d)}
	for _, part := range []string{"12", "34", "56"} {
		if part == "56" {
			body.next = time.Now().Add(-time.Second)
		}
		if _, err := body.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	if d.calls != 2 || d.Body.String() != "123456" {
		t.Fatal("deadline did not follow progress")
	}
}
