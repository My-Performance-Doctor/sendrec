## ADDED Requirements

### Requirement: Managed media responses prohibit storage

SendRec SHALL ensure that final responses carrying MPD-managed recording bytes include `Cache-Control: private, no-store` for both full and partial reads. This applies to existing and new video, captions, posters and authorised downloads. Application responses carrying protected content, links or redirects SHALL also prohibit storage.

#### Scenario: Full read and seek

- **WHEN** an authorised player loads a synthetic recording and seeks into an unbuffered section
- **THEN** the final full GET returns 200 and a valid single-range GET returns 206
- **AND** each has both cache directives, the correct media type and the exact requested bytes
- **AND** the 206 identifies the correct range, total size and partial length

#### Scenario: Redirect and storage have separate policies

- **WHEN** the existing stable route accepts GET or HEAD
- **THEN** its empty 302 retains `no-store` and `Referrer-Policy: no-referrer`
- **AND** the signed GET target independently satisfies the full and partial response policy

#### Scenario: Auxiliary content

- **WHEN** an authorised caller requests playback captions, a batch or detail poster, a watch thumbnail, oEmbed, preview, watch JSON, embed, a playlist or a renewal
- **THEN** each managed object returned or referenced has the same delivery policy
- **AND** the enclosing response containing protected data has at least `no-store`

### Requirement: Management follows the protected object

SendRec SHALL enforce the policy from verified, persisted recording membership independent of login flags, request duration and player type. Any direct managed download signature SHALL request `private, no-store` and SHALL expire within the shorter of the requested lifetime and five minutes. A failed policy lookup or protected signature SHALL NOT fall back to ordinary signing.

#### Scenario: Short requests and mixed lists

- **WHEN** a managed request already asks for at most five minutes or a playlist mixes managed and unmanaged items
- **THEN** each managed item keeps the policy and satisfies its own access checks
- **AND** unmanaged items retain their existing policy and expiry
- **AND** known rows need no extra lookup per object

#### Scenario: Staff and shared downloads

- **WHEN** authorised staff download a managed recording
- **THEN** its signature retains the sanitised attachment disposition and requests the cache override
- **AND** a share-link download remains denied without issuing a URL

#### Scenario: A decision or signature fails

- **WHEN** the service cannot establish scope or sign protected media
- **THEN** it withholds the affected media and issues no fallback URL
- **AND** a failed service playback request returns no partial set or token

### Requirement: Direct storage supports private range reads

For direct delivery SendRec SHALL require standard cache metadata on new managed objects and SHALL verify final response headers on each supported delivery path. Existing objects without verified coverage SHALL use a controlled path that enforces the policy or remain outside rollout.

#### Scenario: Initial upload, renewal and derivative

- **WHEN** a managed recording, replacement, thumbnail, caption or import is written for direct delivery
- **THEN** the write sets the required cache metadata and preserves applicable write-once conditions
- **AND** a client upload receives all required signed headers on initial issue and renewal

#### Scenario: Only the full read is protected

- **WHEN** the signed query and the 200 pass but a 206 lacks either directive or includes a conflicting cache policy
- **THEN** that direct path fails acceptance, including for an object written before the change

### Requirement: Media credentials stay private

SendRec SHALL keep bearer paths, signed URLs, object keys, codes, request bodies and media out of delivery logs and verification evidence. It SHALL preserve existing route limits and access checks.

#### Scenario: Success or refusal

- **WHEN** delivery succeeds, access is refused, a limit is reached or a dependency fails
- **THEN** the response discloses no unrelated asset and diagnostic output contains no credential or content
- **AND** a denied request returns no object location or media bytes
