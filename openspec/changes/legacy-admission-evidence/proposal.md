## Why

The legacy migration operator needs to verify caption naming and match renewal log entries to the recordings it checked. The request log hides the bearer token and metadata has no caption shape.

## What Changes

- Add a caption-shape response header to the authenticated metadata GET when the caller requests `?caption=1`.
- Add a path fingerprint to successful admitted legacy link-only renewal logs. Preserve the redacted path and all ordinary responses.
- Verify the wire fields and log privacy with synthetic fixtures.

## Capabilities

### New Capabilities

- `legacy-admission-evidence`: caption shape and renewal correlation for operator verification.

## Impact

`internal/video/mpd_adapter.go`, `internal/video/mpd_access.go`, `internal/video/mpd_processing_db_test.go`, `internal/video/mpd_legacy_link_test.go`, `internal/httputil/path_fingerprint.go`, `internal/server/logging.go`, and `internal/server/logging_test.go`.

HQ approved both changes for SNDR-1 on 30 November 2026. The link-only generator encodes a UUID v4, which has 122 random bits. HQ accepted unkeyed SHA-256 with truncation for that grant only. Ordinary base36 tokens carry about 83 bits and stay fully redacted. The log is access-restricted. There is no new key or deployment setting.
