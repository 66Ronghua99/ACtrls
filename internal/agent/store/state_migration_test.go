package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestParserVersionUpgradeRebaselineCaughtUpAndSubsequentReply(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Pre-upgrade caught-up session: parser_version=0, last_user_seq=19, last_content_seq=20, last_read_seq=20.
	s0, changed, err := st.SyncSessionBaselineOrUpdate("kimi-code", "k-caughtup", 20, "previous reply", 19, true, 0)
	if err != nil || changed || s0.HasUnread() || s0.ParserVersion != 0 || s0.LastUserSeq != 19 || s0.LastContentSeq != 20 || s0.LastReadSeq != 20 {
		t.Fatalf("unexpected pre-upgrade state: s=%+v changed=%v err=%v", s0, changed, err)
	}

	// Upgrade to parser_version=1 reduces parsed seqs from (19, 20) to (15, 16).
	// Must re-baseline atomically with zero false unread and hasNewAssistant == false.
	sUp, changed, err := st.SyncSessionBaselineOrUpdate("kimi-code", "k-caughtup", 16, "previous reply", 15, true, 1)
	if err != nil {
		t.Fatalf("upgrade SyncSessionBaselineOrUpdate: %v", err)
	}
	if changed || sUp.HasUnread() {
		t.Fatalf("upgrade must not cause false unread or notification: s=%+v changed=%v", sUp, changed)
	}
	if sUp.ParserVersion != 1 || sUp.LastUserSeq != 15 || sUp.LastContentSeq != 16 || sUp.LastReadSeq != 16 {
		t.Fatalf("expected re-baselined cursors (u=15,c=16,r=16,v=1), got %+v", sUp)
	}

	// Verify persisted row in SQLite.
	persisted, err := st.Get("kimi-code", "k-caughtup")
	if err != nil || persisted == nil || persisted.ParserVersion != 1 || persisted.LastContentSeq != 16 || persisted.LastReadSeq != 16 || persisted.LastUserSeq != 15 {
		t.Fatalf("persisted row mismatch after upgrade: got=%+v err=%v", persisted, err)
	}

	// Subsequent real assistant reply at seq=18 (still < old 20!) must trigger hasNewAssistant == true and HasUnread() == true.
	sNew, changed, err := st.SyncSessionBaselineOrUpdate("kimi-code", "k-caughtup", 18, "brand new reply", 17, false, 1)
	if err != nil {
		t.Fatalf("post-upgrade reply SyncSessionBaselineOrUpdate: %v", err)
	}
	if !changed || !sNew.HasUnread() || sNew.LastUserSeq != 17 || sNew.LastContentSeq != 18 || sNew.LastReadSeq != 16 {
		t.Fatalf("expected post-upgrade reply at seq=18 to trigger unread: s=%+v changed=%v", sNew, changed)
	}
}

func TestParserVersionUpgradePreservesExistingUnread(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Pre-upgrade session with unread assistant reply: user=19, content=20, read=18.
	if _, _, err := st.SyncSessionBaselineOrUpdate("kimi-code", "k-unread", 18, "older reply", 17, true, 0); err != nil {
		t.Fatalf("setup baseline: %v", err)
	}
	sPre, changed, err := st.SyncSessionBaselineOrUpdate("kimi-code", "k-unread", 20, "unread reply", 19, false, 0)
	if err != nil || !changed || !sPre.HasUnread() || sPre.LastContentSeq != 20 || sPre.LastReadSeq != 18 {
		t.Fatalf("setup unread failed: s=%+v changed=%v err=%v", sPre, changed, err)
	}

	// Upgrade to parser_version=1 (even during startup initialBaseline=true) shifts seqs to (15, 16).
	// Must preserve HasUnread() == true with LastReadSeq = 15 while keeping hasNewAssistant == false.
	sUp, changed, err := st.SyncSessionBaselineOrUpdate("kimi-code", "k-unread", 16, "unread reply", 15, true, 1)
	if err != nil {
		t.Fatalf("upgrade unread session: %v", err)
	}
	if changed {
		t.Fatalf("upgrade re-baseline must not emit duplicate push notification (changed=true): %+v", sUp)
	}
	if !sUp.HasUnread() || sUp.ParserVersion != 1 || sUp.LastUserSeq != 15 || sUp.LastContentSeq != 16 || sUp.LastReadSeq != 15 {
		t.Fatalf("expected preserved unread at (u=15,c=16,r=15,v=1), got %+v", sUp)
	}

	// Marking read at new seq=16 clears unread cleanly.
	if err := st.MarkRead("kimi-code", "k-unread", 16); err != nil {
		t.Fatalf("MarkRead: %v", err)
	}
	got, err := st.Get("kimi-code", "k-unread")
	if err != nil || got == nil || got.HasUnread() || got.LastReadSeq != 16 {
		t.Fatalf("expected cleared unread after MarkRead(16), got %+v err=%v", got, err)
	}
}

