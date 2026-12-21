## Why

The Command Centre's Content Studio turns one approved studio recording, a 30 to 60 minute master, into an episode, a letter and posts. Its first step (STUDIO-3) needs the master stored once, transcribed with timecodes and corrected by an editor. SendRec already uploads, stores and transcribes video, so the Studio extends SendRec and builds no second media service. SendRec has no route a service can call to create an upload or write a transcript, and editorial media has to stay away from patient video.

The pilot is 4 January 2027: one episode taken end to end with nothing published. This change is that slice and no more.

## What Changes

- A new service route group, `/api/integrations/editorial/sources/{sourceId}`, behind the bearer-token check the MPD service routes use, with tokens of its own (`EDITORIAL_TOKEN_HASHES`). Without tokens every editorial path answers 404.
- Create an upload by a stable source ID, with the file's size and its length in seconds, 60 minutes at most. A repeat with the same ID answers with the first source and makes no second one. While the upload is unfinished, the repeat returns a fresh upload link, at any age: the sweep that retires an upload left unfinished for 24 hours skips editorial sources.
- The upload is the existing single presigned S3 PUT, written once. It takes a mezzanine MP4 of 2 GiB or less, which is the deployed `MAX_UPLOAD_BYTES`. The single PUT does not resume: an interrupted upload starts again from the first byte, against the same source.
- Finalize, read processing status, read the transcript as timed segments and as WebVTT, and write a corrected WebVTT against the transcript version the editor read.
- An editorial source is stored as uploaded. SendRec does not re-encode it, so it never takes an encode slot and its file never changes. A corrected master is a new source ID.
- The corrected WebVTT keeps one segment per cue, or is refused whole. The existing staff upload merges cues less than 2 seconds apart, drops a cue it cannot read and can take a cue's opening words as a speaker name, each of which would damage an editor's transcript.
- Editorial sources live in a workspace of their own that is not an MPD managed workspace, so mpd-api receives no event for them and the MPD service routes cannot read them.
- An editorial source has no share link. Outside the managed workspace a SendRec video plays for anyone who holds its share token, so the share-token routes refuse an editorial source and its storage keys do not carry the token.
- Two deploy settings, off by default: the secret that holds the token verifiers, and the browser origins allowed to PUT to the bucket.
- Amazon Transcribe is the provider for a long recording. It is on main and runs on staging and production today; this change adds no provider code.

## Where editorial media lives: the operator's choice

The design sets out three options with their trade-offs. The recommendation is the existing staging stack for the pilot, and a third stack of its own afterwards. A workspace inside the production stack is rejected. The application work in this change is the same under every option, and `tasks.md` puts it first.

## Non-goals

Named so nobody builds them early. Each comes after the pilot, as its own change:

- Speaker turns from the transcription engine.
- Word timecodes.
- Multipart, resumable upload, and any master over 2 GiB or 60 minutes.
- Cuts stored as references to the source.
- The 9:16 Short with burned captions.
- The X clip.
- A transcript retry route and a delete route. For the pilot an editor recovers a failed transcript by writing a WebVTT, and an operator removes a source.
- Any change to how patient video or the MPD service routes behave. Production gets the new table and the dormant code with its next ordinary release, and the routes stay off there.

For the pilot an editor cuts the Short and the clip by hand, from the segment timecodes the Studio shows.

## Capabilities

### New Capabilities

- `editorial-sources`: a service API that stores one editorial master per stable source ID, reports its processing, and reads and corrects its segment-level transcript, apart from MPD managed video.

### Modified Capabilities

None.

## Impact

- New: `internal/video/editorial_sources.go` and its tests, migration `000088_editorial_sources`, a route registration in `internal/server`, configuration in `cmd/sendrec/main.go`.
- Changed in shared code: the share-token guard in `internal/video/mpd_access.go`, which gains the refusal of editorial sources, the key stem that already takes an imported video's keys from its ID, and one clause in the stale-upload sweep in `internal/video/cleanup.go`.
- Changed: `SendRecStack.java` and its test for the two deploy settings. Under the third-stack option, also a new `EnvironmentConfig` and a branch in `SendRecApp.java`.
- Callers: the Command Centre backend, through a client another worker builds from the route contract in `design.md`.
- Migration `000088` and the new code reach every stack, production included, with its next ordinary release. The routes stay off, and no template changes, until a deploy names the token secret.
- Operator-only: the review of this proposal, the choice between the isolation options, and any AWS grant. They are listed in `design.md` under "What needs the operator".

## Approval and delivery

SendRec's `CLAUDE.md` requires Sami's review before apply. This pull request carries the proposal only: no application code, no deploy and no AWS resource. Humans merge it.
