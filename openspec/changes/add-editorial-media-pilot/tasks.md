Sections 1 to 3 hold under every isolation option and stand alone: they can be built, tested and merged before the operator chooses where editorial media lives. Sections 5 and 6 depend on that choice. No task starts before Sami has reviewed this proposal.

## 1. Editorial sources

- [ ] 1.1 Add migration `000088_editorial_sources`: the table that maps a source ID to one video, with the declared file size, content type and duration.
- [ ] 1.2 Read `EDITORIAL_TOKEN_HASHES`. With verifiers present, create or reuse the editorial service user and workspace by their fixed address and slug, safely when two tasks start together. Start the routes only when the service user is the workspace's owner and only member, the workspace is not an MPD managed workspace and transcription is on. Register the route group with the bearer-token check and the rate limit. When the routes are off, register the path prefix with a handler that answers a JSON 404.
- [ ] 1.3 Add create by source ID: validate the ID, content type, size and duration, insert the video and the mapping in one transaction, answer a repeat or a lost race with the first source, take every object key from the video's own ID, and sign a write-once upload link for the declared size.
- [ ] 1.4 Add finalize: check the stored file, mark the source ready and needing no conversion, queue the thumbnail and transcript once, and answer a repeat with the status.
- [ ] 1.5 Add the status read and the transcript read, as the route contract in `design.md` gives them.
- [ ] 1.6 Add the corrected-transcript write: WebVTT body of 5 MB at most, the version check, a strict parse that refuses the body on any unreadable cue and reads a speaker only from a voice tag, one segment per cue with no merging, and the new version in the answer.
- [ ] 1.7 Make the guard on every share-token route answer 404 for an editorial source's token, keep the token out of every editorial answer, and make the stale-upload sweep skip editorial sources.
- [ ] 1.8 Test against PostgreSQL 18, one test for each scenario in the spec. Among them: creation, repeats, the race, each refusal, the sweep leaving an unfinished editorial upload and still retiring an ordinary one, a finalize days after the file was stored, finalize and its repeat, the transcript deadline of a 60 minute source, the conversion sweep leaving a finalized source alone, a second PUT refused by storage, status and transcript reads before a transcript exists, the version check, cues kept apart, a cue with a colon, one unreadable cue refused, a write during a running transcription, recovery at version 0, a managed workspace refused, a workspace someone else made refused, two tasks creating the workspace together, no MPD event queued, an MPD service route not returning an editorial source, the watch and embed pages refusing an editorial source while an ordinary recording still plays, the 429, and a JSON 404 with the web app served whenever the routes are not started.

## 2. Deploy settings

- [ ] 2.1 Add the `editorialSecretArn` deploy setting to the stack: a secret in the stack's own account and region, whose `EDITORIAL_TOKEN_HASHES` key reaches the task. Without it the template is unchanged.
- [ ] 2.2 Add the `editorialUploadOrigins` deploy setting: exact lowercase https origins added to the recordings bucket's CORS rule.
- [ ] 2.3 Test both settings in `SendRecStackTest`: absent, present and invalid.

## 3. Local proof and the client's contract

- [ ] 3.1 Run the whole path on the local development stack with a synthetic mezzanine: create, PUT, a repeated create, finalize, status until the transcript is done, read, correct, read again.
- [ ] 3.2 Write the route contract and the mezzanine contract from `design.md` into `docs/mpd/editorial-sources.md`, for the Command Centre client.
- [ ] 3.3 Run `go test ./...`, the infrastructure tests and `openspec validate add-editorial-media-pilot --strict`.

## 4. Gate: the operator's choice

- [ ] 4.1 Record in this file and with the decision command which option the operator chose for the pilot and for afterwards. Then delete whichever of sections 5 and 6 does not apply to the pilot. If the third stack is chosen for afterwards only, section 6 moves to its own change after the pilot.

## 5. Pilot on the staging stack, if the operator chooses option b

- [ ] 5.1 Record the operator's written exception for one cleared, unpublished master on staging in `CLAUDE.md`, with its end date.
- [ ] 5.2 Confirm from the AWS organization that the AI services opt-out policy is in effect on the staging account, before any real audio is uploaded.
- [ ] 5.3 Create the staging secret with the token verifier the operator supplies. The token itself never passes through a session.
- [ ] 5.4 Release main to staging by the staging release runbook, naming `editorialSecretArn`, and `editorialUploadOrigins` if a browser uploads. Read back that the template changed only by those settings and the image.
- [ ] 5.5 Prove one synthetic 60 minute mezzanine end to end on staging, and record the times and the Transcribe cost in `infrastructure/DEPLOYMENT.md`.
- [ ] 5.6 Hand the base URL to the Command Centre worker. The pilot episode itself is run by the Studio, not by this change.
- [ ] 5.7 After the pilot, remove the pilot source and its files from staging, and turn the routes off there once the third stack serves them.

## 6. A third stack, if the operator chooses option a

- [ ] 6.1 Add the editorial `EnvironmentConfig` and the `targetEnvironment=editorial` branch, with its own bucket name, no bootstrap, a required release image and Amazon Transcribe. Give the stack no pinned IDs from staging or production. Test that synthesis creates a bucket, database, task role and service of its own, and that the task role reaches no other bucket.
- [ ] 6.2 Write its release steps beside the staging and production runbooks.
- [ ] 6.3 Confirm from the AWS organization that the AI services opt-out policy is in effect on the stack's account.
- [ ] 6.4 Under the operator's grant, deploy the stack, create the token secret, turn the routes on, and prove one synthetic 60 minute mezzanine end to end. Record the evidence and the first month's bill against the estimate in `infrastructure/DEPLOYMENT.md`.
