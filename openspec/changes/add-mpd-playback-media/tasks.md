## 1. Playback links

- [x] 1.1 Add `POST /api/integrations/mpd/videos/{videoId}/playback` behind the service credential. Test the links, nulls, `no-store`, that no session or view is recorded and that the log carries no link, against PostgreSQL.
- [x] 1.2 Test each refusal: bad body, another tenant or workspace, unknown, deleted, not ready, stale media version, not normalized, not MP4, unpublished, expired, password removal, password required without a password, email gate, no credential.
- [x] 1.3 Refuse an email-gated recording with 409 `recording link closed`; answer 503 for a failed lookup; validate the ID as a UUID and log a placeholder otherwise; log refused bodies; limit the route with a bucket of its own after authentication. Test each, identical 404 bodies, scope before 409, a stale legacy admission, a signing failure with no links and the 300-second lifetime of every link.
- [x] 1.4 Document the route and its checks in `docs/mpd/README.md` and its shapes in `docs/mpd/contracts.json`.
- [x] 1.5 Add a read-only poster batch for the patient results-video list. Reuse the playback checks, signer and rate limit. Test scope, request bounds and the response against PostgreSQL.
- [x] 1.6 Sign the batch and playback posters to return `Cache-Control: private, no-store` from storage. Verify both signed requests and the separate video and caption URLs.

## 2. Close out

- [ ] 2.1 Sami agrees to the wider service credential.
- [ ] 2.2 After merge and promotion, ask for playback of a synthetic staging recording with the service credential, play the link, and check it stops working after five minutes and that an unpublished recording is refused.
- [ ] 2.3 Review the poster route with the service owner, then verify the list integration with synthetic recordings in staging.
