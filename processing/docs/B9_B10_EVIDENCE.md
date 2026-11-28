# B9 and B10: what was done, what was proved, what was found

Branch `b9b10/work`, created from `feat/media-worker` at `8e95d67`. Environment: Go 1.22.2, PostgreSQL 16 built from the branch's migrations, Redis 7.0, one CPU core, no Docker.

## B9: moderation
**Finding, fixed:** `RestoreVideo` lifted a removal without looking at the hash blocklist. The blocklist trigger only fires when a hash is *written*, so a plain restore put a blocked file back online. Reproduced by the test on the original code
(restore returned nil and the video became OK), fixed with a guard in the SQL: a video whose hash is blocked cannot be restored until the hash is unblocked (an audited action); the API answers `409 bad_state`.

**Gap closed:** the moderation repository (`Apply`, `RestoreVideo`, `BlockHash`, `UnblockHash`, `ExpireSuspensions`) had no test against a real PostgreSQL. `internal/handler/moderation_integration_test.go` (5 tests, 12 cases) now checks, for every action: the state change, exactly one recorded decision,
one owner notice, the given report and its siblings resolved while a report about another target stays open, one audit entry, session revocation for suspend and ban, no effect for a warning; that a repeated decision is refused and leaves nothing behind; that an unknown target or action is refused;
that an audit failure rolls the whole decision back; that of 12 moderators acting at once on the same video exactly one succeeds; the hash block (removes existing videos, idempotent, later writes removed by the trigger and audited, restore refused, unblock then restore works);
suspension expiry (only expiring suspensions, only if still the latest decision, a later ban is never undone).
**Mutation check of the moderation SQL: 11 mutants, 10 caught, 1 equivalent** (a user status change without `deleted_at IS NULL` is implied by the allowed-status list, since a deleted account has status DELETED).
**Document:** `backend/docs/moderation-procedures.md` describes what each action does and lists, as **DECISIONS**, what the system does not do (retention and legal hold, external reporting, staff viewing of private material).

## B10: hardening and operations
| Item | Result |
|---|---|
| Load test | a Go tool (`cmd/loadtest`) and a fixed k6 script; run on 24,000 videos: **the repository's k6 script could never pass** (it called a route that does not exist); the app degrades gracefully (0 % failed at overload) but one shared core saturates at about 20 req/s and **search is the expensive path**; anonymous reads have no application rate limit; thresholds unvalidated. See `backend/docs/load-test.md` |
| Backup and restore | rehearsed; data, schema, triggers and constraints identical after restore. See `backend/docs/operations.md` |
| Migration rollback | all 13 migrations down to zero and up again, `dbcheck` clean |
| Rate-limit inventory | limits exist for registration, login, verification, resend, password reset, age gate (30 per IP and hour), comments, views, uploads, studio writes (60/min), admin writes (120/min), cancel (20/min) and retry (30/min); none for the anonymous read endpoints and the gateway |
| Pre-production checklist | `processing/docs/PRE_PRODUCTION_CHECKLIST.md`: 7 blockers, what is verified, what was **not reviewed** (authentication end to end, web security, dependency scanning, proxy/TLS, privacy obligations, admin UI) |

## Whole backend (`-race`)
337 PASS, 0 FAIL, 10 SKIP, two consecutive runs on the final tree, `go vet` and `gofmt` clean (the 10 skips are the S3-dependent tests; against the moto S3 emulator the smoke and playback end-to-end tests pass).

## Limits
- The security review is **not done**; only the parts listed in the checklist were verified.
- Load numbers come from one core shared by everything and say nothing about production capacity.
- No Docker, no real S3, no browser: those checks remain open.
