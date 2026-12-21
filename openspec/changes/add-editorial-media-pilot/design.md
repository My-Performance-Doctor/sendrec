## Context

Read from SendRec `origin/main` at `eb9201d` on 21 December 2026. An evaluation of SendRec for the Content Studio (the comment on STUDIO-3) recommended extending SendRec and keeping editorial media away from patient video. Each claim this design relies on was checked against the code, and four were corrected. They are under "Corrections to the evaluation" at the end.

Two read-only checks of the live stacks were made on 21 December 2026, with the standing read profiles. Nothing was changed.

- Staging runs `sendrec-staging:55`: one task of 2 vCPU and 4 GB, managed mode, the MPD integration on, `TRANSCRIPTION_PROVIDER=aws`, `MAX_UPLOAD_BYTES` of 2 GiB, one encode slot.
- Production runs `sendrec-production:17`: two tasks, `TRANSCRIPTION_PROVIDER=aws`, one encode slot in each task.

The Command Centre backend is Node and Fastify on one EC2 instance in the Production account, behind a Cloudflare tunnel. It will call SendRec at its CloudFront hostname.

## Goals and non-goals

Goal: the smallest SendRec change that lets the Command Centre store one master, see it processed, read a segment-level transcript and write a corrected one, with editorial media apart from patient video.

The non-goals are listed in `proposal.md`. This design adds none.

## Decisions

