## Why

Patients can still open certain legacy Vimeo recordings with an unlisted link and no code. Moving those reports to a password-required SendRec link would cut off access for those patients.

## What Changes

- Store the patient access mode on a managed recording. Default to password-required.
- Let the operator publish a verified unlisted Vimeo import for its exact owner, tenant and media version.
- Invalidate links when the operator revokes access, protection tightens, or media changes.
- Keep passwordless imports out of video list and search responses. Use the current patient page, expiry, and signed media URLs.

## Capabilities

### New Capabilities

- `legacy-managed-sharing`: version-bound link-only sharing for verified unlisted Vimeo imports.

### Modified Capabilities

None.

## Impact

SendRec's managed publication, metadata and public access handlers, the recording schema, and deployment configuration for operator credentials. Sami approved this scope for SNDR-1 on 30 November 2026 at 05:23 UTC with "Option 1 and a". HQ approved applying this OpenSpec change after strict validation.
