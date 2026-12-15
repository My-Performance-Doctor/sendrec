## Why

A player can need more than eight seconds of earlier video to decode a frame after a seek. The current H.264 encoder allowed 250 frames between keyframes on a synthetic 30 fps recording. A keyframe lets the player start decoding without the earlier frames.

## What Changes

Request a keyframe every four seconds on new MP4, QuickTime and WebM conversions that SendRec already performs. Keep automatic keyframes at scene changes. Leave the decision to convert, frame size, frame rate cap, audio settings, encoder limits and publication checks unchanged.

### Non-goals

Do not rewrite compatible uploads, existing videos, edits or webcam compositions. Keep a single private MP4. This proposal makes no change to the player, permissions or storage access.

## Capabilities

### New Capabilities

- `playback-seek-distance` limits how far back a player needs to start decoding on newly converted recordings.

### Modified Capabilities

None. Keep the requirements of `encode-capacity` and `resized-recording-playback`.

## Impact

Extra keyframes increase storage and transfer. The [local measurements](design.md) show the cost of four-second keyframes alone and with the separate audio proposal. The largest relative increase occurred on a static screen. The original upload size stays the same.

## Approval

Proposal only. Sami must review the interval and its cost before implementation. No encoder, deployment or data change is included.
