# MPD recording integration

SendRec owns staff recording, uploads, media processing and captions. mpd-api owns patient claims, clinical reports, timeline entries and watched status. No patient association belongs in a SendRec request.

The three integration switches default to false. Jeff is reviewing mpd-api PR 211 separately; this implementation does not require or perform its merge. Human review, matching staging configuration and production rollout approval remain separate steps.

## Identity and recording API

Native login starts at `GET /api/auth/mpd/login`. Cognito returns to the fixed callback. The browser redeems the short, one-use `mpd_code` fragment through same-origin `POST /api/auth/mpd/handoff`. State, nonce, PKCE and a browser cookie bind that flow. Bearer credentials never travel in redirect URLs.

A future client exchanges an approved Cognito staff access token through `POST /api/auth/mpd/session`, with its exact configured Origin. The response contains an in-memory SendRec access token. Cross-origin clients receive no refresh cookie. They renew with a current Cognito token. Native renewal uses `/api/auth/refresh`, encrypted server-side Cognito credentials and current MPD authorization.

Sessions enforce the `/api/v1/staff/video-access` response, bounded by its `validUntil` and 30 seconds. Expired grants fail closed during outages. A managed session cannot use personal scope, a different workspace header, old API keys or local password login to expand access. Offboarding retains media.

The grant can carry a `profile` with `displayName` and `photoVersion`. On sign-in and when an API request refreshes the grant, SendRec copies the name to the user. The refresh endpoint's own grant read leaves this to the next request, because it runs inside a transaction. When `photoVersion` changes, SendRec reads `GET {MPD_ACCESS_URL}/photo` with the same token, off the request path and one read at a time per user. It keeps only a JPEG of at most 64 KiB and 512 px a side whose `ETag` is the quoted `photoVersion`, so a lagging read cannot store an old photo under a new version. SendRec re-encodes the JPEG, so no EXIF or other metadata segment reaches a patient's page. The version the latest grant names is kept in `mpd_staff_photos.want_version`, so both tasks agree on it: a read stores its photo only while that is still the wanted version, a grant that changes or removes the photo during a read wins over that read, and a newer version named during a read is read next. Managed watch pages show that photo beside the name, inline in the page, and show initials without a photo. A null `photoVersion` removes the photo. A null, missing or bad name (blank, over 100 bytes, control or format characters such as U+202E, or not a string) keeps the last name. A missing or bad `photoVersion` makes SendRec ignore the whole profile. A failed photo read keeps the stored photo. A 400, 404, 410 or 422 means mpd-api has no such photo, so SendRec logs it once and does not read that version again; any other failure, including 401, 403, 408, 429, a 5xx or a network error, is read again after five minutes. Each read is bounded by the 5-second HTTP client. None of these blocks access. A grant without a profile, from an older mpd-api, changes nothing. A change in Staff OS reaches watch pages when that staff member next uses SendRec. mpd-api sends no departure signal, and a profile with a null name and a null photo can belong to an active staff member, so SendRec never infers that a staff member has left. An offboarded staff member keeps their last name and photo on their videos until an operator runs, with their SendRec user ID:

```sql
BEGIN;
DELETE FROM mpd_staff_photos WHERE user_id = '<user id>';
UPDATE users SET name = 'MPD staff', updated_at = now() WHERE id = '<user id>' AND id IN (SELECT user_id FROM mpd_external_identities);
COMMIT;
```


| Operation | Request | Authorization |
|---|---|---|
| Record | `POST /api/videos`, title, duration, fileSize, contentType and optional webcam size/type | `record` |
| Upload MP4/WebM | `POST /api/videos/upload`, title, fileSize, contentType | `record` |
| Renew pending upload | `POST /api/videos/{id}/upload-url`, kind screen/webcam, fileSize, contentType | Owned pending recording and `record` |
| Finalize | `PATCH /api/videos/{id}`, status ready | Owned pending recording and `record` |
| Read managed state | `GET /api/videos/{id}/mpd` | `read` |
| Private preview | `POST /api/videos/{id}/preview`, exact origin and random nonce | `read` |
| Password | `PUT /api/videos/{id}/password`, existing password request | `manageOwn` or `manageWorkspace` |
| Publish | `PUT /api/videos/{id}/publication`, mediaVersion and published | `manageOwn` or `manageWorkspace` |

