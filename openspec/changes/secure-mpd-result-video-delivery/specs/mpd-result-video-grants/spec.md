## ADDED Requirements

### Requirement: Playback uses the approved recording

For the new result grant contract SendRec SHALL require an exact match between the approved provider scope, video, media version, asset and grant generation and the object it serves. MPD API SHALL retain the clinical binding. SendRec SHALL NOT receive patient identifiers or infer approval from current publication.

#### Scenario: The selected recording changes

- **WHEN** the report points to a different recording or media version after selection, release or reprocessing
- **THEN** the original approval cannot issue or renew access to that replacement, even if it is ready, published and under the same report ID
- **AND** the replacement needs a new approval before result delivery

#### Scenario: A derivative changes

- **WHEN** the file, thumbnail or caption changes while the numeric media version stays the same
- **THEN** only a pinned asset with verified provenance from the approved version can be served
- **AND** a change between authorisation and object selection cannot substitute different bytes

#### Scenario: No reliable historical binding

- **WHEN** a prior result has only a report ID or cannot be tied to an approved source
- **THEN** a new result grant is withheld pending reconciliation
- **AND** no current version, prior password or generic watch link substitutes for that evidence

### Requirement: Each request checks a live grant

SendRec SHALL check the matching grant with MPD API and enforce its own scope and access rules before each revocable response. It SHALL serve the authorised bytes without exposing a reusable storage URL. An unavailable decision SHALL fail closed. Previously delivered bytes and transfers already authorised are outside this guarantee.

#### Scenario: A viewer loses access

- **WHEN** MPD API commits retraction, supersession, session revocation, login disablement or loss of the applicable delegate permission
- **THEN** the next request under the ended authority fails, including GET, HEAD, a new range, poster, captions, embed or renewal
- **AND** the refusal contains no media, code, alternate link or redirect

#### Scenario: A grant is revoked and later access is approved

- **WHEN** a grant is revoked or SendRec unpublishes the recording and the same version is later approved again
- **THEN** old tokens, watch credentials and replayed issuance requests cannot revive the ended grant
- **AND** an authorised new grant can play

#### Scenario: A dependency is unavailable

- **WHEN** a grant check times out, its scope cannot be verified or the asset lookup fails
- **THEN** SendRec provides no bytes, storage location or fallback to a recording-wide watch token
- **AND** a transient service failure remains distinguishable from a denied request without disclosing private details

### Requirement: Each share has its own authority

SendRec SHALL isolate grants for different releases, viewers and authorised shares of the same recording. A revocation SHALL affect only grants derived from the ended authority. Global deletion, unpublication and existing link restrictions SHALL continue to apply across patient access.

#### Scenario: One release ends and another remains live

- **WHEN** releases A and B select the same approved recording and A is retracted
- **THEN** A's credentials stop working even if B remains active
- **AND** B and an independently authorised send continue under their own credentials while their checks pass
- **AND** a new app read may select B only after MPD API authorises it

#### Scenario: A correction keeps or drops the video

- **WHEN** a correction retains the verified original selection
- **THEN** its new grant is bound to the same approved version and the predecessor grant stays closed
- **AND** a correction that drops the video issues no successor grant for it

#### Scenario: Other channels have separate rules

- **WHEN** a staff preview, password-protected share or admitted legacy import is requested
- **THEN** it must satisfy its own session, password, email, expiry and version rules as applicable
- **AND** no result grant implies staff access, legacy admission, share download permission or access to another viewer's grant

#### Scenario: One old credential served two purposes

- **WHEN** a result and a separate authorised send used the same watch credential
- **THEN** cutover requires a verified independent credential for the surviving send and retirement of the shared credential
- **AND** an unclassified link blocks cutover for that recording

### Requirement: Clients cannot switch authority as a fallback

The result integration SHALL use the same approved binding for list, detail, app renewal, playback reporting, poster batches, patient text, watch links and delivery handoffs. A changed or missing binding SHALL NOT disclose a stale credential or silently select another version.

#### Scenario: Access changes during an asynchronous read

- **WHEN** a provider response arrives after the binding, viewer access or active record changes
- **THEN** the caller discards the stale response, including cached poster and playback state
- **AND** no stale play report credits another version

#### Scenario: The player cannot obtain a stream

- **WHEN** the approved stream is unavailable but the same grant and version are still valid
- **THEN** a watch fallback requires its own successful check against that grant and an allowed origin
- **AND** the client cannot use a generic stored link, an independent share or a delegate passcode as a substitute

#### Scenario: An older client requests a migrated result

- **WHEN** a result request omits the binding or presents a revoked grant or stale version
- **THEN** the integration issues no playback URL, poster, transcript, code or fallback link through either contract
