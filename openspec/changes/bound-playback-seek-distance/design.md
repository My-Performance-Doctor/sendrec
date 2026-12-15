## Decision

Request a keyframe at each four-second boundary with the FFmpeg output option `-force_key_frames expr:gte(t,n_forced*4)`. Keep automatic scene cuts. Use elapsed time because a fixed 120-frame interval takes eight seconds at 15 fps and two seconds at 60 fps.

Apply the option only when [normalising MP4 or QuickTime](../../../internal/video/normalize.go) or [converting WebM](../../../internal/video/transcode.go). The shared video options also reach trimming and webcam composition. Keep the current frame calculation, constant rate factor 23, `veryfast` preset, 60 fps ceiling, audio options, thread limits and `+faststart`.

## Local comparison

On 15 December 2026, an offline test compared four settings on five synthetic screen recordings at 30 fps. It matched the baseline arguments against SendRec's Go command builders at `6a74ab4`. It used FFmpeg 6.1.2 from the pinned Linux amd64 image under emulation, with two CPU cores and 4 GiB of memory. All inputs had stereo audio and used the current noise filter.

Each row below gives the total MP4 size in decimal MB. The audio trial requested 192 kbps AAC as proposed in [#57](https://github.com/My-Performance-Doctor/sendrec/pull/57). That setting is independent of this proposal.

| Input | Current | 4 s only | Audio only | Both |
| --- | ---: | ---: | ---: | ---: |
| Moving screen, MP4, 14 s | 2.584 | 2.696 | 2.701 | 2.808 |
| Same scene, WebM, 14 s | 1.387 | 1.529 | 1.500 | 1.641 |
| Higher input bitrate, MP4, 14 s | 1.132 | 1.248 | 1.251 | 1.360 |
| Static screen, MP4, 60 s | 1.524 | 1.845 | 2.034 | 2.334 |
| Wide moving screen, MP4, 60 s | 11.025 | 11.336 | 11.520 | 11.825 |

For each possible target frame, count the bytes from the start of the preceding keyframe through the end of the target packet. Include interleaved audio. The table gives the 95th percentile in decimal kB. It estimates the work for a seek outside the buffer. Actual players may read larger ranges.

| Input | Current | 4 s only | Audio only | Both |
| --- | ---: | ---: | ---: | ---: |
| Moving screen | 1,419 | 746 | 1,484 | 773 |
| WebM | 745 | 500 | 806 | 526 |
| Higher input bitrate | 616 | 424 | 681 | 450 |
| Static screen | 191 | 116 | 258 | 146 |
| Wide moving screen | 1,452 | 736 | 1,516 | 767 |

Four-second keyframes reduced this measure by 31–49%. The maximum gap fell from 8.33 to 4 seconds. Each clip kept its frame count. Changing the audio setting alone preserved the video packet hash for each keyframe setting. The largest difference between track lengths was 20 ms. Track lengths cannot establish lip sync.

On the static screen, the shorter interval added 0.32 MB per minute. Together the two proposals added 0.81 MB per minute. A phone that plays a whole recording without seeking could pay that full cost. Measure real playback before choosing a default.

Separate synthetic checks covered short, resized and variable-rate recordings. At 30000/1001 fps the first frames on or after the boundaries were keyframes at 4.004 and 8.008 seconds. The three-second sample at 15 fps kept all 45 frames. A sample with sparse timestamps had 320 input frames and 420 output frames. Check duplicate frames against the current conversion before attributing them to the interval.

## Repeat the comparison

1. Use a fictional moving screen at 1920 × 1080. Encode it at 2.5 and 6 Mbps in H.264 MP4 with in-band parameter sets (`avc3`), and at 2.5 Mbps in VP9 WebM. Use 128 kbps stereo AAC for MP4 and Opus for WebM. Add a static MP4 and a 1920 × 748 moving MP4. Keep the original aspect ratios.
2. Run the current conversion, then add only the keyframe option, only `-b:a 192k`, then both. Keep the same noise filter for each run. Log file sizes and encoder resource use. Repeat on native hardware because the filtered audio can vary under emulation.
3. Read the video packets with `ffprobe -select_streams v:0 -show_packets -show_entries packet=pts_time,pos,size,flags -of json`. Verify presentation times increase in packet order. For each packet subtract the most recent keyframe's byte offset from the packet's end offset. Compare the 95th percentiles. Decode after a seek as a separate check.

## Before release

Check pauses, resizing, sparse timestamps, fractional frame rates and the 60 fps cap. A boundary can fall between frames. Review the first frame at or after each boundary and look for repeated forced keyframes after gaps. Measure actual seek latency, range sizes, text clarity, audio sync, CPU, memory and time to publication with synthetic recordings on the target devices and worker class. Local packet measurements cannot establish a network or device speedup.

Rollback restores the previous command for future jobs. Existing files need no migration.
