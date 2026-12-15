## ADDED Requirements

### Requirement: The playback route returns a stable video URL
SendRec SHALL answer a successful service-credential playback request with a `videoUrl` that is a stable URL on its own public host, built from `BASE_URL`, and an `expiresAt` that is that URL's token expiry. It SHALL keep `posterUrl` and `transcriptUrl` as object links signed for at most five minutes. The playback route SHALL keep its existing checks, rate limit and logging.

#### Scenario: A published recording
- **WHEN** the service caller asks for playback of a ready, published, normalized MP4 recording at its current media version
- **THEN** `videoUrl` is `{BASE_URL}/api/mpd/playback/{playbackToken}`, `expiresAt` is the token's expiry, and `posterUrl` and `transcriptUrl` are five-minute object links or null

#### Scenario: A refused playback request
- **WHEN** the playback route refuses a request for any reason
- **THEN** no token is minted and no token row is written

#### Scenario: Two playback calls for one recording
- **WHEN** the caller asks for playback of the same recording twice
- **THEN** each answer carries a different token, and the first token stays valid until its own expiry

### Requirement: Playback tokens are random, shown once and stored only as a digest
SendRec SHALL mint each playback token from 32 random bytes, written as 64 lowercase hex characters, and SHALL return it only in the playback response. It SHALL store only the token's SHA-256 digest, with the video ID, media version, tenant, workspace, issue time and expiry. The expiry SHALL be `clamp(2 × durationSeconds + 300 s, 900 s, 3600 s)` after issue, or 900 seconds when the recording has no stored length.

#### Scenario: A ten-minute recording
- **WHEN** a token is minted for a recording of 600 seconds
- **THEN** it expires 1,500 seconds after issue

#### Scenario: A short or unknown length
- **WHEN** a token is minted for a recording of 60 seconds or of unknown length
- **THEN** it expires 900 seconds after issue

#### Scenario: A long recording
- **WHEN** a token is minted for a recording of 3,000 seconds
- **THEN** it expires 3,600 seconds after issue

#### Scenario: The stored row
- **WHEN** a token is minted
- **THEN** the database holds its digest and not the token

### Requirement: The stable URL redirects to a fresh five-minute link
SendRec SHALL answer `GET` and `HEAD` on `/api/mpd/playback/{playbackToken}`, without any credential, with `302`, `Cache-Control: no-store`, `Referrer-Policy: no-referrer`, an empty body and a `Location` that is a newly signed link to the token's recording video, valid for at most five minutes. It SHALL open no playback session and record no view.

#### Scenario: A live token
- **WHEN** a player requests the stable URL with a live token for a recording that is still playable
- **THEN** SendRec answers 302 to a newly signed five-minute link to the video, with `no-store`, `no-referrer` and an empty body

#### Scenario: Repeated requests
- **WHEN** a player requests the same stable URL twice
- **THEN** each answer carries a newly signed link

#### Scenario: HEAD
- **WHEN** a player sends `HEAD` to the stable URL
- **THEN** SendRec runs the same checks and gives the same answer as for `GET`

#### Scenario: Every answer keeps the URL to itself
- **WHEN** the stable route answers 302, 404, 429 or 503
- **THEN** the answer carries `Cache-Control: no-store` and `Referrer-Policy: no-referrer`

#### Scenario: No session or view
- **WHEN** SendRec redirects a stable URL
- **THEN** no playback session, playback event or view is recorded

### Requirement: Every stable URL request is checked again
SendRec SHALL check each stable URL request, in one scoped query joined to the token row, against the same gates as the playback route: the configured tenant and workspace, and a managed workspace; not deleted; `ready`; the token's media version; a normalized MP4; published; not expired; the link not closed; and the email gate off. It SHALL also require a live token and `MPD_SERVICE_ENABLED`. The playback route and the stable route SHALL read these gates from one shared function.

#### Scenario: Unpublishing takes effect on the next request
- **WHEN** a recording is unpublished after its token was minted
- **THEN** the next request to its stable URL is refused, while an object link already issued lives out at most five minutes

#### Scenario: Each gate
- **WHEN** the recording is deleted, not ready, at another media version, not a normalized MP4, unpublished, expired, password-required without a password, a legacy link that is no longer current, email-gated, or no longer in the configured tenant, workspace or a managed workspace
- **THEN** the stable URL is refused

#### Scenario: The service is switched off
- **WHEN** `MPD_SERVICE_ENABLED` is off
- **THEN** every stable URL is refused

