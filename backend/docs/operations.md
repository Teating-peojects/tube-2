# Operations: backup, restore and rollback (rehearsed, with what is not)

## Rehearsed on 2026-11-27 (PostgreSQL 16, a database with 50 creators, 200 videos, the full schema)
1. **Backup and restore into a new database**: `pg_dump -Fc -d redxtube -f backup.dump`, `createdb redxtube_restore`, `pg_restore -d redxtube_restore --no-owner backup.dump`. Row counts of `users`, `videos`, `video_stats` (filled by a trigger),
   `categories` and `schema_migrations` were identical; the schema dumped from both databases was identical (only pg_dump's random `\restrict` token differed); the hash-blocklist trigger and the CHECK constraints
   survived and still refuse bad rows (an insert breaking `videos_published_requirements` was rejected in the restored database).
2. **Roll every migration back and forward**: `db/scripts/migrate.sh down 13` reverted all 13 migrations without an error and left **0 tables and 0 enum types**; `migrate.sh up` re-applied them; `db/tools/dbcheck.py` reported
   13 migrations, 39 tables, 30 enums, 29 functions, 83 indexes, no structural problems.
Notes: roles are cluster-level. Restoring into a **new cluster** needs the roles (`db/bootstrap/roles.sql`: `redxtube_app`, `redxtube_worker`, `redxtube_migrator`, ...) to exist first, because `--no-owner` leaves ownership and grants to them.
**Rolling a migration back drops its data.** After a bad release the safe path is to restore a backup taken before the migration, not to run `down`.

## Not rehearsed (each needs a decision or a real environment)
- Restore time and dump size at production volume (the rehearsal database is tiny).
- Point-in-time recovery: WAL archiving, a base-backup schedule, retention, offsite and encrypted copies. **DECISION:** the recovery point objective (how much data may be lost) and time objective.
- Object storage: versioning, lifecycle rules, cross-region copy, and restoring the originals and renditions that the database rows point at. A database restore without its objects leaves videos that cannot play.
- Redis: only rate-limit counters and pub/sub live there (sessions are in PostgreSQL), so losing it resets limits and drops live notifications; nothing needs backing up.
- Secret rotation: `AUTH_SECRET` (derives the session, age and playback keys), the playback key, storage and database passwords. Rotating `AUTH_SECRET` invalidates sessions and issued stream URLs; the procedure is not written or tested.
- Failover of PostgreSQL or Redis, and the behaviour of the API when Redis is down beyond what the tests cover (the rate limiters fail closed, see `docs/observability.md`).
