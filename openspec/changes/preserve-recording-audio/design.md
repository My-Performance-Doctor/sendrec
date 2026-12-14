## Decision

Use the existing conversion decision. Preserve compatible speech if only the video needs work. If the worker must encode audio, set a bitrate for the channel count. Honour the existing noise reduction choice.

[MP4 normalisation](../../../internal/video/normalize.go) rebuilds a browser's `avc3` picture because its size can change during recording. [WebM transcoding](../../../internal/video/transcode.go) converts Opus to AAC for playback. Both paths currently select AAC without a bitrate. A compatible MP4 can already skip conversion. Keep that path.

## Selection

1. Keep the existing video probe and frame calculation. The current probe selects only `v:0`. Obtain a separate bounded audio summary from the same private input for jobs that already need conversion. Preserve video stream selection, rotation and the required video probe failure path. Do not trust a client codec label.
2. Consider copying only when the container is MP4 and the inspection finds one unencrypted AAC-LC track with valid configuration, one or two channels, 44.1 or 48 kHz and a known average bitrate at most 256 kbps. Require a bounded, monotonic timeline without unexplained gaps, edits or offsets. Require a confirmed decision that noise reduction is off. An absent job field, failed preference read or missing filter is insufficient. Exclude mixing, trimming and timing correction.
3. For an eligible track, keep the video arguments and use `-c:a copy`. Before publication, verify the output still decodes, the audio packet sequence and presentation times match the input, and the conversion introduces no new sync error. Account for time-base rounding. If eligibility is uncertain, encode. If the copy fails validation, discard it. Allow at most one encode fallback within the original lease, timeout and resource budget. Otherwise use the existing retry path.
4. For one known mono or stereo track that needs encoding, use the existing filter when selected, then `-c:a aac` with `-b:a 128k` or `-b:a 192k` respectively. Do not force a new channel count or sample rate. Keep the existing defaults on missing, unknown, multi-stream or surround audio. Never add a silent track.
5. Apply the same policy to a recovered job. A missing filter configuration must never be treated as permission to copy a track marked for filtering. If a required filter is unavailable, fail the attempt within the existing retry rules.

Keep the [finalisation choice](../../../internal/video/video_crud.go), the stored noise-reduction flag and the [recovery path](../../../internal/video/mpd_processing.go) consistent. Keep the existing user and recording scope, private temporary files, object keys, leases, version checks and revocation checks. Do not create a downloadable audio file, expose a source URL or log raw probe output. Do not change transcript inputs or editing jobs.

## Local measurements

