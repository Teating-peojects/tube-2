package handler_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/redxtube/api/internal/auth"
	"github.com/redxtube/api/internal/repository"
)

// B9: the moderation repository changes state, records the decision, closes reports, tells the owner and audits it,
// all in one transaction. Until now none of that ran against a real PostgreSQL (only service tests with fakes did).

const (
	modOwner    = 1
	modMod      = 2
	modReporter = 3
	modOther    = 4
)

type modEnv struct {
	*env
	repo *repository.Admin
}

func newMod(t *testing.T) *modEnv {
	t.Helper()
	e := setup(t)
	e.creator(modOwner, "Owner", "ACTIVE", false, 0)
	e.creator(modMod, "Moderator", "ACTIVE", false, 0)
	e.creator(modReporter, "Reporter", "ACTIVE", false, 0)
	e.creator(modOther, "Other", "ACTIVE", false, 0)
	e.exec(`UPDATE users SET role = 'MODERATOR' WHERE id = $1::uuid`, cid(modMod))
	return &modEnv{env: e, repo: repository.NewAdmin(e.app)}
}

func (m *modEnv) video(owner int, hash []byte) string {
	m.t.Helper()
	id := auth.NewUUIDv7()
	m.exec(`INSERT INTO videos (id, creator_id, title, video_type, status, visibility, moderation_status, comments_mode, category_id,
  duration_seconds, published_at, hls_master_key, content_sha256)
VALUES ($1::uuid, $2::uuid, 'v', 'LONG', 'PUBLISHED', 'PUBLIC', 'OK', 'ON', (SELECT id FROM categories WHERE slug = 'music'), 300,
  now() - interval '1 day', 'videos/'||$1::text||'/hls/master.m3u8', $3)`, id, cid(owner), hash)
	return id
}

func (m *modEnv) comment(videoID string, author int) string {
	m.t.Helper()
	id := auth.NewUUIDv7()
	m.exec(`INSERT INTO comments (id, video_id, video_creator_id, user_id, content) SELECT $1::uuid, $2::uuid, creator_id, $3::uuid, 'hello' FROM videos WHERE id = $2::uuid`,
		id, videoID, cid(author))
	return id
}

var reporterSeq = 100

// report files an open report; the database allows only one open report per reporter and target, so each call uses a new reporter.
func (m *modEnv) report(target, id string) string {
	m.t.Helper()
	reporterSeq++
	m.creator(reporterSeq, fmt.Sprintf("Reporter %d", reporterSeq), "ACTIVE", false, 0)
	col := map[string]string{"VIDEO": "target_video_id", "COMMENT": "target_comment_id", "USER": "target_user_id"}[target]
	var rid string
	if err := m.pool.QueryRow(context.Background(), fmt.Sprintf(`INSERT INTO reports (reporter_user_id, target_type, %s, reason) VALUES ($1::uuid, $2::report_target, $3::uuid, 'SPAM') RETURNING id::text`, col),
		cid(reporterSeq), target, id).Scan(&rid); err != nil {
		m.t.Fatal(err)
	}
	return rid
}

func (m *modEnv) count(sql string, args ...any) (n int) {
	m.t.Helper()
	if err := m.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		m.t.Fatal(err)
	}
	return n
}

func (m *modEnv) str(sql string, args ...any) (s string) {
	m.t.Helper()
	if err := m.pool.QueryRow(context.Background(), sql, args...).Scan(&s); err != nil {
		m.t.Fatal(err)
	}
	return s
}

func auditName(action string) string { return "moderation." + strings.ToLower(action) }

func audited(action, targetType, id string) repository.AuditEntry {
	mod, tt := cid(modMod), targetType
	return repository.AuditEntry{ActorID: &mod, Role: "MODERATOR", Action: action, TargetType: &tt, TargetID: &id}
}

func (m *modEnv) act(action, target, id string, report *string) error {
	return m.repo.Apply(context.Background(), repository.ActionInput{
		ModeratorID: cid(modMod), ReportID: report, TargetType: target, TargetID: id, Action: action, Reason: "because " + action,
		Audit: audited(auditName(action), target, id)})
}