1. **Tokens of their own.** The routes use the existing check, `bearerMatches`: a bearer token of 32 characters or more whose SHA-256 is in a list of hex verifiers from Secrets Manager. The list is `EDITORIAL_TOKEN_HASHES`, separate from `MPD_SERVICE_TOKEN_HASHES`, as the Vimeo import has `MPD_IMPORT_TOKEN_HASHES`. Rejected: accepting the MPD service token, because mpd-api's token would then write editorial sources and the Command Centre would hold a token that publishes patient video.
2. **A table for the stable ID.** `editorial_sources(source_id TEXT PRIMARY KEY, video_id UUID UNIQUE, file_size, content_type, duration_seconds, created_at)`. The create inserts the video and the row in one transaction, and a concurrent repeat loses on the primary key and answers with the winner, as `mpd_vimeo_imports` does.
3. **A source is immutable.** One source ID is one file. A corrected master gets a new source ID from the Command Centre, which keeps the link between versions and the drafts made from each. SendRec keeps no speaker details and no permissions: the Command Centre clears a recording before it asks for an upload, and holds that record.
4. **No re-encode.** The finalize marks the source as needing no conversion and queues the thumbnail and the transcript. Rejected: the normalize job recordings get. It downloads the file, re-encodes anything that is not plain 1080p H.264, replaces the stored file and can hold an encode slot for 120 minutes on a 60 minute source.
5. **Cues kept as written.** The corrected-transcript write stores one segment per cue and changes no cue. Rejected: calling `UploadTranscript` as it stands, for three reasons found in `internal/video/vtt_parse.go`. `mergeSegments` joins cues from the same speaker less than 2 seconds apart, so most of a podcast would become one segment and the timecodes would be lost. `parseVTT` skips a cue whose timing line or text it cannot read and fails only when no cue is left, so one mistyped timestamp would drop an editor's cue without an error. `extractSpeaker` takes the words before the first colon of a cue as a speaker name, so "One rule: sleep comes first" would lose its opening. The editorial write refuses the whole body when any cue is unreadable, and reads a speaker only from a `<v Name>` tag.
6. **A workspace SendRec makes.** When the routes are first enabled SendRec creates one service user and one workspace, and reuses them afterwards. The user has no usable password and an address under `.invalid`, which can receive no reset mail. SendRec finds the pair by that fixed address and the fixed workspace slug `editorial`, both unique in the schema, creates each with `ON CONFLICT DO NOTHING` and reads it back, so two tasks starting together end with the same pair. It starts the routes only when the workspace is its own: the service user is its owner and its only member, and it is not in `mpd_managed_workspaces`. A workspace a person once made under that slug fails the check, so its members never gain masters through the ordinary video routes. It also refuses to start the routes when transcription is not enabled. Rejected: an operator-made user named in configuration, as the Vimeo import does. Staging and production have registration off, so that needs a hand-written database step in each environment.
7. **Version check on the transcript write.** The write names the transcript version the editor read, and a stale version answers 409. Without it a late save silently replaces a newer transcript.
8. **Amazon Transcribe, unchanged.** The provider on main stages 16 kHz mono audio, about 115 MB for 60 minutes, and groups words into segments of at most 10 seconds, split at a sentence end or a 1.5 second pause. A 20 minute synthetic recording took 25.6 seconds on staging. `infrastructure/DEPLOYMENT.md` records that MPD's AWS organization attached the AI services opt-out policy on 17 November 2026 and that it is in effect on the staging and production accounts. That record was not re-read from AWS for this proposal, so the pilot's tasks confirm it before real audio is sent.
9. **The caller declares the duration, 60 minutes at most.** The create body carries `durationSeconds`, from 1 to 3600, as the Vimeo import's does. The transcription worker sets a job's deadline from the stored duration when it claims the job: 30 minutes plus four times the length, with the added time capped at 4 hours. A 60 minute source gets 270 minutes, of which Transcribe gets 40 and local Whisper, if Transcribe fails, the other 230. The worker's numbers cover the fallback up to 60 minutes and no further, so that is the bound. It is also where the 2 GiB cap falls for the reference export. Rejected: probing the duration after finalize. The probe and the transcript would be queued together, the job would be claimed with a duration of 0 and get 30 minutes in all, and the fallback could not finish a 60 minute source. The probe is also an in-process job that a task restart loses.
10. **An unfinished editorial upload does not expire.** The existing sweep retires any video still uploading 24 hours after it was created. It gets one clause that skips editorial sources. A source stays `uploading` until it is finalized, a repeated create returns a fresh link for the same video at any age, and a file stored before a lost answer can still be finalized days later. Rejected: letting the sweep retire the upload and starting the source again under the same ID. Review found three failures in that: a link issued just before retirement, a stored 2 GiB file thrown away by the documented recovery steps, and an upload landing after its row was purged, which leaves the object in the bucket for good.
11. **A JSON 404 when the routes are off.** SendRec sends every unmatched path to the web app, which answers 200 with HTML. So whenever the routes are not started, for want of verifiers or for any fault in decision 6, SendRec still registers the editorial path prefix, with a handler that answers a JSON 404.
12. **No share link.** Every SendRec video has a share token, and outside the MPD managed workspace anyone who holds it can play the video on the watch and embed pages with no password. The token is also the stem of a recording's object keys. An editorial master must not be reachable that way. The guard that already sits on every share-token route, `MPDPublicAccess`, answers 404 for a token that belongs to an editorial source, no editorial answer carries the token, and with keys taken from the video ID the token appears in no object key. Rejected: a random share password, which leaves a live link and a password page for an unpublished master.

## Route contract

For the Command Centre client. All paths are under the SendRec base URL of the chosen stack.

**Common rules**

- Send `Authorization: Bearer <token>`. A missing or wrong token answers 401. On a stack where the routes are not started every editorial path answers a JSON 404.
- Bodies and answers are JSON unless stated. Every answer carries `Cache-Control: no-store`. An error is `{"error": "<text>"}`.
- `sourceId` is the Command Centre's stable ID: 1 to 64 characters, letters, digits, `.`, `_` and `-`, starting with a letter or digit. A UUID fits.
- The routes are rate limited per caller address. A 429 carries `Retry-After`. Poll status no more than once every 10 seconds.
- `transcriptVersion` is a whole number that grows each time the stored transcript changes. It can skip numbers. Compare it for equality only.

**1. Create an upload: `PUT /api/integrations/editorial/sources/{sourceId}`**

Body: `{"contentType": "video/mp4", "fileSize": 1932735283, "durationSeconds": 3541}`. `fileSize` is the exact byte count, from 1 to 2147483648. `durationSeconds` is the length in whole seconds, from 1 to 3600. SendRec stores it and does not measure the file.