### Requirement: Stable URL refusals reveal nothing
SendRec SHALL answer every refusal of a `GET` or `HEAD` on `/api/mpd/playback/{playbackToken}`, whether a gate failed or the token is unknown, malformed or expired, with `404`, the same fixed body, `Cache-Control: no-store` and `Referrer-Policy: no-referrer`. It SHALL refuse a token that is not 64 lowercase hex characters by its form, before any lookup. It SHALL answer `503` with a generic body and `no-store` when the lookup or the signing fails.

#### Scenario: Refusals are identical
- **WHEN** one request has an unknown token, another a malformed one, another an expired one and another a token for an unpublished recording
- **THEN** all four answers have the same status, headers and body

#### Scenario: A malformed token
- **WHEN** the path token is not 64 lowercase hex characters
- **THEN** SendRec answers the uniform 404 without querying the database

#### Scenario: Other shapes are the router's
- **WHEN** a request has an empty token or a further path segment, or uses a method other than `GET` or `HEAD`
- **THEN** it does not reach the route and gets the router's own answer, with no lookup and no token in the log, not the route's uniform 404: without web files a 404, or a 405 for another method, with the path redacted in the access log; with web files, a GET or HEAD gets 200 with the web app's shell and no `no-store`, and the access log records `path=/`

#### Scenario: The database cannot be read
- **WHEN** the lookup fails for a reason other than finding no row
- **THEN** SendRec answers 503 with no `Location`

### Requirement: Playback tokens stay out of the application's logs
SendRec SHALL NOT write a playback token to any log it writes itself. The access log SHALL record the stable route's path as `/api/mpd/playback/{redacted}`. The handler SHALL log the video ID from the token row, or a fixed placeholder when there is no row, with the outcome and the status, and SHALL NOT log the redirect target.

#### Scenario: A redirected request
- **WHEN** a stable URL request is redirected
- **THEN** neither the access log line nor the handler's line contains the token or the signed link

#### Scenario: A refused request
- **WHEN** a stable URL request with an unknown or malformed token is refused
- **THEN** neither log line contains the token, and the handler's line names the placeholder

### Requirement: The stable route is rate limited by token and by address
SendRec SHALL limit stable URL requests per token digest (5 a second with bursts of 40, provisional) and SHALL limit misses per client address (10 a second with bursts of 40): malformed, unknown or expired tokens, tokens refused by a gate, and failed lookups. A refused request SHALL get `429` with `Retry-After: 1`, `Cache-Control: no-store`, `Referrer-Policy: no-referrer` and the body `{"error":"too many requests"}`.

#### Scenario: One viewer scrubbing
- **WHEN** one token spends its bucket
- **THEN** further requests with that token get 429, and another live token from the same address is still redirected

#### Scenario: Guessing tokens
- **WHEN** one address sends more unknown or malformed tokens than its bucket allows
- **THEN** its further requests get 429 without a database lookup

#### Scenario: The 429 answer
- **WHEN** either limiter refuses a request
- **THEN** the answer carries `Retry-After: 1`, `Cache-Control: no-store`, `Referrer-Policy: no-referrer` and the standard body

### Requirement: The stable route takes its steps in order
SendRec SHALL check, in order: the service switch; the address's miss bucket; the token's form; the token's own bucket, read without creating it; the one scoped lookup. A miss, a failed lookup or a refused gate SHALL spend the address's bucket. Only a live token that passes every gate SHALL spend, and so create, its own bucket, before SendRec signs.

#### Scenario: Unknown tokens allocate nothing
- **WHEN** one address sends many well-formed tokens that match no live row
- **THEN** no bucket is created for any of those tokens, and only the address's miss bucket is spent

#### Scenario: A gate refusal looks like an unknown token
- **WHEN** a live token's recording fails a gate
- **THEN** the answer is the uniform 404, the address's bucket is spent and the token's is not, as for an unknown token

#### Scenario: A token that has spent its bucket
- **WHEN** a live token's bucket is empty
- **THEN** SendRec answers 429 without a lookup, though requests for that token in flight together can all reach the lookup, since the bucket is read before it and spent after; signing never exceeds the bucket

#### Scenario: A failed lookup
- **WHEN** a lookup fails, including a request the client abandoned or that timed out mid-lookup
- **THEN** it spends the address's bucket, and once that is empty live tokens from that address are refused too, more often when the database is slow

### Requirement: Expired playback tokens are removed
SendRec SHALL delete expired playback token rows in the existing expiry sweep, in bounded batches, as it deletes expired preview sessions.

#### Scenario: The sweep runs
- **WHEN** the sweep runs after a token's expiry
- **THEN** that token's row is deleted and live rows remain
