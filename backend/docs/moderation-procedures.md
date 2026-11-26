# Moderation: what each action does, and what the system does not do

This describes the **system's behaviour**, verified by `internal/handler/moderation_integration_test.go` against a real PostgreSQL. It is not legal advice and it does not decide policy: reporting duties,
retention periods and the handling of illegal material (for example child sexual abuse material or non-consensual intimate imagery) depend on the jurisdiction and must be settled by the operator with counsel.
Places where a decision is needed are marked **DECISION**.

## Actions (one transaction each: state change, decision record, report closing, owner notice, audit entry)
| Action | Effect on the target | Also |
|---|---|---|
| `CONTENT_REMOVED` on a video | `moderation_status = REMOVED`; the video disappears from every listing and detail page; the gateway stops serving its segments within the gate TTL (15 s) | owner is notified; the given report and every other open report about the same target become RESOLVED |
| `VIDEO_RESTRICTED` | `RESTRICTED` (only from OK): visible to the owner only | same |
| `CONTENT_REMOVED` / `COMMENT_REMOVED` on a comment | comment `DELETED` with `deleted_at` | same |
| `USER_SUSPENDED` (optionally with an expiry), `USER_BANNED` | account status changes; **all sessions are revoked at once**; their videos stop being watchable | same; an expiring suspension is lifted by the periodic sweep only if it is still the latest decision: a ban after a suspension is never undone |
| `WARNING` | nothing changes | owner is notified |
A repeated decision is refused (`ErrBadState`) and writes nothing; an unknown target is refused; if the audit entry cannot be written the whole decision is rolled back; of several moderators acting on the same video at once exactly one succeeds.

## Restore, and the blocklist
- `RestoreVideo` lifts a removal or restriction. **It is refused (`409 bad_state`) while the video's content hash is on the blocklist**, because the database trigger only fires when a hash is *written*; before this guard a plain restore put
  a blocked file back online. To restore such a video a moderator must first **unblock the hash** (a separate, audited action), then restore.
- Blocking a hash removes every existing video with that hash at once and returns how many; any later upload or hash write with that hash is removed by the database itself and audited as `moderation.hash_match`.
  The worker also re-checks the blocklist at finalize, so a hash added while a video is being processed is still caught.

## What the system does NOT do (decisions for the operator)
1. **No evidence preservation or legal hold.** A removal changes status only; nothing is deleted, and nothing is protected from deletion either. Stored originals and renditions of a removed video stay in object storage until
   someone deletes them; the janitor only cleans outputs of *failed* processing and of aborted or deleted uploads. **DECISION:** retention period for removed material, who may delete it, and whether a legal-hold flag (blocking all deletion) is required.
2. **No automatic escalation or external reporting.** Reports are queued for staff; nothing is sent to an authority, hotline or hash-sharing service. **DECISION:** who is notified, when, and by whom.
3. **No pre-publication review** (decision D1): owners publish a READY video themselves; review is after the fact, through reports.
4. **Staff cannot open another user's private or restricted video in the player.** Moderators act on reports, hashes and statuses; a reviewer who must *watch* the reported material needs a separate, audited mechanism. **DECISION.**
5. **A token issued before a video turned private or restricted keeps streaming until it expires (6 h)**; removal, owner suspension, ban and deletion stop playback within the gate TTL (see `docs/playback.md`).
6. No in-app admin screen is covered here; the actions above are API operations (see the OpenAPI file).

## Suggested handling order for a serious report (to be confirmed by the operator)
1. Record the decision with a clear reason (it is audited and shown to the owner). 2. For illegal material, **block the hash** rather than only removing the video, so re-uploads are stopped. 3. Suspend or ban the account if warranted
(this revokes sessions). 4. Preserve evidence per the retention **DECISION** above before any deletion. 5. If the decision was wrong: unblock the hash (if any), then restore.