Upload bytes go directly to storage. PUT links retain their bounded 30-minute lifetime. Managed uploads require the signed `If-None-Match: *` header, so a retained link cannot replace an existing object. See [AWS conditional-write semantics](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes.html). An upload renewal can return `uploaded: true` after checking the stored size and content type. The client then finalizes that recording without another PUT. Finalization retries preserve the first accepted result. Clients renew the camera link after a slow screen upload and retain the take, pending recording ID and upload progress through authorization/network failure. Signing in through another tab then retrying recovers the original take. Only intentional discard deletes it.

Managed recordings start unpublished. The standalone UI offers a private preview and publication controls; it disables copy/share until publication succeeds. The configured password policy applies before publication. Removing a password unpublishes the recording. A media-changing edit advances its version and unpublishes it again. When mpd-api claims a recording it applies the patient's password policy and publishes through the adapter API itself, so a client in the results workflow never publishes.

Preview URLs carry a one-use handoff and nonce in the fragment. The preview redeems them with a same-origin POST, then uses a short video/version/session-bound proof. A future client may open that URL directly or pass its handoff through the exact-origin, nonce-bound embed exchange. The proof grants private preview; the native classification cookie only identifies staff viewing context. Every preview renewal repeats current staff authorization.

The redeem checks the staff session and the recording first, holding no transaction, lock or connection while it calls out to MPD, then spends the handoff and opens the preview session in one statement that checks the handoff is still unspent, unexpired and for the same recording. Refusals carry a `code` in the body as well as the status: `closed` (410: spent, expired, deleted or changed), `signed_out` (403: the staff session ended), `unavailable` (503, or 409 not ready yet: a passing fault, which leaves the handoff unspent) and `invalid` (400, or 403 for an origin that is not allowed). The metadata, preview-link and publication endpoints check the staff capability before they look the recording up, answer a deleted or unknown recording with their own 403 as before, and answer a database fault with 503. Renewals answer as the redeem does. The page retries a passing step once (the media URL and its load together, and a new playback session on its own, including the first one) before it stops, and once stopped it neither renews nor opens a session. A renewal keeps the position and paused state the viewer has when the new URL arrives, so a pause or seek while a failed request waits for its retry stays. A retried redeem that answers `closed` after a passing failure may have been spent by the first attempt, whose answer was lost, so the page reports the first failure. It never puts the one-use handoff back in the address; after a passing fault it sends staff back to Staff OS, which can reopen the unspent handoff. A failed Cognito key fetch is a passing fault (503), not a denial. Opened on its own, the preview names the recording with its date in the clinic's time zone, `MPD_CLINIC_TIMEZONE`, default `Australia/Sydney`; an invalid zone stops the service at startup. The CDK stack does not set it, so deployed services use the default.

## Public access inventory

Persisted media policy remains active when the integration switches or deployment workspace configuration are removed. Rollback must never restore public access to an unpublished recording.

| Registered route | Policy |
|---|---|
| `/{shareToken}`, `/watch/{shareToken}`, `/embed/{shareToken}` | Publication required; existing password/email forms apply, titled "Protected video" instead of the recording title. The short path matches only share token shapes, and generated links use it |
| `/api/watch/{shareToken}` | Publication, password, email and expiry checks |
| `/api/watch/{shareToken}/download` | Never returns a link: share links offer no download, and a database check keeps every recording's downloads off |
| `/api/watch/{shareToken}/thumbnail` | Publication and per-video access |
| `/api/videos/{shareToken}/oembed` | No unpublished or password-protected metadata disclosure |
| Watch `/verify`, `/identify`, `/comments`, `/cta-click`, `/milestone`, `/segments` | Publication required; protected operations require per-video access |
| `/watch/playlist/{shareToken}`, `/embed/playlist/{shareToken}` | Every managed item must pass its own publication/password/email/expiry policy, then playlist policy |
| Playlist `/verify`, `/identify` | No playlist token bypass of a managed item's policy |
| Watch `/renew`, `/playback-session`, `/playback-start` | Publication, password, email and expiry rechecked |