| Answer | When | Body |
|---|---|---|
| 201 | New source | `{"sourceId", "videoId", "status": "uploading", "created": true, "upload": {"method": "PUT", "url", "headers": {"Content-Type": "video/mp4", "If-None-Match": "*"}, "expiresAt"}}` |
| 200 | Same ID, same file, upload unfinished, at any age | The same, with `"created": false` and a fresh `upload` |
| 200 | Same ID, already finalized | `{"sourceId", "videoId", "status": "ready", "created": false, "upload": null}` |
| 409 | Same ID with another `fileSize`, `contentType` or `durationSeconds` | error |
| 400 | Bad `sourceId`, body, content type or duration | error |
| 413 | `fileSize` over the cap | error |

The upload is one S3 PUT of exactly `fileSize` bytes with the given headers. It must start before `expiresAt`, 30 minutes after the answer. It does not resume: after a dropped connection, call create again and PUT from the first byte. If S3 answers 412 the file is already there, so go to finalize. An unfinished upload does not expire: create and finalize work for the same source at any age. A different file needs a new source ID. The caller may hand the link to a browser. The browser's origin must then be in the bucket's CORS list, which is the `editorialUploadOrigins` deploy setting. A browser upload through the Command Centre backend is not an option for 2 GiB: Cloudflare limits request bodies (100 MB on its Free and Pro plans, to be confirmed for MPD's plan).

**2. Finalize: `POST /api/integrations/editorial/sources/{sourceId}/finalize`**

No body. SendRec checks the stored file's size and type, then starts the thumbnail and the transcript.

| Answer | When | Body |
|---|---|---|
| 200 | Finalized now, or already finalized | the status body below |
| 409 | The file is missing, or its size or type differs | error |
| 404 | Unknown `sourceId` | error |

**3. Status: `GET /api/integrations/editorial/sources/{sourceId}`**

```json
{
  "sourceId": "…",
  "videoId": "…",
  "status": "uploading",
  "fileSize": 1932735283,
  "durationSeconds": 3541,
  "transcript": {"state": "pending", "version": null},
  "updatedAt": "2027-01-04T01:02:03Z"
}
```

`status` is `uploading` or `ready`. `durationSeconds` is the declared length. `transcript.state` is `pending`, `running`, `done`, `failed` or `no_audio`, and it is `pending` before finalize. `transcript.version` is null until a transcript is stored. 404 for an unknown `sourceId`.

**4. Read the transcript: `GET /api/integrations/editorial/sources/{sourceId}/transcript`**

200: `{"sourceId", "transcriptVersion": 2, "segments": [{"start": 0.0, "end": 7.42, "text": "…"}], "vtt": "WEBVTT\n\n…"}`. Times are seconds from the start of the source. A segment carries `"speaker"` only when a corrected WebVTT named one with a `<v Name>` tag; a leading "Name:" stays part of the text. 409 until `transcript.state` is `done`. 404 for an unknown `sourceId`.

**5. Write a corrected transcript: `PUT /api/integrations/editorial/sources/{sourceId}/transcript?transcriptVersion=2`**

Body: the WebVTT, `Content-Type: text/vtt`, 5 MB at most. `transcriptVersion` is the version the editor read, or 0 when no transcript is stored, which is how an editor recovers a `failed` or `no_audio` source.

| Answer | When | Body |
|---|---|---|
| 200 | Stored | `{"sourceId", "transcriptVersion": 3, "segments": […]}` |
| 409 | The stored version is not the one named, or the source is not finalized | error |
| 400 | Not valid WebVTT, any cue with an unreadable timing line or no text, or `transcriptVersion` missing | error, naming the first bad cue by its position |
| 413 | Over 5 MB | error |

Each cue becomes one segment, in order, with its own start and end, or the whole write is refused. A write while a transcription is running replaces it: the running job's result is discarded.

## Mezzanine contract

The producer exports a mezzanine, not the camera master. SendRec stores what it is given and does not check the codec.

- MP4, H.264 video with the `avc1` tag, AAC audio, at most 1920x1080 and 60 frames a second.
- 60 minutes at most, and 2147483648 bytes at most. For 60 minutes that is 4.7 Mbit/s for video and audio together. Video at 4 Mbit/s and audio at 160 kbit/s gives 1.87 GB.
- Reference export: `ffmpeg -i master.mov -vf scale=-2:1080 -c:v libx264 -preset slow -b:v 4M -maxrate 4.5M -bufsize 9M -pix_fmt yuv420p -c:a aac -b:a 160k -movflags +faststart mezzanine.mp4`

## Where editorial media lives

The application work above is the same under each option. What differs is the stack that runs it.

### a. A third stack from the same code

`SendRecEditorial`, from a new `EnvironmentConfig`: its own bucket, database, task role, cluster and workers, and its own CloudFront hostname. Its task role can read and write its own bucket only.

- For: editorial media and its jobs are apart from patient video by construction. Editorial releases do not ride clinical releases. Later work (derived renders, burned captions) gets an encode slot nobody else waits on.
- Against: `SendRecStack` assumes two environments in about a dozen places (`config.production()` and pinned CloudFormation IDs), so a third needs infrastructure work and tests before a first deploy. It costs money every month whether an episode is processed or not. It needs its own release steps.
- Monthly cost, estimated at Sydney on-demand list prices in USD before tax, read from the AWS price list API on 21 December 2026 and from `docs/agents/claude/capacity.md`:

| Item | Basis | Per month |
|---|---|---|
| Fargate, one task of 2 vCPU and 4 GB, always on | (2 x $0.04856 + 4 x $0.00532) x 730 h | $86.43 |
| RDS db.t4g.micro, single AZ | $0.025 x 730 h | $18.25 |
| RDS storage, 20 GB gp3 | 20 x $0.138 | $2.76 |
| Load balancer | $0.0252 x 730 h, plus about $3 of capacity units as in the production estimate | $21.40 |
| Logs, three secrets, CloudFront, image storage | estimate | about $5 |
| **Fixed** | | **about $134** |
| Each 60 minute episode | Transcribe $0.36, storage of 2 GiB $0.05 a month, up to 4 GiB through the NAT gateway $0.24 | under $1 |

  Stopping the task between episodes would cut the fixed cost to about $47, and the routes would answer nothing while it is stopped. The estimate does not assume it.
- Account and grant. Recommended: the Production account `891612549531`, where the Command Centre that calls it runs and where MPD keeps lasting workloads. The grant is `ProductionMaintenance` on Production, in two windows of one hour, the longest a request allows:
  1. Create the stack: `cdk deploy SendRecEditorial` with the release image, which creates the bucket, database, load balancer, distribution and service and runs the migrations. About 40 minutes of CloudFormation, by estimate.
  2. Create the token secret, redeploy with `editorialSecretArn`, and prove one synthetic source end to end.

  Each later editorial release is one more window until the deploy pipeline carries a stage for it. The alternative is the Staging account `537421187871`: no temporary grant, because the standing developer role deployed `SendRecStaging` and can deploy this, and an account boundary between editorial media and patient video. Against it, a lasting workload would live in the account MPD uses for rehearsal.

### b. The existing staging stack, for the pilot only

The routes ship in a normal staging release and are turned on by naming the token secret. Editorial sources sit in their own workspace in staging's database and bucket.

- What staging holds today, read on 21 December 2026: 361 objects, 187 MB in all, every one under `recordings/`, the largest 31 MB, the newest written on 5 December. Nothing is under `imports/`, so no Vimeo file was ever copied there. Staging's MPD integration points at staging mpd-api and Staff OS on app-staging.
- Patient media: none found, and none on record. `infrastructure/DEPLOYMENT.md` records every staging check as made with synthetic identities, speech and video, and `CLAUDE.md` requires that. The sizes match short test takes. The objects themselves were not opened.
- For: no new stack, no monthly cost, no temporary grant. Transcribe already runs there. With no re-encode an editorial source takes no encode slot from staging's rehearsals. An account boundary separates the pilot from patient video.
- Against: staging restarts on every staging release and in drills, and a transcription cut off by a restart starts again, at another $0.36. Backups are kept 7 days and the bucket has no versioning. The standing developer role can list the staging bucket, as the read above did, so assume anyone holding it can read the pilot master. `CLAUDE.md` says staging media is synthetic, so one cleared, unpublished master there is an exception the operator has to allow in writing. The production Command Centre would depend on a staging service for the length of the pilot.
- Leaving staging afterwards needs no migration tool: the master is uploaded to the new stack under the same source ID and the corrected WebVTT is written back.

### c. A workspace inside the production stack

Rejected. The evaluation's reasons were checked against `SendRecStack.java` and the live service:

- One bucket: confirmed. The stack has one `Recordings` bucket, and a workspace is a database column, not a key prefix.
- One task role: confirmed. The role has read and write on the whole bucket, so new editorial code would run in the process that can read every patient recording.
- "The only encode slot": corrected. `MAX_CONCURRENT_ENCODES=1` is per task and production runs two tasks, so there are two slots. Under this change an editorial source is not re-encoded and would take neither. The slot is not the reason.
- Not in the evaluation, and the stronger reasons: one database, so editorial rows share the clinical migrations and restores; one transcription queue, taken in order across every workspace; one release train, so each editorial change would ship as a clinical production release under a `ProductionMaintenance` grant; and one hostname, the one patient links use.

### Recommendation

- **Pilot: b.** It is the only option with no new infrastructure between approval and 4 January, across the holidays, and it keeps the pilot away from patient video by an account boundary. It asks the operator for a written exception to "staging is synthetic" for one cleared episode, to end when the pilot does.
- **Afterwards: a**, in the Production account, as its own change once the pilot has run. Publishing on a schedule should not depend on a stack that restarts for rehearsals.

## What needs the operator

Listed, not asked for here.

1. The review of this proposal, which `CLAUDE.md` requires before apply.
2. The choice for the pilot and for afterwards among a, b and c.
3. If b: the written exception for one cleared, unpublished master on staging.
4. If a: the monthly cost, the account, and the `ProductionMaintenance` grants above if it is Production.
5. The editorial token: made and kept for the Command Centre by a person, with only its SHA-256 verifier given to SendRec's secret. A session does not copy a credential between machines.
6. The Command Centre origin to allow for browser uploads, if a browser does the PUT.

## Risks and trade-offs

- A 2 GiB single PUT that fails late costs a full re-upload. Multipart upload removes that and is a named non-goal.
- SendRec does not check the mezzanine's codec or measure its length. A file that is not a playable MP4 shows as a transcript failure, not a clear refusal, and a wrong `durationSeconds` shows in status and shifts the transcription deadline.
- A source that is created and never finalized stays `uploading` until an operator removes it. The pilot has no delete route.
- A master longer than 60 minutes is refused. Lifting that needs the transcription deadline lifted with it.
- Editorial sources feed three readiness metrics in `internal/readiness/metrics.go`: an upload unfinished after an hour counts in `UploadFailures`, a failed transcript in `ProcessingFailures`, and a transcript still waiting or running past the metric's window in `OldProcessingJobs`, which a 60 minute source on the Whisper fallback will do. Only a stack built with the production configuration has alarms on them. Staging has none, and neither would a third stack on its own configuration.
- A failed transcript has no retry route in the pilot. The transcription queue retries a job whose worker died, Transcribe falls back to local Whisper, and after that the editor writes a WebVTT at version 0 or an operator requeues the job.
- The share-link guard is the one new line of defence in shared code. Its test has to cover every token route, the watch page and the embed page among them.
- Segments run up to 10 seconds, so a cut point chosen from them is accurate to a segment, not a word. Word timecodes are a named non-goal.
- Under b, a staging release during the pilot interrupts processing for a few minutes.

## Corrections to the evaluation

1. Corrected transcript "as it stands": no. The existing write merges cues, drops a cue it cannot read and can rename a cue's opening words as a speaker (decision 5).
2. "The only encode slot": one per task, two in production (option c).
3. Amazon Transcribe "recorded only as a staging trial": the repository's record is behind. Production's running task definition has `TRANSCRIPTION_PROVIDER=aws`.

4. Speaker names "only from `<v Name>` tags": the parser also takes a leading "Name: " on a cue's first line as a speaker (decision 5). No transcription engine supplies one, as the evaluation said.

Confirmed as stated: the 2 GiB cap (`SendRecStack.java:334`), one non-resumable presigned PUT, segments of at most 10 seconds with word times dropped, a repeated plain create making a second video, the import's idempotency by external ID, and the SHA-256 token check.