func TestModerationActionsHaveExactlyTheirEffects(t *testing.T) {
	for _, c := range []struct {
		action, target string
		prep           func(m *modEnv) (id string, owner int)
		effect         func(m *modEnv, id string) bool // true when the state change happened
		sessions       bool                            // the target's sessions must be revoked
	}{
		{"CONTENT_REMOVED", "VIDEO", func(m *modEnv) (string, int) { return m.video(modOwner, nil), modOwner },
			func(m *modEnv, id string) bool {
				return m.str(`SELECT moderation_status::text FROM videos WHERE id = $1::uuid`, id) == "REMOVED"
			}, false},
		{"VIDEO_RESTRICTED", "VIDEO", func(m *modEnv) (string, int) { return m.video(modOwner, nil), modOwner },
			func(m *modEnv, id string) bool {
				return m.str(`SELECT moderation_status::text FROM videos WHERE id = $1::uuid`, id) == "RESTRICTED"
			}, false},
		{"COMMENT_REMOVED", "COMMENT", func(m *modEnv) (string, int) { return m.comment(m.video(modOwner, nil), modOther), modOther },
			func(m *modEnv, id string) bool {
				return m.str(`SELECT status::text FROM comments WHERE id = $1::uuid`, id) == "DELETED" && m.count(`SELECT count(*) FROM comments WHERE id = $1::uuid AND deleted_at IS NOT NULL`, id) == 1
			}, false},
		{"CONTENT_REMOVED", "COMMENT", func(m *modEnv) (string, int) { return m.comment(m.video(modOwner, nil), modOther), modOther },
			func(m *modEnv, id string) bool {
				return m.str(`SELECT status::text FROM comments WHERE id = $1::uuid`, id) == "DELETED"
			}, false},
		{"USER_SUSPENDED", "USER", func(m *modEnv) (string, int) { return cid(modOther), modOther },
			func(m *modEnv, id string) bool {
				return m.str(`SELECT status::text FROM users WHERE id = $1::uuid`, id) == "SUSPENDED"
			}, true},
		{"USER_BANNED", "USER", func(m *modEnv) (string, int) { return cid(modOther), modOther },
			func(m *modEnv, id string) bool {
				return m.str(`SELECT status::text FROM users WHERE id = $1::uuid`, id) == "BANNED"
			}, true},
		{"WARNING", "VIDEO", func(m *modEnv) (string, int) { return m.video(modOwner, nil), modOwner },
			func(m *modEnv, id string) bool { // a warning is a message: the video must be untouched
				return m.str(`SELECT moderation_status::text FROM videos WHERE id = $1::uuid`, id) != "OK"
			}, false},
	} {
		t.Run(c.action+"/"+c.target, func(t *testing.T) {
			m := newMod(t)
			id, owner := c.prep(m)
			bystander := m.video(modOwner, nil) // another target of the same kind: must be left alone
			if c.target == "COMMENT" {
				bystander = m.comment(m.video(modOwner, nil), modOther)
			} else if c.target == "USER" {
				bystander = cid(modReporter)
			}
			closed := m.report(c.target, id)
			sibling := m.report(c.target, id) // a second open report about the same target is settled by the same decision
			unrelated := m.report(c.target, bystander)
			m.exec(`INSERT INTO sessions (user_id, session_token_hash, expires_at) VALUES ($1::uuid, decode(md5(random()::text) || md5(random()::text), 'hex'), now() + interval '1 day')`, cid(owner))

			if err := m.act(c.action, c.target, id, &closed); err != nil {
				t.Fatal(err)
			}
			if got, want := c.effect(m, id), c.action != "WARNING"; got != want {
				t.Errorf("state change = %v, want %v", got, want)
			}
			if n := m.count(`SELECT count(*) FROM moderation_actions WHERE moderator_id = $1::uuid AND action = $2::moderation_action_type AND target_type = $3::report_target
  AND COALESCE(target_video_id, target_comment_id, target_user_id) = $4::uuid AND reason = $5`, cid(modMod), c.action, c.target, id, "because "+c.action); n != 1 {
				t.Errorf("%d recorded decisions, want 1", n)
			}
			if n := m.count(`SELECT count(*) FROM notifications WHERE user_id = $1::uuid AND type = 'MODERATION' AND payload->>'body' = $2 AND payload->>'title' <> ''`, cid(owner), "because "+c.action); n != 1 {
				t.Errorf("%d notices to the owner, want 1", n)
			}
			for name, rid := range map[string]string{"the given report": closed, "its sibling": sibling} {
				if st := m.str(`SELECT status::text FROM reports WHERE id = $1::uuid`, rid); st != "RESOLVED" {
					t.Errorf("%s is %s, want RESOLVED", name, st)
				}
				if by := m.str(`SELECT COALESCE(resolved_by::text, '') FROM reports WHERE id = $1::uuid`, rid); by != cid(modMod) {
					t.Errorf("%s was resolved by %q, want the moderator", name, by)
				}
			}
			if st := m.str(`SELECT status::text FROM reports WHERE id = $1::uuid`, unrelated); st != "PENDING" {
				t.Errorf("a report about another target changed to %s", st)
			}
			if n := m.count(`SELECT count(*) FROM audit_logs WHERE action = $1 AND actor_user_id = $2::uuid AND target_id = $3`, auditName(c.action), cid(modMod), id); n != 1 {
				t.Errorf("%d audit entries, want 1", n)
			}
			revoked := m.count(`SELECT count(*) FROM sessions WHERE user_id = $1::uuid AND revoked_at IS NOT NULL`, cid(owner))
			if c.sessions && revoked == 0 || !c.sessions && revoked != 0 {
				t.Errorf("sessions revoked = %d, wanted revocation = %v", revoked, c.sessions)
			}

			// the same decision again changes nothing and writes nothing (WARNING is a message, not a state)
			before := [3]int{m.count(`SELECT count(*) FROM moderation_actions`), m.count(`SELECT count(*) FROM notifications`), m.count(`SELECT count(*) FROM audit_logs`)}
			err := m.act(c.action, c.target, id, nil)
			if c.action == "WARNING" {
				if err != nil {
					t.Errorf("a second warning is allowed: %v", err)
				}
				return
			}
			if !errors.Is(err, repository.ErrBadState) {
				t.Errorf("repeating the decision: %v, want ErrBadState", err)
			}
			after := [3]int{m.count(`SELECT count(*) FROM moderation_actions`), m.count(`SELECT count(*) FROM notifications`), m.count(`SELECT count(*) FROM audit_logs`)}
			if before != after {
				t.Errorf("a refused decision left traces: %v -> %v", before, after)
			}
		})
	}
}