SendRec revision `091cf44`, pinned FFmpeg 6.1.2 image, offline Linux amd64 container on an Apple silicon host. The two test sets used different phrases from the same two speakers. The image digest was `sha256:1873a2db2afa5a76aa30699c149ed6675480fd7724fae2b18cd694b5eb105a20`. Each included six clean, two quieter and four noisy phrases. The input came from [C. Valentini-Botinhao's 2017 speech dataset](https://doi.org/10.7488/ds/2117), [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/). The test selected, level-adjusted and encoded excerpts. The repository contains measurements only.

### Isolate the second encode

For each source, run the configured noise filter once. Split its output into a floating-point reference and several AAC encodes. This compares the encoders against exactly the same filtered samples. It does not measure how much the noise filter itself changes speech.

| Input | Target | Default | Proposed | Median paired gain | Added MB/min |
| --- | ---: | ---: | ---: | ---: | ---: |
| Stereo AAC | 192 kbps | 31.25 dB | 41.36 dB | 7.22 dB | 0.455 |
| Stereo Opus | 192 kbps | 31.29 dB | 41.00 dB | 7.67 dB | 0.460 |
| Mono AAC | 128 kbps | 25.63 dB | 36.90 dB | 10.75 dB | 0.412 |

Each of the 24 [paired measurements](measurements.csv) per input had less encoding error at the proposed target. A larger signal-to-error ratio means the decoded samples are closer to the reference. The paired gain is the median of the individual differences. File sizes include audio container overhead and cover the complete fixture. The stereo 256 kbps alternative reduced error further at a higher delivery cost. The 192 kbps target keeps the observed extra audio below half a megabyte per minute on these files. Actual rates vary with content.

### Capture and playback together

With the same browser source and current four-thread filter limits, the median absolute change in the 4–12 kHz band fell from 0.43 dB to 0.31 dB for the proposed stereo AAC encode. The eight noisy phrases moved from 1.18 dB to 1.27 dB. These are different comparisons from the codec-only table. The end-to-end measure uses the original clean voice, so noise and noise removal both affect the result. It cannot establish listening preference.

For unfiltered stereo AAC, copying preserved the encoded payload hash of both speech files. We also normalised three fictional Staff videos in the same offline image. We limited the video encoder and filters to two threads for these runs. The files decoded without errors. In each file, all audio packet hashes and presentation times matched the input, in order.

| Action in the take | Matching audio packets | Picture end minus audio end before | After copy |
| --- | ---: | ---: | ---: |
| Pause and resume | 831 of 831 | −5.2 ms | −7.5 ms |
| Resize the window | 369 of 369 | +31.2 ms | +31.1 ms |
| Restart a muted microphone | 321 of 321 | +4.9 ms | +24.1 ms |

Compare the selected stream's packet payload hashes and presentation times using `ffprobe -select_streams a:0 -show_packets -show_data_hash sha256`. A fixed picture cadence can change the video end time even when audio is unchanged. These end times cannot establish lip sync. Test the alignment of timed sounds to numbered frames on both sides of a pause. Reject a copy if it shifts the audio timeline or loses speech.

## Repeat the comparison

- Use the named 48 kHz samples in the CSV in order within each set. Use the paired noisy files for the noisy rows. Reduce the quiet rows by 14 dB. Separate phrases by 230 ms. Start each set with 500 ms of silence, clean `p232_001` and one third of a second of silence. Ignore the warm-up. The original test also appended two desk and distance trials, excluded from the phrase counts.
- Feed each set through a simulated Chromium 151 microphone. The stereo captures used mono input preference, echo cancellation, no browser gain control or noise suppression, and a centred two-channel Web Audio output. Request 256 kbps AAC or 192 kbps Opus. For the mono control use one output channel, the original browser voice processing and a 128 kbps AAC capture target.
- For the codec-only test, use one filter thread for the split graph. Rebuild timestamps from the sample count in this test only to isolate codec error from capture clock jitter. Use `asetpts=N/SR/TB,arnndn=m=/app/models/std.rnnn,asplit=4` to feed a float reference and three AAC encodes. Compare the default with 96 and 128 kbps for mono, or 192 and 256 kbps for stereo. Decode and average channels. Align each phrase to the same reference. Compute `10 log10(sum(reference²) / sum((decoded − reference)²))`. Take the median across phrases.
- For the end-to-end test, keep the original timestamps and production thread limits. Align each phrase by correlation, then compare 20 ms Hann windows every 10 ms. Use reference windows where 4–12 kHz energy exceeds 250–3500 Hz energy and falls within 24 dB of the phrase's peak high-band energy. Subtract the median mid-band level shift in voiced windows where mid-band energy exceeds high-band energy by 10 dB and falls within 24 dB of the mid-band peak. Take the median absolute high-band change per phrase, then across phrases.

## Before release

- Recheck the pinned worker on native hardware. A separate synthetic repeat in emulation produced different filtered stereo waveforms with four threads. Twelve one-thread repeats matched. Changing `-filter_threads` affects video scaling too. Keep the current limit in this proposal and investigate any native variation before rollout.
- Repeat the conversion tests on the native worker with video present. Test offset audio, invalid metadata, clock gaps, a pause and a resize. Compare packet order, playback beyond a seek, duration, end sync, CPU, peak memory, storage, queue time and decoder compatibility. If the copy checks are too costly or unreliable, retain encoding and review the bitrate change on its own.
- Use fictional reviews to test on phones, laptop microphones and headsets. Check private playback, changed permissions, expired access and replacement during conversion. The local tests did not use production recordings, hosted services or patient devices.
- Roll back by restoring the previous conversion policy for future attempts. Preserve the job's filter decision and leave published media in place.
