# Production preparation

Production has been live since 13 November 2026, running 2 tasks, with the MPD integration on since 16 November. Releases go through [the production release runbook](../agents/claude/production-release.md). The matching MPD integration first ran on staging, with protected playback, captions and staff sign-in recorded in [the verification evidence](../mpd/verification.md). HQ marked the staging browser gate, MPD-210, Done after Sami's real-camera and Safari pass on 30 October 2026. This operator report does not establish a complete Chrome/Safari/Firefox matrix. The [12 November readiness record](readiness-2026-11-12.md) records fresh synthetic browser and restored-application checks and the remaining gates.

The production template runs the number of application tasks named by the required `productionTaskCount` input, 1 to 4 (normally 2). Its configuration requires an explicit Sydney account, separate VPC and bucket, immutable ECR image and operational SNS topic. The existing staging backup retention stays at seven days. Window A waits for Josh's go and a production maintenance grant.

Operator decisions on the production account, network, alerts, hostname, image, sign-in order, recovery objectives and cost are in [operator-decisions.md](operator-decisions.md). They are decisions for production, not a deployment.

## Release

`SendRecPipeline` replaces this manual release once it is deployed: it builds each `main` commit inside AWS, deploys staging, and releases production nightly at 17:20 Sydney (`infrastructure/README.md`, "Deployment pipeline"). Until its first production release, the release below is the way to production. Images are built from `main` into ECR repositories that enforce immutable tags, tagged with the full source revision. The `MPD immutable candidate` workflow was removed on 23 November 2026, and the inherited upstream Docker Hub/Coolify release workflow only runs in the upstream repository.

The operator prepares a reviewed manifest with these fields:

```json
{
  "revision": "<full-source-commit>",
  "image": "<account>.dkr.ecr.ap-southeast-2.amazonaws.com/sendrec@sha256:<digest>",
  "infrastructureSha256": "<sha256-of-canonical-template-array>",
  "staging": {
    "stack": "<staging-stack-name>",
    "templatePath": "<reviewed-staging-template-path>",
    "cluster": "<staging-cluster-arn>",
    "service": "<staging-service-arn>",
    "applicationTaskDefinition": "<full-application-task-definition-arn>",
    "migrationTaskDefinition": "<full-migration-task-definition-arn>",
    "subnets": ["<private-subnet-id>"],
    "securityGroups": ["<service-security-group-id>"],
    "readinessUrl": "https://<staging-cloudfront-host>/api/ready",
    "desiredCount": 1
  },
  "production": {
    "stack": "<production-stack-name>",
    "templatePath": "<reviewed-production-template-path>",
    "cluster": "<production-cluster-arn>",
    "service": "<production-service-arn>",
    "applicationTaskDefinition": "<full-application-task-definition-arn>",
    "migrationTaskDefinition": "<full-migration-task-definition-arn>",
    "subnets": ["<private-subnet-id>"],
    "securityGroups": ["<service-security-group-id>"],
    "readinessUrl": "https://<production-cloudfront-host>/api/ready",
    "desiredCount": 2,
    "image": "<production-account>.dkr.ecr.ap-southeast-2.amazonaws.com/sendrec@sha256:<digest>"
  }
}
```

A manifest contains references, never credentials. Record the reviewed template hash and cost estimate in the activation PR. Hash the JSON array `[stagingTemplate, productionTemplate]` with sorted keys and compact separators. The promotion script checks that digest and compares the target live CloudFormation template with its reviewed file before migration. Production runs in its own account and pulls from its own `sendrec` repository. Copy the image there with the full source revision as its tag, and name the copy in the production section's `image`. The copy must carry the same digest as the top-level `image`, the release staging verified; the script refuses any other digest and checks the revision tag in the production repository. Use a copy that keeps the digest, such as ECR cross-account replication into the existing immutable repository or `crane copy`, because replication creates a missing destination repository with mutable tags, which the script refuses; a `docker pull` and `docker push` can rewrite the build's image index and change the digest. Staging always runs the top-level `image`. Production always names its own copy, because its task definitions pull from its own account.

The promotion workflow runs only from main. It checks that the source revision is an ancestor of its workflow revision and that the immutable image tag binds that revision to the requested digest. Configure the staging build/release roles and production release role through GitHub environment variables. Give the release roles only the relevant ECS, ECR read, CloudFormation GetTemplate and PassRole permissions. The staging build role also needs ECR read access to `sendrec-base`, because the `Dockerfile` pulls its runtime base from there. Their trust policies must match this repository and the corresponding GitHub environment.