Share password checks are limited per address and per video. After 10 wrong passwords for one video within 15 minutes of the first, `/verify` answers 429 for the rest of that 15-minute window without checking the password, whatever address the request comes from. Viewers who already passed the form keep watching. Anyone holding the link can trigger this lock, so a viewer may have to wait up to 15 minutes.

### Patient pages

A managed recording's link is opened by a patient, usually on a phone, so `internal/video/mpd_pages.go` gives it MPD's pages. The password page asks for a video code. It accepts any case, spacing or missing hyphens, finds a code in a whole pasted message and opens the video once the code is complete. Anything else stays as entered. An unpublished, deleted or expired managed link, or an unknown link, shows one page that does not say which it was. The watch page takes MPD's look through the custom CSS slot. Its footer links to this repository's source in place of SendRec's credit, which keeps the AGPL offer of source on the page patients use. Unmanaged shares keep SendRec's pages, and `MPD_SERVICE_ENABLED` decides the page for an unknown link.

Headings name TT Neoris first and Geist after it. The font's licence keeps it out of this public repository: the server serves `/fonts/brand/tt-neoris-demibold.ttf` from `BRAND_FONT_DIR`, which MPD's private base image is meant to fill, and answers 404 without it, so headings fall back to Geist. The only copy found so far, in Staff OS, is a trial build, so no image carries it yet.

When mpd-api has sent a patient summary for the recording's current media version, the watch page shows it in a Summary tab above the transcript, with its points under "In this video". Each point plays the video from its start time. A managed page never shows SendRec's own AI summary or chapters, and new media hides a summary until mpd-api sends one for it.

Playback/download GET links expire within five minutes. Watch, embed and playlist players renew them and preserve position and paused state. Denied renewal stops playback. Managed library/detail uses the private preview player; download clicks request a fresh authorized link.

## Backend service API

The deployment stores one or two SHA-256 service-token verifiers for rotation. The caller keeps the original high-entropy token in Secrets Manager. A service token can only read metadata/captions, get short-lived playback links, or set password, publication or the patient summary for the configured workspace. It cannot act as staff, record, delete or administer workspaces.

`GET /api/integrations/mpd/videos/{videoId}` and `/transcript` return the strict shapes in [contracts.json](contracts.json). Transcript responses include the published media and transcript versions and bounded VTT text.

Both PUT endpoints require `Idempotency-Key` and a positive `X-MPD-Work-Version`. Password bodies contain `mediaVersion` and nullable `password`; publication bodies contain `mediaVersion` and `published`. A database transaction locks the current recording, rejects lower work versions and stale media, applies the mutation and stores its receipt. Reusing an effect key with another body returns 409. A valid replay advances the work fence and returns the original receipt without reapplying the effect. Receipts store keyed request digests and response metadata, never plaintext passwords.

`PUT /api/integrations/mpd/videos/{videoId}/patient-summary` follows the same rules. Its body contains `mediaVersion`, a nullable `summary` of at most 1,200 characters and `points`, at most eight of `{"start": seconds, "text": "..."}` with up to 300 characters each. A null summary with no points clears it. SendRec trims the text, orders the points by start time and stores them with the media version, and answers `{"mediaVersion": n, "patientSummary": true|false}`. Send only a summary staff approved for the patient.

