## 1. Tokens and the playback route

- [x] 1.1 Add migration `000087_mpd_playback_tokens` (or the next free number) with the table and expiry index in the proposal. Match `tenant_id` and `workspace_id` types to `mpd_video_state.tenant_id` and `videos.organization_id`. The down migration drops the table.
- [x] 1.2 Add the expired-row delete for `mpd_playback_tokens` to `mpd.CleanupExpired`, in the same bounded `LIMIT $1 FOR UPDATE SKIP LOCKED` form as the preview rows. Test against PostgreSQL that an expired row is deleted and a live one kept.
- [x] 1.3 Move the playback gates (scope, deleted, ready, media version, normalized MP4, `patientLinkClosed`, `managedLinkBlocked`, email gate) into one function that both routes call. Keep the playback route's existing statuses and messages, and its existing tests passing unchanged.
- [x] 1.4 In `PlaybackMedia`, after every check passes, mint a token with `randomProof`, insert its `tokenDigest` row with the life `clamp(2 × duration + 300, 900, 3600)` seconds, and answer `videoUrl` = `baseURL + "/api/mpd/playback/" + token` and `expiresAt` = the token's expiry. Keep poster and captions as five-minute links. A failed insert answers 503 `media unavailable` with no links. Test the three life cases (60 s or unknown, 600 s, 3,000 s), that refusals write no row, that two calls give two live tokens, and that the stored row holds the digest, not the token.
- [x] 1.5 Never log the token or `videoUrl` from the playback route. Extend its log test to assert both are absent.
- [x] 1.6 Amend `add-mpd-playback-media`'s spec text for the new `videoUrl` and `expiresAt` meaning if that change is still open; otherwise add a MODIFIED delta for `mpd-playback-media` here.

## 2. The stable route

- [x] 2.1 Add `Allow(key string) bool` and `Exhausted(key string) bool` to `ratelimit.Limiter`, leaving `Middleware` unchanged. Unit test both, including that `Exhausted` spends nothing.
- [x] 2.2 Register `GET` and `HEAD /api/mpd/playback/{playbackToken}` with a first middleware that sets `Cache-Control: no-store` and `Referrer-Policy: no-referrer`, and two new limiters: per token digest (5/s, burst 40, provisional) and per client address for misses (10/s, burst 40), their sizes named constants in one place, with test setters as `SetMPDPlaybackRefill` does.
- [x] 2.3 Write the handler, in this order: service switch; address limit (429); token form (spend the address bucket, 404); token limit (429, read without creating a bucket); one scoped lookup; on no live row, a failed lookup (503) or a refused gate, spend the address bucket and refuse; only then spend the token's bucket (429 when empty); sign; 302. The lookup is one scoped query joined to the live token row and the configured tenant and workspace; signing uses the existing bounded signer for five minutes; the 302 has an empty body. Uniform 404 for every refusal, 503 for a failed lookup or signing, `Retry-After: 1` on 429. Refuse when `MPD_SERVICE_ENABLED` is off.
- [x] 2.4 Log one handler line per request with the video ID from the token row or a fixed placeholder, the outcome and the status.

## 3. Stable route tests

- [x] 3.1 A live token answers 302, `no-store`, `no-referrer`, an empty body and a `Location` signed for 300 seconds; two requests give two signed links; `HEAD` answers the same; no session, event or view is written.
- [x] 3.2 One test per gate, each refused with the uniform 404: other tenant, other workspace, workspace no longer managed, deleted, not ready, other media version, not normalized, not MP4, unpublished, share expired, password required without a password, legacy link no longer current, email gate on, service switched off.
- [x] 3.3 Unpublish takes effect on the next request: redirect, unpublish, then the next request with the same token gets the uniform 404.
- [x] 3.4 Unknown, malformed (wrong length, upper case, non-hex) and expired tokens get byte-identical answers to a gate refusal. A malformed token makes no database query.
- [x] 3.5 A failed lookup and a failed signing each give 503 with no `Location`.
- [x] 3.9 Review follow-ups: an expired token refused while its recording still plays; a failed token insert gives 503 with no links; a token row forged with another tenant or workspace is refused by its own predicates; a gate refusal spends the address bucket and not the token's; a spent token is refused before its lookup; a failed lookup spends the address bucket; `videoUrl` has one slash after a `BASE_URL` with a trailing one; other shapes and methods are the router's, with no lookup.
- [x] 3.8 Every answer from the stable route (302, 404, 429 and 503) carries `Cache-Control: no-store` and `Referrer-Policy: no-referrer`.
- [x] 3.6 Log redaction: the raw token appears in neither the access log line nor the handler line, for a redirect, a refusal and a malformed token. `loggedPath("/api/mpd/playback/<token>")` is `/api/mpd/playback/{redacted}`.
- [x] 3.7 Limiters: one token's spent bucket gives 429 while another token from the same address is redirected; an address's spent miss bucket gives 429 with no database query; each 429 carries `Retry-After: 1`, `Cache-Control: no-store` and `{"error":"too many requests"}`; a storm of well-formed unknown tokens creates no token buckets, asserted on the token limiter's bucket count. Set refills negligible, as the playback route's limiter test does.

## 4. Logging

- [x] 4.1 Add `/api/mpd/playback/` to `loggedPath`'s token-bearing prefixes, so it logs `/api/mpd/playback/{redacted}`.

## 5. Notes from #53's final review

- [x] 5.1 `docs/mpd/README.md`: the playback route's 404 is for an ID "not a UUID in its canonical 36-character hyphenated form".
- [x] 5.2 `TestMPDPlaybackRouteHasItsOwnRateLimit` asserts `Retry-After`, `Cache-Control: no-store` and the body on its 429.
- [x] 5.3 Make `loggedPath` write `/api/integrations/mpd/videos/{invalid}/…` when the ID segment is not a canonical UUID, keeping canonical IDs. The sentence that SendRec "SHALL NOT log … a path value that is not a UUID" then holds for the access log as well as the handler's line, so it needs no rescoping. Test that a share-token-shaped ID is absent from the access log.
- [x] 5.4 Give the video bucket a test refill setter and set it negligible in `TestMPDPlaybackRouteHasItsOwnRateLimit`, as the playback bucket's is.

## 6. Contract documents

- [x] 6.1 `docs/mpd/README.md`: the stable URL and its checks; `videoUrl` and `expiresAt`'s new meaning; that poster and captions links expire after five minutes, before `expiresAt`; that a new token is minted on every call; the token life; the rollout order (caller first); the limits, the per-token one provisional; what a player sees after a 404 or a 429 mid-play (a failed range request, the two indistinguishable); and what a leaked token gives. Add the route to the public access inventory.
- [x] 6.2 `docs/mpd/contracts.json`: describe `videoUrl` as the stable URL and `expiresAt` as the token's expiry; change the example to a stable URL on a synthetic SendRec host and an expiry beyond five minutes.

## 7. Close out

- [ ] 7.1 The service's owner agrees to the proposal and answers its open questions.
- [ ] 7.2 The caller accepts an expiry up to the token's cap and lists SendRec's own origin for the video before this is deployed.
- [ ] 7.3 After merge and promotion, play a synthetic staging recording through the stable URL past five minutes, seek into unbuffered video, unpublish it and check the next request is refused. Also: a range request that goes straight to a dead object link and recovers through the stable URL, read from the service's own log lines (stable-route hits after a gap longer than five minutes); and a token that expires while the video is paused, then play.
