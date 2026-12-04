## Why

MPD wants to play a Doctor's result video inside its own signed-in patient app instead of sending the patient to the share link. mpd-api holds SendRec's service credential, but that credential reaches only metadata, captions, the password, publication, the patient summary and retry. It cannot get a media link, so mpd-api has nothing to play.

## What Changes

- `POST /api/integrations/mpd/videos/{videoId}/playback`, for the service credential only, takes `{"mediaVersion": n}` and answers with signed links to the recording's video, poster and captions, each valid for five minutes, the existing cap on every managed object link.
- It signs only what the patient link would play: the configured workspace's recording, not deleted, ready, at the media version the caller holds, a normalized MP4, published, not expired and with its link open. Anything else is refused with no link.
- It opens no playback session and records no view. It logs the video ID, media version and outcome, never a signed link.

This widens what the service credential can reach: from metadata to the media itself, under the checks above. It is not copy protection. Whoever holds an issued link can download that one object until it expires. Unpublishing, deleting or expiry stops new links at once, but a link already issued lives out its five minutes, as the watch page's links do today.

## Capabilities

### New Capabilities

- `mpd-playback-media`: the service credential's signed playback links.

### Modified Capabilities

None.

## Impact

A new handler in `internal/video`, one route in `internal/server`, tests, and `docs/mpd`. No migration and no new setting: the route is behind the existing service credential and `MPD_SERVICE_ENABLED`. mpd-api must call it before anything changes for patients.

## Approval and delivery

`CLAUDE.md` asks for Sami's review before apply. The pull request stays a draft until Sami has reviewed this proposal and agreed to the wider credential, and a human merges it.
