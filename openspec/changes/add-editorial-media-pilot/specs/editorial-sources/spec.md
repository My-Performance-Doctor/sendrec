## ADDED Requirements

### Requirement: Editorial credentials
The editorial routes SHALL accept only editorial service tokens, checked as a bearer token of at least 32 characters whose SHA-256 is among the configured verifiers. Whenever the routes are not started, because no verifier is configured, transcription is not enabled or the editorial workspace is an MPD managed workspace, every editorial path SHALL answer 404 as JSON. An MPD service token and an MPD import token SHALL NOT be accepted.

#### Scenario: A valid editorial token
- **WHEN** an editorial route is called with a token whose SHA-256 is a configured verifier
- **THEN** the route answers, with `Cache-Control: no-store`

#### Scenario: Another service's token
- **WHEN** an editorial route is called with an MPD service token, an MPD import token or no token
- **THEN** it answers 401 and changes nothing

#### Scenario: No verifiers configured
- **WHEN** no editorial verifier is configured and an editorial path is called, with the web app being served
- **THEN** it answers 404 with a JSON error, not the web app's page

#### Scenario: Transcription is off
- **WHEN** verifiers are configured and transcription is not enabled
- **THEN** the editorial routes are not started, the fault is logged, and every editorial path answers 404 as JSON

### Requirement: One source per stable source ID
SendRec SHALL create at most one editorial source for a source ID, and SHALL answer a repeated create with the first source, including when two creates race.

#### Scenario: A new source
- **WHEN** a create names a source ID not seen before, with content type `video/mp4`, a file size within the upload limit and a duration from 1 to 5400 seconds
- **THEN** it answers 201 with the source, `status` `uploading`, and one write-once upload link for exactly that many bytes, and the declared duration is stored

#### Scenario: A repeat while the upload is unfinished
- **WHEN** a create repeats a source ID whose upload is not finalized and began less than 12 hours ago, with the same content type, file size and duration
- **THEN** it answers 200 with the same source and a fresh upload link, and no second source exists

#### Scenario: A repeat after finalize
- **WHEN** a create repeats a source ID that is finalized
- **THEN** it answers 200 with the same source and no upload link

#### Scenario: A repeat with another file
- **WHEN** a create repeats a source ID that is finalized, or whose upload began less than 12 hours ago, with a different file size, content type or duration
- **THEN** it answers 409 and changes nothing

#### Scenario: A create after the unfinished upload was retired
- **WHEN** a source's upload was not finalized within 24 hours, the cleanup sweep retired it, and a create names the same source ID, with the same or another file size and duration
- **THEN** it answers 201 with a new video and a new upload for that source ID, and the source ID maps to the new video only

#### Scenario: A repeat late in an unfinished upload
- **WHEN** a create repeats a source ID whose upload is not finalized and began more than 12 hours ago
- **THEN** the old video is retired and the answer is 201 with a new video and a new upload, so the link it returns has at least 12 hours before the sweep

#### Scenario: The retired video's files are purged
- **WHEN** a source was started again and the cleanup later purges the retired video's objects
- **THEN** the new video's uploaded file is still in storage, because no object key is shared between the two

#### Scenario: Two creates at once
- **WHEN** two creates for one new source ID arrive together
- **THEN** one source exists and both answers name it

### Requirement: Mezzanine upload within the single-upload limit
SendRec SHALL accept an editorial upload only as `video/mp4` of at most `MAX_UPLOAD_BYTES`, which is 2 GiB where deployed, through one presigned PUT that cannot overwrite a stored file.

#### Scenario: A file over the limit
- **WHEN** a create names a file size above `MAX_UPLOAD_BYTES`
- **THEN** it answers 413 and creates nothing

#### Scenario: Another content type
- **WHEN** a create names a content type other than `video/mp4`
- **THEN** it answers 400 and creates nothing

#### Scenario: No duration
- **WHEN** a create names no duration, or one outside 1 to 5400 seconds
- **THEN** it answers 400 and creates nothing

