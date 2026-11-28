# Pre-production checklist (honest status, not a go-live approval)

Written 2026-11-27 against `feat/media-worker` plus the branches of this work. **The system is not ready for production**; blockers are listed first. "Verified" means run in the sandbox described in the evidence documents; the sandbox has one CPU core, no Docker and an S3 emulator, not real S3.

## Blockers
| # | Item | Why it blocks | Where |
|---|---|---|---|
| 1 | No retention / legal-hold / external-reporting policy for removed material | removal changes status only; nothing preserves or deletes evidence; no reporting duties are implemented | `backend/docs/moderation-procedures.md` (decisions listed) |
| 2 | No production scanner engine | only a fail-closed hook exists; verified with ClamAV and a test signature, not with real signature updates or a hash-matching service | `processing/docs/B6_REMAINING_STATUS.md` |
| 3 | Load thresholds never validated on real hardware; search is the expensive path and anonymous reads have no application rate limit | capacity unknown | `backend/docs/load-test.md` |
| 4 | Docker image, compose service, container sandbox (read-only root, dropped capabilities) never run | the worker runs untrusted media | no Docker in the sandbox |
| 5 | Backups at scale, point-in-time recovery, object-storage backup and secret rotation not rehearsed | recovery is unproven | `backend/docs/operations.md` |
| 6 | A token issued before a video turned private or restricted keeps playing up to 6 h; staff cannot watch reported private videos | token model decision (D4) | `processing/docs/B7_AUTHORIZATION_EVIDENCE.md` |
| 7 | Real S3/MinIO behaviour (3 storage tests fail only against the emulator; credential and expiry enforcement unverified) | uploads depend on it | `processing/docs/B6_REMAINING_STATUS.md` |

## Verified (with evidence)
| Area | Evidence |
|---|---|
| Job queue lifecycle: claim, lease, retry, cancel, recovery | worker tests incl. concurrency; mutation checks |
| Input inspection and policy, truncated and hostile files, subprocess confinement | `HARDENING_1_EVIDENCE.md`; 17/17 mutants |
| Gaps in the worker's own tests | `MUTATION_GAPS_EVIDENCE.md`: 49 mutants probed, 14 real gaps closed |
| Who may watch / keep streaming (2700 checks on PostgreSQL); a gateway hole for suspended or deleted owners fixed | `B7_AUTHORIZATION_EVIDENCE.md` |
| Moderation actions change exactly what they should, atomically, once; concurrent moderators; hash block; a restore can no longer undo a hash block | `internal/handler/moderation_integration_test.go`; `B9_B10_EVIDENCE.md` |
| Backup and restore, full migration rollback and re-apply | `backend/docs/operations.md` |
| End to end: real worker process, PostgreSQL, S3 API (emulator), ffmpeg, signed playback | `TestWorkerSmoke`, `TestPlaybackEndToEnd` against moto |

## Not reviewed (no claim is made)
Authentication and session handling end to end (CSRF, fixation, reset and verification flows, password policy), the age gate on the video route with the real router, XSS and content-security of the web app, dependency vulnerability scanning (no access to the vulnerability database from the sandbox),
TLS and proxy configuration, CORS in production, logging of personal data, GDPR-type obligations (export, deletion), accessibility and the web player in real browsers, the admin UI (does not exist).

## Needs an owner decision
Retention and legal hold; who is notified of serious reports and how; recovery objectives; token model for private videos (D4); whether staff may watch reported private videos; ladder above 1080p (the database refuses sources above 1080p); the maximum duration (60 minutes today).
