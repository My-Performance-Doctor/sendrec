## Why

Clinical review applies to a particular recording. A viewer can return to an old link or request a different byte range long after that decision changed. Managed recordings also need the same cache controls on the bytes as on the surrounding page.

## What Changes

- Apply private, no-store signing to managed media and attachments. Preserve write-once uploads and ordinary sharing behaviour.
- Add a separate result playback contract. Bind the approved assets, issue opaque short-lived credentials and recheck the issuing service for every new request. Stream the authorised bytes with range support. Do not redirect a result credential to storage.
- Keep patient identity and the reason for access at the issuing service. Require explicit migration before a recording changes delivery policy. Staff preview and separately authorised shares keep their own controls.

## Capabilities

### New Capabilities

- `mpd-managed-media-privacy` governs managed media responses, metadata and safe failure.
- `mpd-result-video-grants` governs versioned, revocable result delivery.

### Modified Capabilities

None. The existing service playback response keeps its current shape.

## Impact

The new contract needs a configured service authority, a database migration, compatible callers, verified storage behaviour and operator sign-off before cutover. No recording, credential, deployment or live release is migrated by this change. Human review is required before merge.