Before dispatch, configure the production environment with named reviewers and prevent self-review. The workflow checks that protection exists, deploys staging, stores its digest-bound readiness result, then waits at the production environment approval. On 12 November the repository environment was configured and read back: `sami-abdul` or `Sunnndayyy`, no wait timer, no self-review, and deployments from `main` only. The release workflow roles and variables remain unconfigured. These settings do not authorize a production deployment.

`infrastructure/promote-release.py` checks registered task images and migration modes before starting exactly one migration task. The migration definition gets database secrets only. Application tasks use `MIGRATIONS_MODE=skip`. For staging, after a successful migration, ECS deploys the candidate and the script checks the selected task definition, task count and dependency readiness. Production runs migration-first instead: a change set holding only the new migration task definition, then `aws ecs run-task` on it (exit 0), then the full template, then this script, whose migration rerun is a no-op. A failed candidate restores the application definition that was live when the script started, and its count, checks the rollback, and retains the forward migration, recordings and events. In production that definition is already the new one, so rolling back the release means redeploying the previous template. A failed migration leaves the service untouched. The release workflow concurrency group prevents overlapping promotions through this workflow; operators must not start a competing release manually.

Infrastructure provisioning remains a separate reviewed operation. Synthesize production with `targetEnvironment=production` plus `productionAccount`, `productionVpcId`, `productionCloudFrontPrefixListId`, `productionBucket`, `productionImage`, `productionAlertTopicArn`, `productionDomainCertificateArn`, the `us-east-1` certificate for `results.mpd.health`, and `productionTaskCount`, the number of tasks the service runs (1 to 4, normally 2; a missing value or 0 fails synthesis so a deploy can never reset the service). `productionDatabaseSize` is `micro` or `small` and defaults to `small`; staging stays on micro. To rehearse the controlled migration path on staging, pass the same digest as `releaseImage`. The task-definition outputs supply the manifest references. Deploy production only inside an approved ProductionMaintenance grant, following the release runbook.

## Integration configuration

`MPD_IDENTITY_ENABLED`, `MPD_SERVICE_ENABLED` and `MPD_EVENTS_ENABLED` default to false in both environments. The stack injects no integration credentials while disabled. A separate activation supplies `activateMpdIntegration=true`, an existing target-account `mpdIntegrationSecretArn`, and these non-secret contexts:

- `MPD_COGNITO_ISSUER`, `MPD_COGNITO_CLIENT_ID`, `MPD_ACCESS_URL`.
- `MPD_WORKSPACE_ID`, `MPD_TENANT_ID`.
- `MPD_ALLOWED_CLIENT_IDS` and `MPD_ALLOWED_ORIGINS`, exact comma-separated allowlists.
- `MPD_EVENT_RECEIVER_URL` and `MPD_EVENT_KEY_ID`.
- `mpdProcessingProgress`, `true` or `false`, required whenever the integration is active: pass the value the live task definition carries in `MPD_PROCESSING_PROGRESS_ENABLED` unless the release switches it.
- `mpdLegacyPublication` is optional and defaults to false. Enable it only after that environment runs an mpd-api that accepts the SNDR-1 `accessMode` field and the approved operator secret is provisioned.
- `mpdWatchShare`, `true` or `false`, required whenever the integration is active: pass the value the live task definition carries in `MPD_WATCH_SHARE_ENABLED`, or `false` if it has none.

The referenced Secrets Manager JSON object supplies `MPD_COGNITO_CLIENT_SECRET`, `MPD_SESSION_ENCRYPTION_KEY`, `MPD_SERVICE_TOKEN_HASHES` and `MPD_EVENT_SIGNING_KEY`. Create or rotate those through the approved secret workflow. Do not pass values as CDK contexts. The service-token field contains SHA256 verifiers, not plaintext tokens. Keep production and staging client, workspace, token and signing-key references separate. Provision the approved managed workspace before enabling login. The application identity runbook covers the identity binding and explicit account links.

