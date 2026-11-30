## ADDED Requirements

### Requirement: Caption-shape response header

The authenticated managed metadata GET SHALL return `X-MPD-Caption-Shape` as a response header when requested with `?caption=1`. The value SHALL be `absent` for no caption object key, `video_uuid` for a WebVTT basename matching the stored video UUID with an optional twelve-digit lowercase hex replacement suffix, or `other` for any other key. The header SHALL contain only the enum. The response JSON SHALL keep its existing fields.

#### Scenario: An authenticated caller reads metadata

- **WHEN** an authorized caller requests metadata with `?caption=1`
- **THEN** the response header carries the enum for the same recording and media version

#### Scenario: An existing client reads metadata

- **WHEN** the client requests metadata without `?caption=1`
- **THEN** the server skips caption classification and the response keeps its existing headers and JSON

### Requirement: Correlate admitted legacy renewals

The serving log SHALL keep the existing redacted path and add `path_fingerprint` only on 200 renewals that pass the persisted legacy link-only grant and media URL signing. The field SHALL be lowercase hex of the first 16 bytes of SHA-256 over the exact token. The server SHALL keep the raw token out of request logs.

#### Scenario: An admitted legacy token renews

- **WHEN** an admitted legacy token returns 200 after media preparation
- **THEN** the serving log contains the reproducible fingerprint and the redacted path

#### Scenario: Another path or token is used

- **WHEN** the request returns a non-200 status, uses an ordinary token, or hits a different route
- **THEN** the request log keeps its existing redaction and omits the fingerprint
