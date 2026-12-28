## 1. Managed storage

- [x] 1.1 Apply managed signing and response headers to all playback, preview and download surfaces.
- [x] 1.2 Carry cache metadata on uploads, replacements and derived files while preserving write-once conditions.
- [x] 1.3 Check headers on full and partial delivery in synthetic storage tests.

## 2. Controlled delivery

- [x] 2.1 Add a separate result contract with a sealed asset identity, per-authority decision and migration controls.
- [x] 2.2 Recheck authority and local state on every request. Cover ranges, HEAD, expiry, unpublication, replacement, blocked old links, safe errors and separate permissions.
- [x] 2.3 Document the integration and run local regression tests.

## 3. Before rollout

- [ ] 3.1 Obtain owner review, audit old link dispositions and confirm the approved binding for each recording.
- [ ] 3.2 Verify synthetic new and existing objects through the deployed path, supported players, authorisation latency, logs, load and rollback with the service owners.
