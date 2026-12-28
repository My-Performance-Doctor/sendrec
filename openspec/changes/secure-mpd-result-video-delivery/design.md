## Context

The caller owns identity, release approval, membership and any delegation. SendRec owns publication, access gates and the objects. Both must agree before a new request can read media. A link that has already delivered bytes cannot recall them.

## Goals / Non-Goals

Protect managed data from storage in shared caches. Allow a seek only if it is still authorised. Keep separate authority for each release and viewer. Leave encoding, watch thresholds, ordinary sharing and retention outside this change.

## Decisions

1. The managed storage wrapper checks membership regardless of requested lifetime. Known objects use the existing row context. Managed downloads request private, no-store including attachments. Persist the cache metadata at upload as well. A signature override alone does not demonstrate storage behaviour for partial responses.
2. Keep the existing service contract separate. Give the new reader an opaque approval reference and generation, a media version, an asset identity and expiry. Resolve the asset from trusted storage and recording metadata. A fresh generation is required after the recording or its permission changes.
3. Authenticate service calls in each direction with separate credentials. The authority has a fixed HTTPS destination. No redirects, bearer logging or cached approvals. On a refusal or an outage send no bytes. Do not hold a database connection while waiting for another service.
4. Require both the current permission and the same publication and asset generation. Use a conditional object read to tie the selected object to the response. Check GET, HEAD and single ranges. Keep direct storage credentials private. Return private, no-store and no-referrer even on errors.
5. Migrate only records with evidence for the approved media and disposition of all existing shares. Retire affected old credentials, keep independent credentials separately authorised and wait out already issued storage links. A rollback stops new access and must preserve prior denials.

## Risks / Trade-offs

A live decision adds a bounded service call on each new request. The reader carries media bytes. Validate application timeouts, latency, load and cost with synthetic recordings before rollout. A pre-authorised transfer may finish. Device buffers and deliberate copies are outside the guarantee.

## Migration Plan

Deploy the schema and compatible services first. Keep issuance disabled until the caller, service authority and storage delivery are verified. Exercise active, changed and ended permissions, blocked historical bindings, alternate independent access, expiry and outages. Check every final full and partial response through the deployed path. Do not restore the pilot contract to a migrated recording during rollback.