func TestModerationRefusalsLeaveNothingBehind(t *testing.T) {
	m := newMod(t)
	counts := func() [4]int {
		return [4]int{m.count(`SELECT count(*) FROM moderation_actions`), m.count(`SELECT count(*) FROM notifications`), m.count(`SELECT count(*) FROM audit_logs`),
			m.count(`SELECT count(*) FROM reports WHERE status = 'PENDING'`)}
	}
	v := m.video(modOwner, nil)
	r := m.report("VIDEO", v)
	before := counts()
	if err := m.act("CONTENT_REMOVED", "VIDEO", auth.NewUUIDv7(), nil); !errors.Is(err, repository.ErrTargetNotFound) {
		t.Errorf("unknown target: %v", err)
	}
	if err := m.act("NOT_AN_ACTION", "VIDEO", v, &r); !errors.Is(err, repository.ErrBadState) {
		t.Errorf("unknown action: %v", err)
	}
	if err := m.act("VIDEO_RESTRICTED", "COMMENT", m.comment(v, modOther), nil); err == nil {
		t.Error("a video action on a comment must be refused")
	}
	// the audit insert is part of the transaction: if it fails, the decision is undone completely
	bad := audited(auditName("CONTENT_REMOVED"), "VIDEO", v)
	bad.Meta = map[string]any{"password": "x"} // the audit table rejects secret-looking keys
	err := m.repo.Apply(context.Background(), repository.ActionInput{ModeratorID: cid(modMod), ReportID: &r, TargetType: "VIDEO", TargetID: v, Action: "CONTENT_REMOVED", Reason: "x", Audit: bad})
	if err == nil {
		t.Fatal("an audit failure must fail the decision")
	}
	if st := m.str(`SELECT moderation_status::text FROM videos WHERE id = $1::uuid`, v); st != "OK" {
		t.Errorf("the video is %s after a failed decision, want OK (atomicity)", st)
	}
	if after := counts(); after != before {
		t.Errorf("refused or failed decisions left traces: %v -> %v", before, after)
	}
}

