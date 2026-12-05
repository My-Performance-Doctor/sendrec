## Why

`add-mpd-playback-media` (#53) lets the service caller get links to a recording's video, poster and captions, so it can play the recording in its own signed-in app. Each link is signed for five minutes. That is this fork's rule for every managed object link: `boundedMPDStorage` caps any longer request at five minutes.

A native player that is handed a five-minute link must be given a new source mid-play for any video longer than that. On iOS, replacing the source shows the clip's first frame for about half a second at every swap.

A longer link is not the answer:

- It breaks the five-minute rule.
- It widens the window after unpublishing, deletion or expiry in which an issued link still works. Today that window is at most five minutes.
- It is fragile. In the AWS deployment `internal/storage/storage.go` gets no static keys: the CDK stack sets no `S3_ACCESS_KEY`, so the SDK's default chain supplies the task role's temporary credentials. A link presigned with temporary credentials stops working when those credentials expire, whatever its own expiry says. The signer cannot tell how long the credentials it holds have left, so a link of an hour could die at any point in that hour. A five-minute link is exposed to this for at most five minutes.

### Simulator evidence

The app team ran this on 5 December on the iPhone simulator, with the app's unchanged player. It is simulator evidence, not proof on a device. The setup: a 10-minute faststart MP4, throttled so it took about 4.5 minutes to buffer; object links that answered 403 to any request started more than 40 seconds after issue; and a stable route that answered every request with a redirect and `Cache-Control: no-store` to a fresh link.

- Straight play past the link's life was continuous. The player holds one long range request open, and a link is judged when a request starts.
- New range requests mostly went back through the stable URL. Occasionally one went straight to the most recent object link while it was still valid.
- A seek into unbuffered video, after every link had died, went through the stable URL to a fresh link, and playback resumed. 302, 303 and 307 behaved the same.
- A request that hit a dead object link got 403. In the same second the player returned to the stable URL, got a fresh link and played on with no visible hitch.
- Not tested: backgrounding and return, picture in picture, mobile data, AirPlay and a real device.

## What Changes

- **A stable playback URL.** A new unauthenticated route, `GET` and `HEAD /api/mpd/playback/{playbackToken}`, on SendRec's own public host. Every request that passes its checks answers `302` with `Cache-Control: no-store`, `Referrer-Policy: no-referrer`, an empty body and a `Location` that is a fresh five-minute link to the recording's video. The link comes from the existing signer, through `boundedMPDStorage`. The five-minute rule does not change.
- **It is safer than a longer link.** Revocation is checked on every request, not once per link. No object link outlives five minutes. Unpublishing, deletion, expiry, a new media version or switching the email gate on stops the next range request, and an object link already issued lives out at most five minutes, as now.
- **Every request is checked again.** One scoped query, joined to the token row, re-checks all that `PlaybackMedia` checks today: the configured tenant and workspace, and a managed workspace; not deleted; `ready`; the token's media version; a normalized MP4; published; not expired; the link not closed (a password-required recording without its password, or a legacy link that is no longer current); and the email gate off. The route also refuses when `MPD_SERVICE_ENABLED` is off. Both routes read their gates from one shared function, so they cannot drift apart.
- **One refusal.** A refused gate, an unknown, malformed or expired token and a switched-off service all get the same `404` with a fixed body, `no-store` and `no-referrer`, so the route says nothing about why. A malformed token is refused by its form before any lookup. A failed lookup or a failed signing gets a generic `503`.
- **The token.** The existing service route `POST /api/integrations/mpd/videos/{videoId}/playback` mints it. That route keeps every check, its limiter and its logging. The token is 32 random bytes from `randomProof`, written as 64 lowercase hex characters, shown once in the response. SendRec stores only its SHA-256 digest (`tokenDigest`), with the video ID, media version, tenant, workspace, issue time and expiry. This follows the preview session in `mpd_preview.go`, migration `000073`. Expired rows are removed by the sweep that already removes expired preview handoffs and sessions, `mpd.CleanupExpired`, which the cleanup loop runs every 10 minutes in batches of up to 10,000 rows a statement.
- **A new token on every call.** Each playback call mints a new token. Older tokens for the same recording stay valid until they expire; minting does not revoke them.
- **The token's life** is `clamp(2 × durationSeconds + 300 s, 900 s, 3600 s)`, or 900 s when the length is unknown (`videos.duration` is 0). It is longer than the video because viewers pause. The cap can be an hour because the token is checked again on every request.
- **The response changes in place.** In the playback route's 200, `videoUrl` becomes the stable URL and `expiresAt` the token's expiry. `posterUrl` and `transcriptUrl` stay five-minute object links: a player fetches each once, at the start.
- **The token stays out of the application's logs.** `loggedPath` redacts the token segment, as it does for the share token on `/api/watch/…` paths. The handler logs the video ID from the token row (or a fixed placeholder when there is no row), the outcome and the status. Logs kept in front of the application are a separate matter: see "Logs in front of the application".
- **Rate limits.** The route sees every range request a player makes: about a dozen in two minutes for one throttled viewer in the test, and more on seeks. Two new instances of the existing limiter type: one keyed on the token's digest, 5 a second with bursts of 40, so one viewer scrubbing cannot starve others; and one keyed on client address for misses (malformed, unknown or expired tokens, gate refusals and failed lookups), 10 a second with bursts of 40, so guessing and a flood during a database fault are bounded. The per-token size is provisional: the app team will measure an aggressive scrub, and the number may change before this ships. Both sizes are named constants in one place. A `429` carries `Retry-After: 1`, `no-store`, `no-referrer` and the standard body. The wait is short because a player cannot read it: it sees only a failed range request.
- **No session, no view.** The route opens no playback session and records no view, as #53.
- **Four notes from #53's final review**, folded in as tasks: the README's 404 wording, the limiter test's 429 assertions, the scope of the "path value that is not a UUID" logging rule, and the limiter test's video bucket refill.

### What the code makes awkward

- **The existing limiter keys only on client address.** `ratelimit.Limiter.Middleware` always keys on `httputil.ClientIP`. Its bucket method, `allow(key string)`, takes any key but is unexported. The smallest extension is two exported methods on the same type: `Allow(key string) bool`, which spends a token as `allow` does, and `Exhausted(key string) bool`, which reports without spending that a key's bucket holds less than one token. `Middleware` does not change.
- **Guessing must be bounded before the lookup, and must allocate nothing.** Each guess is a fresh token, so a bucket keyed on the token does nothing against guessing, and creating one per guess would let a guesser fill memory. The order is: service switch; address limit (429); token form (spend the address bucket, 404); token limit (429, read without creating a bucket); one scoped lookup; on no live row, a failed lookup (503) or a refused gate, spend the address bucket and refuse; only then spend the token's bucket (429 when empty); sign; 302. `Exhausted` creates no bucket, so a token's bucket is created only once it has been found live and playable, and a gate refusal looks like an unknown token to the limits as well as in the answer. The address check reads before the lookup and spends after it, so requests in flight together can all pass it: in a local measurement, 2,000 concurrent unknown tokens against a burst of 40 typically made 42–44 lookups with an instant database, 294–373 with 1 ms lookups and 876–1,092 with 5 ms lookups; an independent review measured 40–84, 56–1,081 and 226–1,947. These are typical values, not bounds. This is accepted. Closing it would mean spending the address bucket before every lookup, live plays included, which would throttle viewers who share an address, or adding a refund. Once the bucket is empty, later requests are refused before the lookup only until the next refill, so under a sustained flood the steady state is roughly requests in flight × 10 lookups a second: with 5 ms lookups for 2 seconds, about 1,000 lookups with 50 workers and 3,600–4,000 with 200, against a nominal 60. Each extra lookup is one primary-key miss.
- **The shared limiter's 429 does not set `no-store`.** On #53's playback route the header comes from `Authenticate`, which runs first. The stable route has no `Authenticate`, so it sets `Cache-Control: no-store` and `Referrer-Policy: no-referrer` in its own first middleware, so every answer it gives carries both. The server's security headers already send `no-referrer` on every response; the route does not rely on them.
- **Limits are per task.** Buckets live in each task's memory, so a deployment with more than one task allows up to that multiple. This is true of every existing limiter.
- **chi does not answer `HEAD` for a `GET` route.** The route registers both, as the brand font route does.
- **`expiresAt` no longer bounds every link.** #53's README says `expiresAt` is "no later than the links' own expiry". After this change, poster and captions links expire five minutes after issue, earlier than `expiresAt`. A caller that needs them again must call the playback route again.

## Capabilities

### New Capabilities

- `mpd-stable-playback-url`: the stable playback URL, its token, its checks, its limits and its logging.

### Modified Capabilities

- `mpd-playback-media` (from `add-mpd-playback-media`, not yet archived, so there is no base spec to write a delta against): `videoUrl` and `expiresAt` change meaning, and the response now creates a token row. Task 1.6 amends that change's spec text if it is still open when this is applied, or this change gains a MODIFIED delta if it has been archived by then.

## Compatibility and rollout order

#53's contract has no consumer in production yet. The only caller's adapter refuses a playback answer unless the video ID and media version match, `contentType` is `video/mp4`, every link is https, the origins of `videoUrl` and `posterUrl` are on its configured allow-list, and `expiresAt` is no later than five minutes, plus clock skew, from now. Otherwise it treats the answer as unusable and falls back to the patient link.

Today's caller would therefore reject the new answer on two counts: `videoUrl` has an origin it does not list for the video, and `expiresAt` is beyond five minutes. It would fail closed to the patient link. Before this change is deployed, the caller must:

- accept an `expiresAt` up to the token's cap, an hour plus clock skew, and
- list SendRec's own public origin for the video, beside the storage origin it lists for the poster.

So the rollout order is the caller first, then this change. Because a caller that has not been updated fails closed, changing `videoUrl` in place is safe. A new field is the alternative (open question 3).

SendRec builds the stable URL as it builds every absolute public URL today: from `BASE_URL`, held as the video handler's `baseURL`, as preview URLs (`baseURL + "/mpd-preview#…"`) and watch links (`sharelink.Watch(baseURL, …)`) are. The CDK stack sets `BASE_URL` to the custom domain when there is one, and to the CloudFront hostname otherwise.

## A token that expires mid-play

The caller's app asks for playback again as `expiresAt` nears and is given a new stable URL. Changing to it is a source swap, with the first-frame flash described above. With the proposed life, at least twice the video's length plus five minutes, this should be rare. Below the cap, it needs pauses adding up to more than the video's length plus five minutes. The cap applies to videos over about 27 minutes (1,650 seconds); for those, it needs pauses adding up to more than the hour less the video's length, so a video close to an hour long has little room. A recording of an hour or more always needs at least one swap; open question 1 covers this. The app covers it by holding the current frame over the swap.

## What a player sees when it is refused

A player cannot read a status. After a 404 mid-play, because the recording was unpublished, deleted, given new media or gated, or because the token expired, the next range request fails. After a 429 the player also sees only a failed range request, and cannot tell it from a 404. Bytes already buffered keep playing. The caller's app recovers by asking for playback again, which either gives a new stable URL or says why the recording cannot play.

## How large the table can grow

There is one row per playback call. The playback route's own limiter bounds how fast rows can be created: 10 a second with bursts of 40 per client address, in each task. That is at most about 36,000 rows an hour per caller address per task, and at most about 6,000 in each 10-minute sweep interval. The sweep removes up to 10,000 expired rows a tick, so it keeps up with one caller address on one task at full rate. Every row expires within an hour, so the table never holds more than about an hour of calls, whatever happens. A real caller asks once when a video opens and again only as a token nears expiry, far below the limit.

A cap per recording is not worth adding. It would need a count or a delete on every call, and it would not lower the bound the limiter and the expiry already set. The simplest position is to rely on the limiter, the expiry and the sweep.

## Logs in front of the application

The token is in the URL path. Anything in front of the application that keeps access logs records request paths, and so would record the token. It records the share token in watch-page paths today in exactly the same way. A token in such a log is usable until it expires, at most an hour, while the recording stays playable.

This repository's CDK stack, `infrastructure/src/main/java/com/mpd/sendrec/infrastructure/SendRecStack.java`, turns on none of these:

- **CloudFront standard logs:** not enabled. The distribution (lines 174–188) sets no `enableLogging`, `logBucket` or `logFilePrefix`, and the CDK default is off.
- **CloudFront real-time logs:** not enabled. No real-time log configuration is attached to the behaviour (lines 175–186).
- **WAF:** none. The distribution sets no `webAclId`, and the stack has no web ACL or WAF logging configuration.
- **ALB access logs:** not enabled. The load balancer (lines 153–160) does not call `logAccessLogs`. Its only attribute set is the forwarded-for mode (line 163).
- **VPC flow logs:** the stack creates none. The VPC is an existing one it looks up (lines 116 and 533–537). Flow logs carry addresses and ports, never paths, so they could not hold the token.
- **S3 server access logs** on the recordings bucket: not enabled (lines 120–129). They would record object requests, not the stable route's path.
- **The application's own log group** (lines 320–322, one month's retention) receives only what the application writes, which `loggedPath` and the handler keep free of the token.