`POST /api/integrations/mpd/videos/{videoId}/playback` lets mpd-api play a recording in its own patient app. Its body is `{"mediaVersion": n}`, the version the caller holds. SendRec signs links only for what the patient link would play: the configured tenant and workspace's recording, not deleted, `ready`, at that media version, a normalized MP4 (`ios_normalized`, `video/mp4`), published, not expired and with its link open. It answers 200 with `Cache-Control: no-store` and `{videoId, mediaVersion, contentType, videoUrl, expiresAt, durationSeconds, posterUrl, transcriptUrl}`. `videoUrl`, `posterUrl` (the thumbnail) and `transcriptUrl` (the WebVTT captions) are each signed for five minutes, the cap every managed object link has; `expiresAt` is RFC 3339 UTC and no later than the links' own expiry. `durationSeconds`, `posterUrl` and `transcriptUrl` are null when there is none. Refusals carry `{"error": "..."}` and no link: 400 `invalid playback request` for a body that is not exactly that object with a positive version; 404 `recording unavailable` for another tenant's or workspace's, an unknown or a deleted recording; 409 `recording not ready`, `stale media version`, `recording not normalized`, `recording not published`, `recording link expired` or `recording link closed` (a password-required recording without its password, or a legacy link that is no longer current); 503 `media unavailable` when signing fails. The checks run in that order. The request opens no playback session and records no view, so plays in mpd-api's own player send none of the playback events below. SendRec logs the video ID, media version and outcome, never a link. Anyone holding an issued link can download that one object until it expires: unpublishing, deletion or expiry stops new links at once, but an issued link lives out its five minutes, as the watch page's do.

## Events and recovery

