## ADDED Requirements

### Requirement: Caption-shape response header

The authenticated managed metadata GET SHALL return `X-MPD-Caption-Shape` as a response header. The value SHALL be `absent` for no caption object key, `video_uuid` for a WebVTT basename matching the stored video UUID with an optional twelve-digit lowercase hex replacement suffix, or `other` for any other key. The header SHALL contain only the enum. The response JSON SHALL keep its existing fields.

#### Scenario: An authenticated caller reads metadata

- **WHEN** an authorized caller requests metadata
- **THEN** the response header carries the enum for the same recording and media version

#### Scenario: An existing client reads metadata

- **WHEN** the client validates existing metadata JSON
- **THEN** the metadata JSON keeps its existing fields

### Requirement: Correlate admitted legacy renewals

The serving log SHALL keep the existing redacted path and add `path_fingerprint` only on renewals that pass the persisted legacy link-only grant and ready media checks. The field SHALL be lowercase hex of the first 16 bytes of SHA-256 over the exact token. The server SHALL keep the raw token out of request logs.

#### Scenario: An admitted legacy token renews

- **WHEN** an admitted legacy token passes the renewal gate
- **THEN** the serving log contains the reproducible fingerprint and the redacted path

#### Scenario: Another path or token is used

- **WHEN** the request is denied, uses an ordinary token, or hits a different route
- **THEN** the request log keeps its existing redaction and omits the fingerprint
