---
include:
  - "internal/video/*.go"
  - "internal/storage/*.go"
  - ".github/workflows/ci.yml"
  - "Dockerfile*"
---

Follow a recording from upload through conversion, retry and playback.
Report concrete regressions with the affected path and a way to reproduce them
using generated media. Keep credentials, signed URLs and recording data out of findings.

- A compatible MP4 can bypass conversion. For converted MP4 and WebM, check
  cadence, channel count, sync and the saved noise reduction choice on retry.
  An FFmpeg flag can be present but applied to the wrong input or output.
- Encoding shares resources with HTTP requests. Check worker slots, thread
  limits, cancellation, lease loss and cleanup before accepting speedups.
- A late job must never replace a newer version or reopen deleted media.
  Stable playback must check scope, version and publication on every request.
  An object link that has already been issued can remain valid until it expires.
- A skipped test must not count as evidence of a successful conversion.
  Check that the deployment result still depends on all required jobs.