The deployment-owned stream emits `video.ready`, `video.transcript_ready`, `video.playback_started`, `video.playback_completed` and `video.deleted`, plus `video.playback_progress` when the watched-share setting is on. `video.playback_completed` (MPD-460) is sent once per video and media version when the distinct seconds played across all of the link's playback sessions, staff previews excluded, reach 80% of the video's length. Two plays of 45% over different halves complete it; the same seconds played twice count once; a new media version starts over. Its `playbackSessionId` and `viewerClass` name the session whose report crossed 80%, which need not have played 80% itself, and `watchedSeconds` is the union's seconds across plays, not that session's. A link's union row is created on its first report after migration 000082; if a completion is already on record, in the outbox or on a completed session not yet cleaned up, the link starts completed at the 80% step and is not completed again. Its union then holds only plays since the migration, so no share is reported for it and its sessions are told at once to stop. Before the union sends a completion it also checks the outbox for any completion of that video and media version, so a per-session completion an old task sent during the rollout stops a second one. Evidence that is gone, such as outbox rows removed by any future retention, cannot seed it. The reverse order cannot be fixed in old code: a task still on the per-session rule, during the rollout or after a rollback, can send a completion after the union's. The consumer must therefore treat repeated `video.playback_completed` events for one video and media version as one, keeping the first watched time. Staff plays count as patient plays unless the session was classified as a staff preview, which needs a valid `mpd_classification` cookie for the recording's workspace and tenant in that browser; a staff member watching the patient link without it counts towards the patient's share. The player reports the stretch it has played to `/api/watch/{shareToken}/playback-progress` every few seconds and when it pauses or seeks, and SendRec keeps a map of the seconds each session has played. A second counts once its midpoint has played. Rewatching, stretches skipped by a seek and positions past the end add nothing, and a session never holds more than four times the seconds since its playback started. The same rules build the link's union in `mpd_video_watch`, in the same transaction as the session's map. The player stops reporting once the link has completed; with the watched-share setting on, once the union reaches 95%, so shares above 80% still arrive without one missed second keeping every later play reporting, or at once for a link seeded as completed. The union also has a pace bound of its own, on how fast it grows rather than how much it holds: a report adds at most four times the seconds since the union last grew, and no more than since the reporting session's playback started, plus one second. Seconds over that wait, and the session's later reports bring them in. The one second is per report, so parallel sessions on disjoint stretches still fill the union faster than one viewer: two tabs reporting often reach 80% about twice as fast, and more sessions or IPs faster still. How long ago the link was first played no longer matters. With the setting off, a report on a completed link only keeps the session open and leaves the union as it is. Progress keeps the session open for 30 minutes and needs a started session; the player also reports when the page is hidden or closed. A staff preview never completes, and a video of unknown length never does. Its data carries `playbackSessionId`, `viewerClass`, `watchedSeconds` (the union's seconds across plays) and `durationSeconds`; mpd-api checks the share again.

With `MPD_WATCH_SHARE_ENABLED=true`, set by the required deploy setting `mpdWatchShare`, SendRec also sends `video.playback_progress` each time the link's union reaches a 5% step above the last one sent, for the highest step reached, so steps may be skipped, with `watchedSeconds`, `durationSeconds` and `watchedShare` (0 to 1, four decimals), and adds `watchedShare` to `video.playback_completed`. Steps are enqueued in increasing order, but outbox retries can deliver a lower step after a higher one, so the consumer keeps the highest share per video and media version. The setting gates only these progress events and `watchedShare`: completion across plays, with `watchedSeconds` counting the union and `playbackSessionId` naming the session that crossed 80%, ships with the release whatever the setting, and going back to per-session completion needs a code rollback. Keep the setting off until the receiving mpd-api accepts both: an older mpd-api rejects the unknown event type and field. With it off, nothing new is sent and plays do not advance the reported step, so the first report after switching on sends the step already reached; a link seeded as completed starts at the 80% step whatever the setting. [Contract fixtures](contracts.json) define schemaVersion 1; [producer fixtures](../../internal/mpdevents/testdata/events.json) cover all event classes, and [setting-on fixtures](../../internal/mpdevents/testdata/events_watch_share.json) cover the watched-share shapes.

Readiness, transcript publication and deletion commit with their outbox rows. Ownership snapshots survive account changes. Media versions exist before upload; transcript generations are reserved when work is accepted. Late jobs cannot replace newer media or captions. Deletion persists a tombstone before storage purge.

Delivery signs `timestamp + "." + rawBody` with HMAC-SHA256 and sends the timestamp, key ID and signature headers. Retries preserve the event ID and exact body, including after a lost acknowledgement. Leases recover interrupted delivery. Transient retries last 24 hours, exhausted or blocked events remain for replay, and acknowledged evidence remains at least 30 days. Changing user notification settings cannot disable this stream.

A playback session records the first advancing actual play. Page access, preload, stalled playback and seeking alone do not count. Staff previews never set the report watched flag. Signed-out shared-link playback is anonymous evidence, not proof that a named patient watched. Recipient grants are reserved for separate work.

Staff OS builders start with the [handover guide](staff-os-handover.md), which walks through these calls in order. See [verification](verification.md) for local results and [production preparation](../production/README.md) for release, alert and restore requirements. The [operator identity procedure](operator-identity.md) must verify issuer, subject, staff and tenant bindings; matching email alone never transfers an existing account or evaluation media.

## Synthetic client requests

A standalone client first exchanges a current staff token. Replace the placeholders in memory; never save a token in shell history or a request file.

```http
POST /api/auth/mpd/session
Origin: https://staff.example.test
Authorization: Bearer <current-cognito-access-token>
```

Use the returned access token for a recording request:

```http
POST /api/videos/upload
Authorization: Bearer <sendrec-access-token>
Content-Type: application/json

{"title":"Synthetic recording","fileSize":1024,"contentType":"video/mp4"}
```

The response returns the recording ID, direct upload URL and `managed: true`. PUT the exact bytes and content type to that URL with the returned `uploadHeaders`, then call `PATCH /api/videos/{id}` with `{"status":"ready"}`. A 401 requires staff reauthorization; a 403 means the current grant or workspace does not allow the action. Keep the recording ID and local bytes through either failure. A 409 from upload renewal means the recording is no longer pending.

Once processing completes, request `POST /api/videos/{id}/preview` with `{"origin":"https://staff.example.test","nonce":"<random-value-at-least-16-characters>"}`. Open its one-use preview URL. Public watch remains unavailable until an authorized password/publication action succeeds. Preview denial must never fall back to a public URL.

Service mutations return 400 for malformed work/effect identity, 401 for an invalid verifier, 404 outside the configured workspace, and 409 for stale media/work or a conflicting effect key. Retrying the same accepted effect returns its stored response without reapplying it.
