## 1. Review

- [ ] 1.1 Obtain Sami's review of the scope, byte cost and copy criteria before applying this proposal.

## 2. Implementation after review

- [ ] 2.1 Add tests for the existing video decision, rotation and selection with absent, ambiguous, mono, stereo and multi-track audio.
- [ ] 2.2 Share the AAC target selection between normalisation and WebM conversion. Preserve filter choice on initial jobs, retries and recovered jobs.
- [ ] 2.3 Verify the narrow MP4 copy path. Test timestamps, AAC profiles, bitrate limits, invalid packets, pause, resize and seek. Fall back safely when a check fails.
- [ ] 2.4 Verify timeout, cancellation, media replacement, lease loss and failed publication. Keep temporary files private and remove them on every exit.

## 3. Validation

- [ ] 3.1 Run the repository checks. Repeat the filtered comparisons on the pinned native worker image. Check channel consistency and the conversion time, memory and byte budgets.
- [ ] 3.2 With staging access, use fictional reviews to compare clean, distant and noisy speech on headphones and phone speakers. Check sync, private playback and revocation.
- [ ] 3.3 Confirm the rollback with new jobs and jobs already queued. Do not rewrite historical recordings.