func TestDefensiveSelfHealOnStartupBaselineSeqShrink(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Caught-up session at parser_version=1, (u=9, c=10, r=10).
	if _, _, err := st.SyncSessionBaselineOrUpdate("kimi-code", "k-shrink", 10, "old reply", 9, true, 1); err != nil {
		t.Fatalf("setup: %v", err)
	}

	// Same parser_version=1, startup initialBaseline=true, transcript compacted/truncated to (u=5, c=6).
	sHeal, changed, err := st.SyncSessionBaselineOrUpdate("kimi-code", "k-shrink", 6, "compacted reply", 5, true, 1)
	if err != nil || changed || sHeal.HasUnread() || sHeal.LastContentSeq != 6 || sHeal.LastReadSeq != 6 || sHeal.LastUserSeq != 5 {
		t.Fatalf("expected defensive self-heal to re-baseline without unread: s=%+v changed=%v err=%v", sHeal, changed, err)
	}

	// Next reply at seq=8 triggers unread cleanly.
	sNext, changed, err := st.SyncSessionBaselineOrUpdate("kimi-code", "k-shrink", 8, "new reply", 7, false, 1)
	if err != nil || !changed || !sNext.HasUnread() || sNext.LastContentSeq != 8 || sNext.LastReadSeq != 6 {
		t.Fatalf("expected post-self-heal reply to trigger unread: s=%+v changed=%v err=%v", sNext, changed, err)
	}
}

func TestPreCreatedRemoteRowAdoptsParserVersionWithoutSuppressingFirstReply(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// MarkCreatedRemotely inserts a row with parser_version=0 and zero cursors before first sync.
	if err := st.MarkCreatedRemotely("kimi-code", "k-new-remote"); err != nil {
		t.Fatalf("MarkCreatedRemotely: %v", err)
	}

	// First live sync with parser_version=1 must NOT treat this as an upgrade re-baseline that swallows the first reply.
	s1, changed, err := st.SyncSessionBaselineOrUpdate("kimi-code", "k-new-remote", 2, "first reply", 1, false, 1)
	if err != nil || !changed || !s1.HasUnread() || s1.ParserVersion != 1 || s1.LastContentSeq != 2 || s1.LastReadSeq != 0 {
		t.Fatalf("expected first reply on remote-created session to be unread: s=%+v changed=%v err=%v", s1, changed, err)
	}
}

func TestParserVersionColumnMigrationIdempotentAndPreserved(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy-no-parser-version.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	_, err = rawDB.Exec(`
CREATE TABLE session_state (
	agent_type TEXT NOT NULL,
	session_id TEXT NOT NULL,
	last_content_seq INTEGER NOT NULL DEFAULT 0,
	last_content_hash TEXT NOT NULL DEFAULT '',
	last_user_seq INTEGER NOT NULL DEFAULT 0,
	last_read_seq INTEGER NOT NULL DEFAULT 0,
	watched INTEGER NOT NULL DEFAULT 0,
	last_origin TEXT NOT NULL DEFAULT 'local',
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (agent_type, session_id)
);
INSERT INTO session_state (agent_type, session_id, last_content_seq, last_content_hash, last_user_seq, last_read_seq, watched, last_origin, updated_at)
VALUES ('kimi-code', 'legacy-1', 20, 'oldhash', 19, 20, 1, 'local', 1700000000);
`)
	if err != nil {
		_ = rawDB.Close()
		t.Fatalf("seed legacy db: %v", err)
	}
	_ = rawDB.Close()

	// First Open adds parser_version column cleanly with default 0.
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open 1: %v", err)
	}
	got, err := st.Get("kimi-code", "legacy-1")
	if err != nil || got == nil || got.ParserVersion != 0 || got.LastContentSeq != 20 {
		t.Fatalf("expected legacy row with parser_version=0, got %+v err=%v", got, err)
	}

	// Upgrade row to parser_version=1.
	if _, _, err := st.SyncSessionBaselineOrUpdate("kimi-code", "legacy-1", 16, "reply", 15, true, 1); err != nil {
		t.Fatalf("upgrade legacy row: %v", err)
	}

	// ResetCursorsAfterRewind must preserve parser_version=1.
	if err := st.ResetCursorsAfterRewind("kimi-code", "legacy-1", 4, "earlier reply", 3); err != nil {
		t.Fatalf("ResetCursorsAfterRewind: %v", err)
	}
	afterRewind, err := st.Get("kimi-code", "legacy-1")
	if err != nil || afterRewind == nil || afterRewind.ParserVersion != 1 || afterRewind.LastContentSeq != 4 {
		t.Fatalf("expected ResetCursorsAfterRewind to preserve parser_version=1, got %+v err=%v", afterRewind, err)
	}

	// SaveReboundSession must persist parser_version.
	if err := st.SaveReboundSession(SessionState{
		AgentType:          "kimi-code",
		SessionID:          "rebound-1",
		LastOrigin:         "remote",
		PendingContextSeed: true,
		SeededProjectPath:  "/tmp/proj",
		ParserVersion:      1,
	}); err != nil {
		t.Fatalf("SaveReboundSession: %v", err)
	}
	rebound, err := st.Get("kimi-code", "rebound-1")
	if err != nil || rebound == nil || rebound.ParserVersion != 1 {
		t.Fatalf("expected SaveReboundSession to persist parser_version=1, got %+v err=%v", rebound, err)
	}
	seeded, err := st.ListSeededSessions()
	if err != nil || len(seeded) != 1 || seeded[0].ParserVersion != 1 {
		t.Fatalf("expected ListSeededSessions to return parser_version=1, got %+v err=%v", seeded, err)
	}

	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Second Open is idempotent.
	st2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open 2 (idempotent): %v", err)
	}
	defer st2.Close()
	got2, err := st2.Get("kimi-code", "legacy-1")
	if err != nil || got2 == nil || got2.ParserVersion != 1 {
		t.Fatalf("expected parser_version=1 after reopen, got %+v err=%v", got2, err)
	}
}