#### Scenario: A second PUT after the file is stored
- **WHEN** a PUT is made with an upload link after the file is already stored
- **THEN** storage refuses it and the stored file is unchanged

### Requirement: Finalize starts processing once
SendRec SHALL finalize a source only when the stored file matches the declared size and content type, and SHALL start the thumbnail and the transcript exactly once for it. The transcript job SHALL get the deadline the worker gives a recording of the declared duration.

#### Scenario: The file is in place
- **WHEN** finalize is called and the stored file has the declared size and content type
- **THEN** the source becomes `ready`, its thumbnail and transcript are queued, and the answer is the status

#### Scenario: A 60 minute source
- **WHEN** a source declared as 3600 seconds is finalized and its transcript job is claimed
- **THEN** the job's deadline is 30 minutes plus four times the declared duration

#### Scenario: Finalize repeated
- **WHEN** finalize is called again for a finalized source
- **THEN** it answers 200 with the status and queues nothing

#### Scenario: The file is not in place
- **WHEN** finalize is called and the file is missing or its size or content type differs
- **THEN** it answers 409 and the source stays `uploading`

#### Scenario: The upload was retired
- **WHEN** finalize is called for a source whose unfinished upload the cleanup sweep retired
- **THEN** it answers 409 and queues nothing

### Requirement: A source is stored as uploaded
SendRec SHALL NOT re-encode, trim or replace the file of an editorial source, and an editorial source SHALL NOT take an encode slot.

#### Scenario: A finalized source
- **WHEN** an editorial source is finalized
- **THEN** no conversion is queued for it, the conversion sweep does not pick it up, and its stored file stays the uploaded one

### Requirement: Processing status
SendRec SHALL report for a source its status, which is `uploading`, `ready` or `retired`, its file size, declared duration, transcript state and transcript version.

#### Scenario: Before finalize
- **WHEN** status is read for a source that is still uploading
- **THEN** the status is `uploading`, the transcript state is `pending` and its version is null

#### Scenario: Before the transcript is ready
- **WHEN** status is read while the transcript is queued or running
- **THEN** the transcript state is `pending` or `running` and its version is null

#### Scenario: After the transcript is ready
- **WHEN** status is read after a transcript is stored
- **THEN** the transcript state is `done`, with its version

#### Scenario: A failed transcript
- **WHEN** transcription failed or the file has no audio
- **THEN** the transcript state is `failed` or `no_audio`

#### Scenario: A retired upload
- **WHEN** status is read for a source whose unfinished upload the cleanup sweep retired
- **THEN** it answers 200 with status `retired`

#### Scenario: An unknown source
- **WHEN** status is read for a source ID that does not exist
- **THEN** it answers 404

### Requirement: Segment-level transcript
SendRec SHALL return a ready transcript as ordered segments, each with a start and an end in seconds from the start of the source and its text, together with the same transcript as WebVTT and its version.

#### Scenario: A generated transcript
- **WHEN** the transcript of a transcribed source is read
- **THEN** the answer holds its segments in time order, the WebVTT and the transcript version

#### Scenario: No transcript yet
- **WHEN** the transcript is read before one is stored, or for a retired source
- **THEN** it answers 409

#### Scenario: An unknown source for the transcript
- **WHEN** the transcript is read for a source ID that does not exist
- **THEN** it answers 404

### Requirement: Corrected transcript
SendRec SHALL replace a source's transcript with a corrected WebVTT of at most 5 MB when the write names the stored transcript version, SHALL keep one segment per cue with the cue's own times and text, SHALL refuse the whole body when any cue cannot be read, SHALL read a speaker only from a `<v Name>` voice tag, and SHALL return the new version.

#### Scenario: A correction against the current version
- **WHEN** a valid WebVTT is written naming the stored transcript version
- **THEN** the transcript is replaced, each cue is one segment, and the answer carries a higher version

