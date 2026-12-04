## 1. Playback links

- [x] 1.1 Add `POST /api/integrations/mpd/videos/{videoId}/playback` behind the service credential. Test the links, nulls, `no-store`, that no session or view is recorded and that the log carries no link, against PostgreSQL.
- [x] 1.2 Test each refusal: bad body, another tenant or workspace, unknown, deleted, not ready, stale media version, not normalized, not MP4, unpublished, expired, password removed, no credential.
- [x] 1.3 Document the route and its checks in `docs/mpd/README.md` and its shapes in `docs/mpd/contracts.json`.

## 2. Close out

- [ ] 2.1 Sami agrees to the wider service credential.
- [ ] 2.2 After merge and promotion, ask for playback of a synthetic staging recording with the service credential, play the link, and check it stops working after five minutes and that an unpublished recording is refused.
