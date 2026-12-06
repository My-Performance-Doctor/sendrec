## ADDED Requirements

### Requirement: The service credential gets short-lived playback links
SendRec SHALL answer the MPD service credential's playback request for a recording in its workspace with a stable playback URL for the video, as `add-mpd-stable-playback-url` defines it, and links to its poster and captions, each signed for at most five minutes, and SHALL NOT open a playback session or record a view. `expiresAt` SHALL be the stable URL's token expiry.

#### Scenario: A published recording
- **WHEN** mpd-api asks for playback of a ready, published, normalized MP4 recording at its current media version
- **THEN** it receives `videoUrl`, `expiresAt`, `contentType` `video/mp4`, `durationSeconds`, `posterUrl` and `transcriptUrl`, with `Cache-Control: no-store`

#### Scenario: No poster, captions or length
- **WHEN** the recording has no thumbnail, no captions file or no stored length
- **THEN** the matching field is null

#### Scenario: The app fetches an issued poster
- **WHEN** the app fetches a poster from the playback answer or the poster batch
- **THEN** the signed link requests `Cache-Control: private, no-store` from storage

### Requirement: Playback links follow the patient link
SendRec SHALL refuse the playback request, without any link, when the recording is not the workspace's, is deleted, is not ready, is not at the media version sent, is not a normalized MP4, is unpublished, has expired, has the email gate on or its link is otherwise closed. It SHALL check the recording's scope before any other condition of the recording.

#### Scenario: Another workspace's or a deleted recording
- **WHEN** the recording belongs to another tenant or workspace, its workspace is not a managed one for the tenant, it does not exist, it is deleted or the ID is not a UUID
- **THEN** SendRec answers 404 with the same body in every case, whatever else is true of the recording

#### Scenario: An email-gated recording
- **WHEN** the recording is published and password-protected but its email gate is on
- **THEN** SendRec answers 409 `recording link closed`, because the watch page would ask the viewer for an email first

#### Scenario: A recording the patient link would not play
- **WHEN** the recording is not ready, not at the media version sent, not a normalized MP4, unpublished, expired or its link is closed
- **THEN** SendRec answers 409 and names the reason

### Requirement: Failures are not misses
SendRec SHALL answer 503 `media unavailable`, with no link, when it cannot read the recording, cannot sign every link or cannot store the playback token, and SHALL log a failed read apart from a missing recording.

#### Scenario: The database cannot be read
- **WHEN** the recording's lookup fails for a reason other than finding no row
- **THEN** SendRec answers 503 and logs the outcome `lookup failed`

#### Scenario: One link cannot be signed
- **WHEN** signing the video succeeds but signing the poster or captions fails
- **THEN** SendRec answers 503 and returns none of the links

### Requirement: A batch read gives the service credential only posters
SendRec SHALL accept 1 to 50 video IDs with their expected media versions at `POST /api/integrations/mpd/videos/posters` under the playback credential and rate limit. The response SHALL carry `Cache-Control: no-store`. The route SHALL reuse the playback scope, link checks and five-minute thumbnail signer. It SHALL write no database rows or return video links, caption links or playback tokens.

#### Scenario: A mixed batch
- **WHEN** mpd-api asks for a batch containing eligible recordings, duplicate IDs, unavailable recordings or recordings without thumbnails
- **THEN** SendRec returns one poster for each eligible recording with a thumbnail and omits the others without a reason

#### Scenario: A stale media version
- **WHEN** the version the caller sent differs from the recording's current media version
- **THEN** SendRec omits the recording and signs no thumbnail for it

#### Scenario: A batch above the limit
- **WHEN** the request contains more than 50 entries
- **THEN** SendRec answers 400 before looking up recordings, even when entries repeat

### Requirement: Signed links stay out of the logs
SendRec SHALL log each playback request that reaches the handler, after authentication and the rate limit, with its validated video ID, media version and outcome, refused bodies included, and SHALL NOT log a signed link, the stable playback URL or its token, the request body or a path value that is not a UUID.

#### Scenario: A link is issued
- **WHEN** SendRec signs playback links
- **THEN** its log line names the video and media version and contains no link, stable URL or token

#### Scenario: The path is not a UUID
- **WHEN** a request with a valid body names a video ID that is not a UUID in its canonical 36-character form
- **THEN** SendRec answers the uniform 404 and logs a fixed placeholder instead of the path value