The application cannot redact a log kept in front of it. This proposal therefore adds no requirement for it. It accepts this exposure as the share token's exposure is accepted today, rather than shortening the token life or treating this path differently. If the owner finds such a log, the honest position is the same: whoever can read it can play that recording until the token expires. Open question 7 asks.

## What a leaked token gives

The video of one recording, at one media version, for the token's remaining life, and only while the recording stays playable. It does not reach the poster, the captions, other recordings or any other route. A holder can mint nothing and reach nothing else: no other recording, no poster or captions, no API route. Like the service route that mints it, it bypasses the recording's passcode by design: the caller authenticates its own viewer. Anyone holding a redirect target can download that one object until the link expires, as with #53. This is not copy protection.

The stable URL appears in the playback route's response body to the caller. The caller must treat it as a secret for its life and keep it out of its own logs, as it must for today's signed links.

A token can also leak through a log kept in front of SendRec that records request paths, as described under "Logs in front of the application".

## What the design depends on

- **Storage answers an expired link with a plain 403.** The storage layer is Amazon S3 through the AWS SDK for Go v2 presigner, path style. S3 answers a request on an expired presigned link with 403.
- **Nothing in front of the bucket judges or caches links differently.** In this repository's CDK stack, presigned links point straight at the regional S3 endpoint: `S3_PUBLIC_ENDPOINT` is `https://s3.<region>.amazonaws.com`. No CDN sits in front of the recordings bucket. CloudFront fronts only the application. Its one behaviour uses `CachePolicy.CACHING_DISABLED`, and its viewer-request function only refuses other addresses while bootstrap mode is on. So CloudFront will not cache the stable route's redirect, and nothing re-validates a signed link before S3 does. This is true of the code; the owner should confirm that no deployment has a front added outside this stack (open question 4).
- **The route answers quickly.** A player returns to it mid-play. The route makes one indexed lookup and one local presign, with no call to MPD, and no other work.

