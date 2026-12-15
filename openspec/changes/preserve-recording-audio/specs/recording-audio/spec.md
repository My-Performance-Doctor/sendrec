## ADDED Requirements

### Requirement: Preserve compatible speech when only the picture needs conversion

For an MP4 that already needs normalisation, SendRec SHALL copy the single AAC-LC audio stream only when the worker verifies its compatibility, timing and size limits and the job has no audio filter. The worker SHALL still normalise the picture.

#### Scenario: A browser recording changes size

- **WHEN** a recording uses in-band H.264 parameters, has one eligible AAC-LC track and requires no audio filter
- **THEN** the normalised file contains the same audio packets in the same order with equivalent presentation times
- **AND** the picture uses the existing fixed frame and supports seeking after the resize

#### Scenario: A recording needs noise reduction

- **WHEN** the job specifies noise reduction, including after recovery
- **THEN** the worker applies the selected filter once and encodes the result
- **AND** it never copies unfiltered audio in place of the filtered track

#### Scenario: Unknown filter decision

- **WHEN** the worker cannot verify that the job permits unfiltered audio
- **THEN** it does not use the copy path
- **AND** an unavailable required filter fails the attempt within the existing retry budget

#### Scenario: Copy is unsafe

- **WHEN** the input has an incompatible profile, an uncertain timeline, an excessive bitrate or a failed copy check
- **THEN** the worker uses the existing audio conversion path with the applicable AAC target
- **AND** no failed candidate becomes available for playback

### Requirement: Set the AAC bitrate from the channel count

For an existing MP4 or QuickTime normalisation or WebM transcode that must encode a single known audio stream, SendRec SHALL request 128 kbps AAC for one channel and 192 kbps AAC for two channels. The worker SHALL preserve the original channel count and the job's filter choice.

#### Scenario: Mono WebM

- **WHEN** the input has one mono Opus stream
- **THEN** the worker requests 128 kbps AAC and keeps one channel

#### Scenario: Stereo microphone with a filter

- **WHEN** the input has a single stereo track and noise reduction is enabled
- **THEN** the worker requests 192 kbps AAC after filtering and keeps two channels

#### Scenario: Missing or ambiguous audio

- **WHEN** the worker cannot establish exactly one mono or stereo stream
- **THEN** the existing stream selection, filter and encoding defaults still apply
- **AND** a silent video gains no audio track

### Requirement: Keep conversion and publication boundaries

The worker SHALL keep the existing video compatibility decision, conversion limits, retry budget and publication checks. Audio handling SHALL NOT change the owner, recording version, access checks or delivery route.

#### Scenario: Already compatible MP4

- **WHEN** the existing check accepts the uploaded picture
- **THEN** SendRec leaves the file unchanged without starting an audio conversion

#### Scenario: Replacement during conversion

- **WHEN** a newer upload replaces the input or the worker loses its lease
- **THEN** the previous conversion cannot publish its output for that recording

#### Scenario: A failed probe or conversion

- **WHEN** a required video probe or the final conversion fails
- **THEN** the existing failure and retry rules apply
- **AND** no audio-only object or temporary output becomes accessible