func TestOnlyOneOfManyConcurrentModeratorsRemovesAVideo(t *testing.T) {
	m := newMod(t)
	v := m.video(modOwner, nil)
	const n = 12
	reports := make([]string, n)
	for i := range reports {
		reports[i] = m.report("VIDEO", v)
	}
	var wg sync.WaitGroup
	results := make(chan error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(r string) {
			defer wg.Done()
			<-start
			results <- m.act("CONTENT_REMOVED", "VIDEO", v, &r)
		}(reports[i])
	}
	close(start)
	wg.Wait()
	close(results)
	var ok, bad, other int
	for err := range results {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, repository.ErrBadState):
			bad++
		default:
			other++
			t.Errorf("unexpected error: %v", err)
		}
	}
	if ok != 1 || bad != n-1 {
		t.Fatalf("%d decisions succeeded, %d refused (want 1 and %d)", ok, bad, n-1)
	}
	if a, nn := m.count(`SELECT count(*) FROM moderation_actions WHERE target_video_id = $1::uuid`, v), m.count(`SELECT count(*) FROM notifications WHERE type = 'MODERATION'`); a != 1 || nn != 1 {
		t.Fatalf("%d recorded decisions and %d notices, want 1 and 1", a, nn)
	}
	if open := m.count(`SELECT count(*) FROM reports WHERE status IN ('PENDING','UNDER_REVIEW')`); open != 0 {
		t.Fatalf("%d reports stayed open although the video was removed", open)
	}
}

