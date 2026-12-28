# Controlled delivery of result recordings

Each grant belongs to a single approved selection and one current viewer permission. MPD API keeps the clinical record, release, viewer, session and delegation details. SendRec sees opaque UUIDs. A staff preview, a public share and another grant for the same recording each have their own access check.

## Admission

1. Deploy migration 88 and compatible services with delivery disabled. Check that no writer or reader still runs an older binary. Keep the existing contract for other recordings.
2. Inventory every use of the old watch credential and every copy, export, legacy import, playlist and direct object link. Resolve unclassified credentials before admission. A surviving independent send needs its own verified credential. If two uses shared one token, replace the surviving send first. Retire the original. A result withdrawal cannot recall copies or invalidate a link at another provider.
3. Require an operator to set `mpd_video_state.result_policy` on the exact verified tenant, workspace, recording and media version in one transaction. Use `exclusive` to deny all public watch, embed, renewal and playlist access. Use `independent` only if the remaining public credential is independently authorised and has never served as a result credential. Neither option permits the earlier service playback or poster route. Unset means unclassified. No row is admitted by this migration.
4. Drain previously issued storage links and verify old clients and shares. Keep an audit of the disposition with the operator. Confirm the exact assets with the issuing service. A changed selection needs fresh review.
5. Provide a dedicated high-entropy secret as `MPD_RESULT_AUTHORITY_TOKEN` in both services. With `mpdResultDelivery=true` the infrastructure sets `MPD_RESULT_AUTHORITY_ORIGIN` from the existing HTTPS event receiver and injects the separate secret. Never put a secret in context, a URL, a recording or a log. Omission leaves result delivery off.

## Service contract

Use the existing MPD service bearer and the configured workspace for both calls. Responses prohibit storage. [Synthetic contract examples](contracts.json) describe the fields.

- `GET /api/integrations/mpd/videos/{videoId}/result-assets` returns `videoId`, `mediaVersion` and a 64-character lowercase hexadecimal `assetId` for a currently playable admitted recording. The identity covers the publication revision, video, optional poster and optional captions. It grants no access.
- `POST /api/integrations/mpd/videos/{videoId}/result-playback` requires those three fields, a fresh `grantId`, an `approvalId` and an RFC 3339 `expiresAt`. The issuer must commit the grant before calling. SendRec checks both services, caps the expiry at the earlier of the requested deadline, recording expiry and ordinary playback lifetime, then returns the playback fields plus the three binding fields `grantId`, `approvalId` and `assetId`. Validate the entire response before using it.
- Each URL has a different secret at `{BASE_URL}/api/mpd/playback/result/{token}`. Accept only the configured HTTPS origin and exact path. Never append a credential or follow a redirect. Store no raw URL in a log, analytics, persistent cache or notification.
- For issuance and every new GET, HEAD or seek, SendRec posts `grantId`, `approvalId`, `videoId`, `mediaVersion` and `assetId` to `/api/video-reports/sendrec/result-authorization` on the fixed authority origin. It sends the separate bearer. Only `204` authorises. A denied or expired grant gets `403` or `404`. A timeout, redirect or unexpected response gives no access. Never hold a database connection across these calls.
- The issuer must recheck the current release, viewer, account, session, delegation and exact approved asset on each decision. End a grant permanently on withdrawal. A correction, reapproval, reauthorisation or replacement gets a new grant. Never retry a denied request with a generic link, stored code, another grant or older contract.

## Reader behaviour

Approved full GET and HEAD return 200. HEAD includes length without a body. A single byte range returns 206 with exact length and `Content-Range`. Invalid or unsatisfiable ranges return 416. No validator is exposed, so an `If-Range` request receives the full representation. Every response sets `Cache-Control: private, no-store` and `Referrer-Policy: no-referrer`. Denials return 404, limits 429 and dependency failures 503 without a media body or redirect. A transfer already authorised can finish. A new request must pass again. Transfers making progress refresh the two-minute write deadline. A stalled player must start another request.

## Verification and rollback

Use synthetic fixtures. Confirm the conditional object read, a fresh seek, a changed selection, unpublication, republishing, a second grant, expiry, an issuer outage and a change during issuance. Test the actual players, full and partial response headers, timeouts, latency, load and logs through the deployed path. Exclude bearer paths from access logs and tracing at every hop.

Managed uploads and replacements need both signed headers. Worker outputs inherit the recording's cache policy. External importers must write `Cache-Control: private, no-store`. For direct staff or independently authorised downloads, verify the final storage 200 and 206 on existing and new objects. Audit and repair earlier object metadata under separate operator control before enabling any such path. A signed query alone cannot prove response headers.

To pause, stop issuing grants and disable the result authority. Keep the migration, access gates and compatible readers in place. The database refuses a downgrade with admitted recordings. Moving an independent share to exclusive access is permanent. No fallback to a pre-admission binary is safe.
