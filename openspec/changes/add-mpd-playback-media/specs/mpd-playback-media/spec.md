## ADDED Requirements

### Requirement: The service credential gets short-lived playback links
SendRec SHALL answer the MPD service credential's playback request for a recording in its workspace with links to the video, its poster and its captions, each signed for at most five minutes, and SHALL NOT open a playback session or record a view.

#### Scenario: A published recording
- **WHEN** mpd-api asks for playback of a ready, published, normalized MP4 recording at its current media version
- **THEN** it receives `videoUrl`, `expiresAt`, `contentType` `video/mp4`, `durationSeconds`, `posterUrl` and `transcriptUrl`, with `Cache-Control: no-store`

#### Scenario: No poster, captions or length
- **WHEN** the recording has no thumbnail, no captions file or no stored length
- **THEN** the matching field is null

### Requirement: Playback links follow the patient link
SendRec SHALL refuse the playback request, without any link, when the recording is not the workspace's, is deleted, is not ready, is not at the media version sent, is not a normalized MP4, is unpublished, has expired or its link is otherwise closed.

#### Scenario: Another workspace's or a deleted recording
- **WHEN** the recording belongs to another tenant or workspace, does not exist or is deleted
- **THEN** SendRec answers 404

#### Scenario: A recording the patient link would not play
- **WHEN** the recording is not ready, not at the media version sent, not a normalized MP4, unpublished, expired or its link is closed
- **THEN** SendRec answers 409 and names the reason

### Requirement: Signed links stay out of the logs
SendRec SHALL log a playback request's video ID, media version and outcome, and SHALL NOT log a signed link.

#### Scenario: A link is issued
- **WHEN** SendRec signs playback links
- **THEN** its log line names the video and media version and contains no link
