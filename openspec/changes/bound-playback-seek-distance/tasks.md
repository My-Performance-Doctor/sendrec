## 1. Review

- [ ] 1.1 Obtain and record Sami's review of the four-second interval and its scope before any application change.

## 2. Conversion

- [ ] 2.1 Add the interval to the normalisation and WebM conversion commands. Check that the encoder bounds, audio options and frame rate cap remain in place. Check that trim, composite and compatible MP4 uploads keep their previous behaviour.
- [ ] 2.2 Exercise MP4, QuickTime and WebM conversions with FFmpeg. Inspect keyframe times, frame counts and audio duration for short, fractional-rate, 30 fps, 60 fps, sparse and resized inputs. Decode the first frame after a resize from a seek and check its size and black bars.

## 3. Verification

- [ ] 3.1 Run the repository checks and compare the local lab results for current and proposed settings. Record seek distance, file size, peak memory, CPU, audio sync and text fidelity.
- [ ] 3.2 When authorised, test synthetic staging recordings on the target phones and task class. Compare actual seek latency and bytes, playback through link renewal, recording availability and the effect of revocation. Record results before release review.