#### Scenario: Cues close together
- **WHEN** the WebVTT has consecutive cues less than 2 seconds apart with no speaker tags
- **THEN** each cue is still its own segment

#### Scenario: A cue with a colon
- **WHEN** a cue's text is "One rule: sleep comes first" with no voice tag
- **THEN** the segment's text is that whole line and it has no speaker

#### Scenario: One unreadable cue
- **WHEN** the WebVTT has many valid cues and one whose timing line cannot be read or whose text is empty
- **THEN** it answers 400 naming that cue's position, and the stored transcript is unchanged

#### Scenario: A write while a transcription is running
- **WHEN** a corrected WebVTT is stored while the source's transcription job is running
- **THEN** the corrected transcript stays, and the job's result is discarded when it finishes

#### Scenario: A stale version
- **WHEN** a write names a version other than the stored one
- **THEN** it answers 409 and the stored transcript is unchanged

#### Scenario: Recovering a failed transcript
- **WHEN** a valid WebVTT is written at version 0 for a finalized source that has no stored transcript
- **THEN** the transcript is stored and its state becomes `done`

#### Scenario: A write before finalize
- **WHEN** a corrected WebVTT is written for a source that is still uploading or is retired
- **THEN** it answers 409 and stores nothing

#### Scenario: No version named
- **WHEN** a corrected WebVTT is written with no `transcriptVersion`
- **THEN** it answers 400 and the stored transcript is unchanged

#### Scenario: Invalid or too large
- **WHEN** the body is not valid WebVTT, or is over 5 MB
- **THEN** it answers 400 or 413 and the stored transcript is unchanged

### Requirement: Editorial sources stay outside the MPD integration
Editorial sources SHALL belong to a workspace that is not an MPD managed workspace. SendRec SHALL send no MPD event for them, and the MPD service routes SHALL NOT return them.

#### Scenario: A source becomes ready
- **WHEN** an editorial source is finalized or its transcript is stored
- **THEN** no event is queued for mpd-api

#### Scenario: An MPD service read
- **WHEN** an MPD service route is called with an editorial source's video ID
- **THEN** it answers as for a video it does not know

#### Scenario: A managed workspace is configured by mistake
- **WHEN** the editorial workspace is an MPD managed workspace
- **THEN** the editorial routes are not started, the fault is logged, and every editorial path answers 404 as JSON

### Requirement: No share link
An editorial source SHALL NOT be reachable through any share-token route, SendRec SHALL NOT return its share token in any editorial answer, and none of its object keys SHALL contain its share token or its source ID.

#### Scenario: The watch and embed pages
- **WHEN** a finalized editorial source's share token is used on the watch page, the embed page or any other share-token route
- **THEN** the route answers 404 and serves no media, thumbnail or transcript

#### Scenario: Object keys
- **WHEN** an editorial source's file, thumbnail and transcript are stored
- **THEN** each key is derived from the video's own ID

#### Scenario: An ordinary recording
- **WHEN** a share token of a recording that is not an editorial source is used on the watch page
- **THEN** it answers as it did before this change

### Requirement: Rate limit
The editorial routes SHALL be rate limited per caller address.

#### Scenario: Too many calls
- **WHEN** a caller exceeds the limit
- **THEN** the route answers 429 with a `Retry-After` header and changes nothing

### Requirement: Editorial deploy settings
The stack SHALL turn the editorial routes on only when a deploy names the editorial secret, and SHALL add to the recordings bucket's CORS rule only the browser origins a deploy lists for editorial uploads.

#### Scenario: A deploy that names neither
- **WHEN** a stack is synthesized without the editorial settings
- **THEN** its template is unchanged from before this change

#### Scenario: A deploy that names the secret
- **WHEN** a stack is synthesized with the editorial secret
- **THEN** the task receives the editorial token verifiers from that secret

#### Scenario: An upload origin that is not an exact https origin
- **WHEN** a deploy lists an editorial upload origin that is not an exact lowercase https origin
- **THEN** synthesis fails