Ordinary managed publication always requires a password. CDK still sets `MPD_REQUIRE_PASSWORD=true` for older application images. The explicit legacy exception uses `MPD_LEGACY_PUBLICATION_TOKEN_HASHES`, a separate SHA-256 verifier list in the integration secret. Only the fenced operator path can admit an exact version of a proved unlisted import. Revoke active legacy grants before rolling back to an image that predates this access policy. `MPD_PROCESSING_PROGRESS_ENABLED` (the deploy setting `mpdProcessingProgress`) stays `false` in an environment until the mpd-api that environment calls runs `add-video-processing-progress` (mpd-api #559), because an earlier mpd-api refuses the `processing` field on the metadata response and stops processing reports. Staging talks only to staging mpd-api and production only to production mpd-api, so turn it on in staging once #559 is on staging, and in production once #559 is live in production; record each switch in `infrastructure/DEPLOYMENT.md` (MPD-498). `MPD_WATCH_SHARE_ENABLED` (the deploy setting `mpdWatchShare`) follows the same rule: it stays `false` in an environment until that environment's mpd-api accepts `video.playback_progress` and `watchedShare` on `video.playback_completed` (MPD-460), because an earlier mpd-api rejects both. Controlled release tasks set `MPD_MANAGED_MODE=true`, `OPTIONAL_WORKERS_ENABLED=false`, `LEGACY_WEBHOOKS_ENABLED=false` and `AI_ENABLED=false`. Registrations and API documentation stay disabled.

## Workers and monitoring

| Work | Control |
|---|---|
| Transcription | Atomic `SKIP LOCKED` claims, generation increment on recovery and current-media/generation publication checks |
| Transcode/normalize | Unique object keys, file-key compare-and-set and retired-object transaction fence |
| Stuck processing | Atomic status update; reserved media version rejects late edit results |
| Cleanup and thumbnails | Per-key row locks for retired objects, idempotent tombstone purge and thumbnail row leases with media checks |
| MPD outbox | Durable row claims, lease token and retry state |
| AI summary/document | Disabled by `AI_ENABLED=false` |
| Digest/onboarding/retention email | Disabled by `OPTIONAL_WORKERS_ENABLED=false` |
| Legacy user webhooks | Disabled by `LEGACY_WEBHOOKS_ENABLED=false` |

Verify these controls with synthetic overlapping workers before scaling to two tasks. Optional workers remain disabled until their send recovery and deduplication can be demonstrated. Managed source retention is indefinite. The application guard rejects stale retention settings; S3 has no expiry lifecycle.

`/api/ready` checks the database, storage and worker monitoring with a three-second deadline. It returns only check names and booleans. The monitor emits numeric aggregates each minute: failed transcript records updated within the last 15 minutes, abandoned uploads older than an hour, processing work older than 32 minutes plus twice its recording's length, with that extra capped at 110 minutes, transcription work older than 32 minutes, the oldest retained pending event, and dead or blocked events. `UploadFailures` counts abandoned upload records rather than individual HTTP rejections. Backlog and failure counts trigger alarms without removing healthy API targets from the load balancer. Readiness fails when the monitoring query fails or its last successful sample becomes stale. An idle queue cannot prove a processing loop is alive, so this does not replace worker supervision or recovery tests.

Production alarms cover unhealthy targets, target 5xx, database CPU, free storage below 4 GiB, freeable memory below 64 MiB on micro or 128 MiB on small, abandoned uploads, failed transcripts, old processing, outbox age/dead events and RDS recovery lag. A five-minute probe checks 35-day retention, `LatestRestorableTime` and the ECS service desired count. Application alarms stay quiet while the desired count is zero. When tasks are desired, missing application probes breach; idle target 5xx data does not. Database and backup alarms remain active independently. Unknown service activity is treated as active, and missing backup-probe data triggers its alarm. Every alarm notifies the explicitly supplied SNS topic when it fires and again when it clears. Expect one OK notice from each alarm when it is first created, as it leaves its initial no-data state. On 2026-10-26 a staging drill delivered both through SNS to a test subscriber; email receipt has not been exercised. The activation check must inject a synthetic fault, verify actual receipt and then verify recovery at the production destination.

## Recovery evidence

Run the local rehearsal from the repository root:

```bash
python3 infrastructure/restore-drill.py --output /tmp/sendrec-local-restore-evidence.json
```

It creates its own PostgreSQL 18 container with no network or published ports, applies the migrations, and restores a synthetic database dump and two local media versions into separate destinations. It decodes both videos, checks caption cues, verifies password acceptance and rejection, restores the staff identity binding, and claims a retained pending event. It removes only the disposable container and temporary files it created. It does not contact AWS or send an event.

The 2026-10-08 local rehearsal passed. It measured 0.191 seconds from snapshot start to recovery start and 1.013 seconds to restore and validate. Those numbers do not establish production RPO or RTO. The proposed RPO of 15 minutes and RTO of four hours still require operator review and an isolated AWS drill restoring an RDS point in time plus matching S3 object versions. Verify actual protected playback, transcript retrieval, fresh identity authorization and event delivery to a controlled sink after that restore. Record source revisions, digests and measurements without credentials, signed URLs, captions or patient data.

## Local integration evidence

The 2026-10-08 cross-service drill passed in 67.45 seconds. It exercised the real Go producer's SQL events and HMAC delivery through the mpd-api FastAPI webhook into its PostgreSQL inbox. The real Go HTTP adapter supplied metadata, captions, password changes and publication to the consumer's report workflow. The claim route used a supplied synthetic staff principal, so this check does not establish browser login or Cognito authorization.

The receiver intentionally lost the response after its first durable commit. Seven delivery attempts across the recording lifecycle retained one report, one timeline item and one task intent. Staff preview produced no watched mark. Anonymous playback and its duplicate produced one watched result, a second transcript revision updated the existing report, and deletion removed URLs while preserving the clinical timeline. Media bytes and transcript enrichment were synthetic. No external task delivery occurred.

The readiness checks also passed 15 Python tests, six Java infrastructure tests and the bootstrap access positive/negative controls. The synthesized production template then contained zero application tasks, Multi-AZ RDS, 35-day backups and nine alarms; it now has eleven. These results verify local implementation. They do not close the deployment, browser or alert-receipt tasks in [the readiness checklist](../../openspec/changes/prepare-production-video-service/tasks.md).

## Browser checklist

This host has no camera and no supported Safari, so a person runs this on staging with a synthetic patient after signing in to Staff OS. Record each browser, its version and the operating system, with the actual result, in `infrastructure/DEPLOYMENT.md`. A check not run stays unchecked.

For each of Chrome, Firefox and Safari:

1. Record screen plus camera for about a minute, going full screen part way through. The saved video keeps one frame size, with the full-screen part letterboxed.
2. Record camera only.
3. Upload an MP4 and a WebM file.
4. Deny camera and microphone access when asked. The recorder explains what is missing and records nothing.
5. Turn the network off during an upload, then back on. The take is kept and the upload resumes or retries without a duplicate.
6. Open the patient link without the password, with a wrong one and with the right one. Only the right one plays. Do the same with the embed.
7. Play to the end, pausing for over five minutes part way. Playback resumes where it stopped.
8. Captions show and follow the speech. Retranscribe once and check the new captions.

## Unverified checks

| Check | Current evidence |
|---|---|
| Chrome screen/camera, camera-only, MP4/WebM, denied devices and interrupted network | Chromium 151 synthetic checks passed on 12 November. The full versioned real-device matrix remains incomplete |
| Safari equivalent recording and protected watch/embed checks | HQ reported Sami's successful seven-step real-camera/Safari pass on 30 October. This worker has no versioned per-case record |
| Firefox equivalent recording and protected watch/embed checks | Firefox 153 synthetic camera-only, interrupted MP4/WebM uploads, protected watch/embed, captions and 310-second pause/resume passed on 12 November. Screen capture, denied devices and real-device cases remain open |
| Signed direct upload, captions and retranscription | Synthetic staged checks ran on 26 October, recorded in [verification.md](../mpd/verification.md) |
| Fresh staff offboarding within 60 seconds | A dedicated synthetic account lost library access after 12.358 seconds on 12 November; preview and new exchange were denied while its protected patient link retained access. Service-token rotation remains open |
| Production alert receipt | Staging SNS drill passed on 2026-10-26: ALARM after 89 seconds, OK 104 seconds after clearing. Production topic, email address and receipt pending |
| AWS RDS/S3 restoration and measured recovery objectives | The 12 November isolated RDS/application check completed after 41m56s, including decoded media, captions, fresh identity and newly seeded retained-event retry. The app ran on the agent host through SSM, so the timing excludes ECS/ALB cutover. Cloned pending events were quarantined; redelivery of events acknowledged after the restore point was not exercised. An isolated versioned media copy recovered correctly. Original-password acceptance, pre-PITR pending-event survival and production recovery guarantees remain unverified; source staging storage is unversioned |
| Actual ECS candidate failure and rollback | Staging rehearsal on 2026-10-26: failed candidate rolled back, migration retained. Production reviewers were configured on 12 November; release roles and variables remain unconfigured |
| Two tasks | On 12 November separate targets passed simultaneous MP4/WebM work, automatic transcription and video-reset recovery, and thumbnail regeneration. Eligible-object cleanup passed during the interruption drill; concurrent cleanup by two tasks was not established. Retention guards and retained-media controls passed through task interruption with optional workers disabled. The dated record includes timings, transport timeouts and limits |
| Production account/VPC inputs, cost estimate and pilot approval | Database class, alert destination and recovery targets were approved on 26 October. Production alert resources and the Cognito client still need creation. Josh's go, a production grant and rollout approval remain required |
| Prior staging change closure | All fourteen staging tasks are checked. The original human merge closed that review; archive remains separate work |

Keep incomplete acceptance tasks open. The [current readiness record](readiness-2026-11-12.md) separates Window A's empty stack, the measured worker gate and patient activation. The worker gate passed with optional sending workers and legacy webhooks disabled. Enabling optional retention or sending remains unsupported without separate recovery and deduplication evidence. Standard production promotion always starts two tasks and waits for rollout approval while preserving the tested settings. No retained clinical resources or Vimeo content move as part of this change.