func TestHashBlocklistAndRestore(t *testing.T) {
	m := newMod(t)
	ctx := context.Background()
	hash := make([]byte, 32)
	copy(hash, "a file hash that is on the list!")
	other := make([]byte, 32)
	copy(other, "a different, harmless file hash.")
	a, b, clean := m.video(modOwner, hash), m.video(modOther, hash), m.video(modOwner, other)

	removed, err := m.repo.BlockHash(ctx, hash, "known illegal file", cid(modMod), audited("moderation.hash_blocked", "hash", "x"))
	if err != nil || removed != 2 {
		t.Fatalf("blocking removed %d videos (err %v), want 2", removed, err)
	}
	for _, id := range []string{a, b} {
		if st := m.str(`SELECT moderation_status::text FROM videos WHERE id = $1::uuid`, id); st != "REMOVED" {
			t.Errorf("video %s is %s after the block, want REMOVED", id, st)
		}
	}
	if st := m.str(`SELECT moderation_status::text FROM videos WHERE id = $1::uuid`, clean); st != "OK" {
		t.Errorf("a video with another hash changed to %s", st)
	}
	if again, err := m.repo.BlockHash(ctx, hash, "known illegal file", cid(modMod), audited("moderation.hash_blocked", "hash", "x")); err != nil || again != 0 {
		t.Errorf("blocking the same hash twice removed %d more videos (err %v)", again, err)
	}

	// a later upload with the same hash is removed by the database itself, whoever writes the hash
	late := m.video(modOwner, nil)
	m.exec(`UPDATE videos SET content_sha256 = $2 WHERE id = $1::uuid`, late, hash)
	if st := m.str(`SELECT moderation_status::text FROM videos WHERE id = $1::uuid`, late); st != "REMOVED" {
		t.Errorf("a late upload with a blocked hash is %s, want REMOVED", st)
	}
	if n := m.count(`SELECT count(*) FROM audit_logs WHERE action = 'moderation.hash_match' AND target_id = $1`, late); n != 1 {
		t.Errorf("%d hash_match audit entries, want 1", n)
	}

	// restoring is refused while the hash is blocked: the ordinary restore must not undo the block
	if err := m.repo.RestoreVideo(ctx, a, audited("moderation.video_restored", "video", a)); !errors.Is(err, repository.ErrBadState) {
		t.Errorf("restoring a video whose hash is blocked: %v, want ErrBadState", err)
	}
	if st := m.str(`SELECT moderation_status::text FROM videos WHERE id = $1::uuid`, a); st != "REMOVED" {
		t.Errorf("the video is %s after a refused restore, want REMOVED", st)
	}
	if err := m.repo.UnblockHash(ctx, hash, audited("moderation.hash_unblocked", "hash", "x")); err != nil {
		t.Fatal(err)
	}
	if err := m.repo.RestoreVideo(ctx, a, audited("moderation.video_restored", "video", a)); err != nil {
		t.Errorf("restoring after the hash was unblocked: %v", err)
	}
	if st := m.str(`SELECT moderation_status::text FROM videos WHERE id = $1::uuid`, a); st != "OK" {
		t.Errorf("the video is %s after the restore, want OK", st)
	}
	if err := m.repo.RestoreVideo(ctx, a, audited("moderation.video_restored", "video", a)); !errors.Is(err, repository.ErrBadState) {
		t.Errorf("restoring a video that is already OK: %v, want ErrBadState", err)
	}
	if err := m.repo.UnblockHash(ctx, hash, audited("moderation.hash_unblocked", "hash", "x")); !errors.Is(err, repository.ErrTargetNotFound) {
		t.Errorf("unblocking a hash that is not blocked: %v", err)
	}
}

func TestTemporarySuspensionsExpireAndOnlyTheLatestDecisionCounts(t *testing.T) {
	m := newMod(t)
	ctx := context.Background()
	past := time.Now().Add(-time.Minute)
	suspend := func(user int, expires *time.Time, action string) {
		t.Helper()
		if err := m.repo.Apply(ctx, repository.ActionInput{ModeratorID: cid(modMod), TargetType: "USER", TargetID: cid(user), Action: action, Reason: "r",
			ExpiresAt: expires, Audit: audited(auditName(action), "user", cid(user))}); err != nil {
			t.Fatal(err)
		}
	}
	m.creator(5, "Temporary", "ACTIVE", false, 0)
	m.creator(6, "Permanent", "ACTIVE", false, 0)
	suspend(5, &past, "USER_SUSPENDED")
	suspend(6, nil, "USER_SUSPENDED")
	n, err := m.repo.ExpireSuspensions(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	status := func(u int) string { return m.str(`SELECT status::text FROM users WHERE id = $1::uuid`, cid(u)) }
	if n != 1 || status(5) != "ACTIVE" || status(6) != "SUSPENDED" {
		t.Fatalf("expired %d; temporary=%s permanent=%s; want 1, ACTIVE, SUSPENDED", n, status(5), status(6))
	}
	if n, _ := m.repo.ExpireSuspensions(ctx, 100); n != 0 {
		t.Errorf("a second sweep expired %d more", n)
	}
	// a ban after an expiring suspension is never undone by the sweep
	m.creator(7, "Escalated", "ACTIVE", false, 0)
	suspend(7, &past, "USER_SUSPENDED")
	suspend(7, nil, "USER_BANNED")
	if _, err := m.repo.ExpireSuspensions(ctx, 100); err != nil {
		t.Fatal(err)
	}
	if status(7) != "BANNED" {
		t.Errorf("a banned account is %s after the sweep, want BANNED", status(7))
	}
}
