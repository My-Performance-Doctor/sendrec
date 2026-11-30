## Wire contract

Use `PUT /api/integrations/mpd/videos/{videoId}/publication` with the existing bearer, `Idempotency-Key` and `X-MPD-Work-Version`. The operator also sends `X-MPD-Legacy-Publication-Token`. Configure its SHA-256 hex verifiers in `MPD_LEGACY_PUBLICATION_TOKEN_HASHES`. An empty list disables opt-in. The deployment context binds that secret field only when `mpdLegacyPublication` is true.

Send `published`, `mediaVersion`, `accessMode: "legacy_link_only"`, `ownerStaffId`, `tenantId`, `vimeoVideoId`, and `sourcePrivacy: "unlisted"`. The operator asserts positive Vimeo privacy evidence from the approved manifest. SendRec verifies the owner, tenant, import provenance, and current media version while holding the recording's work fence. Publication requires ready media with no password.

The ordinary publication response and `GET /api/integrations/mpd/videos/{videoId}/` expose `accessMode: "legacy_link_only"` only for a current grant. Attach and switch require that explicit value, `passwordProtected: false`, ready and published status, and the exact recording, owner, tenant, media version, and provider links. Omitted or explicit `accessMode: "password_required"` uses the ordinary password-required contract and the same receipt identity. Upgrade mpd-api before enabling the deployment binding or admitting any links. Keep the mode visible for admitted rows when the operator credential is later removed.

The same fenced operator payload with `published: false` revokes the grant. Revocation accepts changed or missing source privacy evidence and checks the exact current version and original import mapping. It clears both response links and invalidates the token. A retry uses the same key. An exact unpublished import also acknowledges revoke and advances the fence past an older publish that may still be in flight. Use a newer work version and its own effect key for revoke. Re-publication uses a new effect key and gets a fresh token. Ordinary revoke also invalidates a legacy link.

## Renewal and failure

Use `GET /api/watch/{shareToken}/renew` with the recording's token and no authentication or password for the admitted mode. Invalid token, binding mismatch, unpublished, revoked, expired and deleted legacy links return 404. Protected links retain their existing 403 without a valid code cookie. Only test fixtures supply mismatched persisted scope, because the public route has no tenant or version parameter.

The legacy link works only while its binding matches the managed recording and the import. Existing media bounds, password and email checks, and the signed URL lifetime apply. Browser pages are served by the existing watch and embed handlers. Renewal has no view or notification side effect.

Before reverting to an application version that predates this change, revoke all active legacy grants with the fenced endpoint. Schema rollback itself also revokes active grants and invalidates their links.

## Implementation scope

- Store the original import version and bind the mode in `migrations/000086_mpd_legacy_link_access.up.sql`. The rollback is in `migrations/000086_mpd_legacy_link_access.down.sql`.
- Change the admission and recipient gates in `internal/video/mpd_adapter.go`, `internal/video/mpd_access.go` and `internal/video/mpd_preview.go`. Verify them in `internal/video/mpd_legacy_link_test.go`, `internal/video/mpd_media_scope_test.go`, `internal/video/mpd_pages_test.go`, `internal/video/mpd_playback_scope_test.go`, `internal/video/mpd_preview_page_test.go` and `internal/server/mpd_rollback_test.go`.
- Hide passwordless imports in `internal/video/video_query.go` and `internal/video/playlist.go`. Redact public paths in `internal/server/logging.go` and verify them in `internal/server/logging_test.go`. Keep titles out of `internal/video/summary_worker.go` logs and use recording IDs for import asset names in `internal/video/mpd_import.go`, `internal/video/thumbnail.go`, `internal/video/transcribe_worker.go` and `internal/video/thumbnail_test.go`.
- Read the operator verifiers in `cmd/sendrec/main.go`. Wire the optional secret in `infrastructure/src/main/java/com/mpd/sendrec/infrastructure/MpdIntegrationConfig.java` and verify it in `infrastructure/src/test/java/com/mpd/sendrec/infrastructure/SendRecStackTest.java`.

Ordinary managed publication always requires a password. Previously deployed binaries read `MPD_REQUIRE_PASSWORD`; the infrastructure keeps it true for those binaries. The new gate, metadata and staff preview agree when an old published row lacks both a password and an active grant.

Explicit expiry retires a legacy grant and invalidates its token. Extending a lapsed link also retires it. Future expiry changes keep their usual behavior until the deadline.

Review follow-up covers ordinary publication fixtures in `internal/video/mpd_adapter_test.go`, `internal/video/mpd_cross_service_test.go` and `internal/video/mpd_recording_client_test.go`. The staff transcript uploader uses a recording ID for an import in `internal/video/video_settings.go`, with route fixtures in `internal/server/server_test.go` and `internal/video/video_test.go`.

The private import view also scopes `internal/video/playlist_shared.go`, `internal/video/video_analytics_dashboard.go`, `internal/video/digest_worker.go` and `internal/integration/handler.go`. The import asset naming rule also covers editing in `internal/video/video_crud.go` and `internal/video/remove_segments.go`, with `internal/video/transcode_test.go` and `internal/video/remove_segments_test.go`. Operator rollout and rollback are recorded in `infrastructure/README.md`, `docs/production/README.md` and `docs/production/vimeo-migration.md`.

When a legacy grant expires, metadata reports it as closed. Resetting the expiry after that deadline retires its token. Admit it again through the fenced operator path if the same media still qualifies.

The recipient gate marks admitted requests so `internal/video/view.go` and `internal/video/comment.go` keep legacy bearer links out of view and comment notifications. The ready webhook also excludes hidden imports in `internal/video/video_helpers.go`. The trusted MPD playback event still records the scoped playback facts.

The same privacy guard applies to CTA and milestone webhook delivery in `internal/video/video_analytics.go`.