## Alternatives considered

- **A longer object link.** Rejected for the reasons in Why.
- **A stateless HMAC token** (the claims and an expiry, signed with a server key). It needs no table and no migration. It was rejected: it needs a new long-lived signing secret to manage and rotate, and it gives no way to revoke one token, or every token for a recording, before it expires.
- **SendRec proxying the bytes.** It would hide storage completely, but it would carry every byte of video through the application tasks and CloudFront. The redirect keeps bytes on S3.

## Impact

- A new migration, `000087_mpd_playback_tokens` (the next free number now; take the next free one when applied):

  ```sql
  CREATE TABLE mpd_playback_tokens (
   token_hash TEXT PRIMARY KEY,
   video_id UUID NOT NULL,
   media_version INTEGER NOT NULL,
   tenant_id UUID NOT NULL,
   workspace_id UUID NOT NULL,
   issued_at TIMESTAMPTZ NOT NULL DEFAULT now(),
   expires_at TIMESTAMPTZ NOT NULL,
   CHECK (expires_at > issued_at)
  );
  CREATE INDEX mpd_playback_tokens_expires ON mpd_playback_tokens(expires_at);
  ```

  The columns' types match `mpd_video_state.tenant_id` and `videos.organization_id`, both `UUID`. The down migration drops the table: every outstanding stable URL stops working, and callers fall back to asking again.
