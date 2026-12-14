## Why

A doctor can hear clear speech in the browser preview and a thinner voice in the converted file. The browser has already encoded the microphone. When SendRec has to rebuild the video, it also runs any selected noise filter and encodes the audio again at the AAC encoder's default bitrate. In one local replay, mono audio fell to about 70 kbps. A second lossy encode cannot restore consonants lost during capture.

## What Changes

For MP4 or QuickTime normalisation and WebM transcoding that already require conversion, use one audio policy.

- Preserve a compatible AAC-LC track in MP4 when no filter or timing change is needed and the track passes the checks in the [design](design.md).
- When encoding a single known microphone track, request 128 kbps AAC for mono or 192 kbps for stereo. Keep the selected noise filter and the track's channel count.
- Check the repeatability of filtered audio on the native worker build. The proposal includes a test for a variation seen in emulation. It leaves thread limits unchanged unless a separate capacity check supports changing them.

The Staff recorder can ship independently. This change requires no client signal, API field or migration.

## Non-goals

Do not change which videos require conversion, layouts, frame sizes, frame rates, editing, webcam composition, transcription, access controls or the noise reduction preference. Do not replace existing playback files.

## Capabilities

### New Capabilities

- `recording-audio` defines when a conversion can retain the encoded speech and how it budgets a necessary audio encode.

### Modified Capabilities

None.

## Impact

The change would affect the existing conversion workers. It can increase playback bytes for files that need a new audio encode. The [local measurements and verification plan](design.md) separate codec loss from noise reduction and capture settings.

## Approval

Proposal only. Sami must review the policy before implementation. No encoder, database or deployment change is included.
