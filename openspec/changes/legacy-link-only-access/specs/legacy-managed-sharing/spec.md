## ADDED Requirements

### Requirement: Admit a verified legacy link
SendRec SHALL default managed recordings to password-required. Only the fenced operator publication path SHALL select legacy link-only mode from explicit unlisted Vimeo evidence bound to an exact import, owner, tenant and media version.

#### Scenario: Approved unlisted import
- **WHEN** the operator supplies its credential and the exact binding for a ready, passwordless managed import proved unlisted
- **THEN** the persisted mode and the metadata response confirm link-only access for that version

#### Scenario: Admission fails
- **WHEN** explicit mode, operator authorization, approved privacy, ownership, tenant, provenance or exact current version fails to match
- **THEN** the request cannot grant link-only access

### Requirement: Renew only current recipient access
SendRec SHALL issue short-lived media URLs to holders of an active link-only token while the grant is current. It SHALL retain the protected-link checks and hide passwordless import titles and links from video list, search and logs.

#### Scenario: Valid link-only renewal
- **WHEN** an unauthenticated caller renews the token for its ready and published admitted recording
- **THEN** the response signs the current media with the existing lifetime and records no view

#### Scenario: Denied renewal
- **WHEN** the token is unrelated, the tenant or version binding mismatches, or the recording is unpublished, revoked, expired or deleted
- **THEN** SendRec denies renewal and issues no media URL

### Requirement: Invalidate revoked legacy links
SendRec SHALL invalidate the bearer token when revoking or tightening legacy access. A media version change SHALL retire the grant and its token.

#### Scenario: Retry or republish after revoke
- **WHEN** an operator retries a revoke or publishes again with a fresh work operation
- **THEN** the retry does not repeat its effect and the old link stays invalid
