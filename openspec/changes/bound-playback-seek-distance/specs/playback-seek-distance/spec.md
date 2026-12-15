## ADDED Requirements

### Requirement: New playback conversions have regular keyframes

When SendRec converts an uploaded MP4, QuickTime or WebM file to an H.264 playback file, the file SHALL start with a keyframe. For each four-second boundary on the playback timeline, the first available video frame at or after that boundary SHALL be a keyframe. A recording that ends before the next boundary SHALL NOT gain video frames to meet that boundary. A scene change MAY add other keyframes.

#### Scenario: A 30 fps MP4

- **WHEN** a continuous 14-second 30 fps MP4 with in-band parameter sets is normalised
- **THEN** a player can start decoding at 0, 4, 8 and 12 seconds
- **AND** the output has the same 420 frames

#### Scenario: A WebM with a fractional frame rate

- **WHEN** a WebM is converted at 30000/1001 frames per second
- **THEN** the first frame at or after each four-second boundary is a keyframe
- **AND** the conversion keeps the frame rate and audio timeline

#### Scenario: A window changes size

- **WHEN** the recorded window changes size before a four-second boundary
- **THEN** playback from the keyframe at that boundary still shows the whole window in the original output frame with its proportions intact

#### Scenario: A short recording

- **WHEN** the recording ends at three seconds
- **THEN** conversion adds no frame at four seconds

### Requirement: Existing playback decisions stay in effect

SendRec SHALL keep the existing decision about which uploads to convert. The keyframe rule SHALL NOT trigger a conversion of a compatible MP4 or a rewrite of previously published recordings.

#### Scenario: A compatible MP4

- **WHEN** the current checks accept an MP4 with widely spaced keyframes
- **THEN** the recording keeps its uploaded media bytes