- `internal/video`: the token minting in `PlaybackMedia`, the new handler and the shared gate function. `internal/mpd/cleanup.go`: one more statement. `internal/ratelimit`: two exported methods. `internal/server`: the route, its limiters and `loggedPath`.
- Tests, `docs/mpd/README.md` and `docs/mpd/contracts.json`.
- No new setting. The route is off when `MPD_SERVICE_ENABLED` is off.

## Open questions for the service's owner

1. **Token life cap.** An hour is proposed. A shorter cap means a viewer who pauses longer must have the caller ask again.
2. **Limiter sizes.** 5 a second with bursts of 40 per token, and 10 a second with bursts of 40 per address for misses. Both are starting points. The per-token size is provisional until the app team has measured an aggressive scrub.
3. **In place or a new field.** `videoUrl` changes meaning in place. That is safe because today's caller fails closed to the patient link when it sees the new answer, and it must be updated first anyway. The alternative is a new field, such as `streamUrl`, beside an unchanged `videoUrl` and a five-minute `expiresAt`. It would let caller and service deploy in either order, at the cost of two video fields with different rules. The proposal's reviewer agrees with changing `videoUrl` in place.
4. **Anything in front of storage.** The CDK stack has nothing in front of the recordings bucket. Please confirm that no deployment adds a CDN, proxy or other layer there.
5. **HEAD.** Is `HEAD` wanted? It is proposed because a player may probe the source first. It runs the same checks and answers the same redirect.
6. **OPTIONS and CORS.** The route itself answers only `GET` and `HEAD`. The router-wide CORS middleware still covers it, as it covers every `/api/` path: while MPD staff sign-in (`MPD_IDENTITY_ENABLED`) is on and a request's `Origin` is one of `MPD_ALLOWED_ORIGINS`, the answer carries `Access-Control-Allow-Origin` with that origin and `Vary: Origin`, and an `OPTIONS` preflight from that origin is answered `204` before the route, allowing the methods and headers it allows for every `/api/` path. It never sends `Access-Control-Allow-Credentials`. Other origins get no CORS headers. The native player does not use CORS. Should the stable route be excluded?
7. **Access logs in front of the application.** Does any access logging in front of the application, inside or outside this stack, record request paths? Examples are CloudFront standard or real-time logs, ALB access logs, a WAF or a proxy. If so, who can read it? This stack enables none, but a deployment can add them outside it.

## Approval and delivery

The code implements `tasks.md` in the same pull request. `CLAUDE.md` asks for the maintainer's review, which is still requested before merge. A human merges it.
