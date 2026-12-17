package store

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestOpenPermissionsAndMemory(t *testing.T) {
	// File-based DB creates parent dir 0700 and DB file 0600.
	base := t.TempDir()
	dbDir := filepath.Join(base, "nested", ".actrl")
	dbPath := filepath.Join(dbDir, "state.db")

	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open file db: %v", err)
	}
	defer st.Close()

	dirInfo, err := os.Stat(dbDir)
	if err != nil {
		t.Fatalf("stat db dir: %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("expected dir perm 0700, got %o", perm)
	}

	fileInfo, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat db file: %v", err)
	}
	if perm := fileInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected file perm 0600, got %o", perm)
	}

	// :memory: DB opens cleanly without creating files.
	mem, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open memory db: %v", err)
	}
	defer mem.Close()

	// Empty path rejected.
	if _, err := Open("   "); err == nil {
		t.Fatalf("expected error for empty db path")
	}
}

func TestBaselineContentStabilityAndRule1AutoClear(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// 1. Initial baseline must NOT trigger unread.
	s1, changed, err := st.SyncSessionBaselineOrUpdate("codex", "sess-1", 4, "old reply", 3, true, 0)
	if err != nil || changed || s1.HasUnread() {
		t.Fatalf("baseline should not mark unread: s=%+v changed=%v err=%v", s1, changed, err)
	}

	// 2. Identical content (even with higher seq) or whitespace-only content must NOT trigger unread or advance cursor.
	s2, changed, err := st.SyncSessionBaselineOrUpdate("codex", "sess-1", 5, "old reply", 3, false, 0)
	if err != nil || changed || s2.HasUnread() || s2.LastContentSeq != 4 {
		t.Fatalf("duplicate content must not advance or trigger unread: s=%+v changed=%v err=%v", s2, changed, err)
	}
	s2b, changed, err := st.SyncSessionBaselineOrUpdate("codex", "sess-1", 6, "   \n\t ", 3, false, 0)
	if err != nil || changed || s2b.HasUnread() || s2b.LastContentSeq != 4 {
		t.Fatalf("whitespace content must not advance or trigger unread: s=%+v changed=%v err=%v", s2b, changed, err)
	}

	// 3. New assistant reply triggers unread.
	s3, changed, err := st.SyncSessionBaselineOrUpdate("codex", "sess-1", 6, "brand new reply", 3, false, 0)
	if err != nil || !changed || !s3.HasUnread() || s3.LastContentSeq != 6 || s3.LastReadSeq != 4 {
		t.Fatalf("new assistant content must trigger unread: s=%+v changed=%v err=%v", s3, changed, err)
	}

	// 4. Rule 1: User sends follow-up turn locally -> clears previous unread automatically.
	s4, changed, err := st.SyncSessionBaselineOrUpdate("codex", "sess-1", 6, "brand new reply", 7, false, 0)
	if err != nil || changed || s4.HasUnread() || s4.LastReadSeq != 6 || s4.LastUserSeq != 7 {
		t.Fatalf("new user prompt must auto-clear prior unread: s=%+v changed=%v err=%v", s4, changed, err)
	}

	// 5. New user prompt AND new assistant reply in same poll: prior content read, new reply unread.
	s5, changed, err := st.SyncSessionBaselineOrUpdate("codex", "sess-1", 8, "turn 2 reply", 7, false, 0)
	if err != nil || !changed || !s5.HasUnread() {
		t.Fatalf("expected turn 2 unread: s=%+v changed=%v err=%v", s5, changed, err)
	}
	s6, changed, err := st.SyncSessionBaselineOrUpdate("codex", "sess-1", 10, "turn 3 reply", 9, false, 0)
	if err != nil || !changed || !s6.HasUnread() || s6.LastReadSeq != 8 || s6.LastContentSeq != 10 || s6.LastUserSeq != 9 {
		t.Fatalf("expected Rule 1 to advance read to 8 and content to 10: s=%+v changed=%v err=%v", s6, changed, err)
	}
}

func TestNewSessionNonBaselineAndWhitespaceOnly(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Brand new session discovered after startup with empty assistant content must not be unread.
	sEmpty, changed, err := st.SyncSessionBaselineOrUpdate("omp", "s-empty", 2, "   ", 1, false, 0)
	if err != nil || changed || sEmpty.HasUnread() || sEmpty.LastContentSeq != 0 {
		t.Fatalf("empty new session should not be unread: s=%+v changed=%v err=%v", sEmpty, changed, err)
	}

	// Brand new session discovered after startup with real assistant reply is unread.
	sReal, changed, err := st.SyncSessionBaselineOrUpdate("omp", "s-real", 2, "hello world", 1, false, 0)
	if err != nil || !changed || !sReal.HasUnread() || sReal.LastContentSeq != 2 || sReal.LastReadSeq != 0 {
		t.Fatalf("real new session should be unread: s=%+v changed=%v err=%v", sReal, changed, err)
	}
}

func TestUpsertsAndMutations(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Get on missing row returns nil, nil.
	got, err := st.Get("codex", "missing")
	if err != nil || got != nil {
		t.Fatalf("expected nil for missing row, got %+v err=%v", got, err)
	}

	// MarkRemoteOrigin before first sync upserts cleanly and is preserved on sync.
	if err := st.MarkRemoteOrigin("codex", "s-remote", true); err != nil {
		t.Fatalf("MarkRemoteOrigin: %v", err)
	}
	got, err = st.Get("codex", "s-remote")
	if err != nil || got == nil || got.LastOrigin != "remote" {
		t.Fatalf("expected remote origin row, got %+v err=%v", got, err)
	}
	sSynced, changed, err := st.SyncSessionBaselineOrUpdate("codex", "s-remote", 2, "remote reply", 1, false, 0)
	if err != nil || !changed || sSynced.LastOrigin != "remote" || !sSynced.HasUnread() {
		t.Fatalf("expected remote origin preserved on sync: s=%+v changed=%v err=%v", sSynced, changed, err)
	}

	// Reset origin back to local without clobbering cursors.
	if err := st.MarkRemoteOrigin("codex", "s-remote", false); err != nil {
		t.Fatalf("MarkRemoteOrigin(false): %v", err)
	}
	got, _ = st.Get("codex", "s-remote")
	if got.LastOrigin != "local" || got.LastContentSeq != 2 {
		t.Fatalf("unexpected row after origin reset: %+v", got)
	}

	// SetWatched upserts on new row and toggles on existing row without clobbering cursors.
	if err := st.SetWatched("agy", "s-watch", true); err != nil {
		t.Fatalf("SetWatched upsert: %v", err)
	}
	got, _ = st.Get("agy", "s-watch")
	if got == nil || !got.Watched {
		t.Fatalf("expected watched=true, got %+v", got)
	}
	if err := st.SetWatched("codex", "s-remote", true); err != nil {
		t.Fatalf("SetWatched update: %v", err)
	}
	got, _ = st.Get("codex", "s-remote")
	if !got.Watched || got.LastContentSeq != 2 {
		t.Fatalf("SetWatched should preserve content seq: %+v", got)
	}

	// MarkRead upserts and is monotonic (cannot regress).
	if err := st.MarkRead("codex", "s-remote", 2); err != nil {
		t.Fatalf("MarkRead(2): %v", err)
	}
	if err := st.MarkRead("codex", "s-remote", 1); err != nil {
		t.Fatalf("MarkRead(1): %v", err)
	}
	got, _ = st.Get("codex", "s-remote")
	if got.LastReadSeq != 2 || got.HasUnread() {
		t.Fatalf("MarkRead must be monotonic: %+v", got)
	}

	if err := st.MarkRead("kimi-code", "s-read-first", 5); err != nil {
		t.Fatalf("MarkRead upsert: %v", err)
	}
	got, _ = st.Get("kimi-code", "s-read-first")
	if got == nil || got.LastReadSeq != 5 {
		t.Fatalf("expected upserted read seq 5, got %+v", got)
	}
}

func TestConcurrentSyncAtomicity(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := 1; i <= 20; i++ {
		i := i
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _, err := st.SyncSessionBaselineOrUpdate("codex", "concurrent", int64(i*2), fmt.Sprintf("reply-%d", i), int64(i*2-1), false, 0)
			if err != nil {
				errs <- err
			}
		}()
		go func() {
			defer wg.Done()
			if err := st.SetWatched("codex", "concurrent", i%2 == 0); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent store error: %v", err)
	}

	got, err := st.Get("codex", "concurrent")
	if err != nil || got == nil {
		t.Fatalf("Get after concurrent writes: got=%+v err=%v", got, err)
	}
	if got.LastContentSeq != 40 || got.LastUserSeq != 39 {
		t.Fatalf("expected final cursors (content=40, user=39), got %+v", got)
	}
}

func TestRule1OrderingRepeatedReplyAndRestartBaseline(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// (a) New session discovered after startup where latestUserSeq > latestAssistantSeq -> not unread.
	sNew, changed, err := st.SyncSessionBaselineOrUpdate("codex", "s-user-ahead", 2, "initial reply", 3, false, 0)
	if err != nil || changed || sNew.HasUnread() || sNew.LastReadSeq != 2 || sNew.LastContentSeq != 2 || sNew.LastUserSeq != 3 {
		t.Fatalf("(a) new session with user ahead should not be unread: s=%+v changed=%v err=%v", sNew, changed, err)
	}

	// (b) Existing session where assistant reply + user follow-up arrive in the SAME poll -> not unread, hasNewAssistant == false.
	sBase, changed, err := st.SyncSessionBaselineOrUpdate("codex", "s-same-poll", 4, "turn 1 reply", 3, true, 0)
	if err != nil || changed || sBase.HasUnread() {
		t.Fatalf("(b) baseline setup failed: s=%+v changed=%v err=%v", sBase, changed, err)
	}
	sBoth, changed, err := st.SyncSessionBaselineOrUpdate("codex", "s-same-poll", 6, "turn 2 reply", 7, false, 0)
	if err != nil || changed || sBoth.HasUnread() || sBoth.LastReadSeq != 6 || sBoth.LastContentSeq != 6 || sBoth.LastUserSeq != 7 {
		t.Fatalf("(b) assistant reply + user follow-up in same poll must not be unread: s=%+v changed=%v err=%v", sBoth, changed, err)
	}

	// (c) Repeated identical reply text "Done." on a NEW user turn -> hasNewAssistant == true and unread.
	sRep0, changed, err := st.SyncSessionBaselineOrUpdate("codex", "s-repeat", 4, "Done.", 3, true, 0)
	if err != nil || changed || sRep0.HasUnread() {
		t.Fatalf("(c) baseline setup failed: s=%+v changed=%v err=%v", sRep0, changed, err)
	}
	// Same-turn duplicate "Done." with no new user prompt is still suppressed.
	sRepDup, changed, err := st.SyncSessionBaselineOrUpdate("codex", "s-repeat", 5, "Done.", 3, false, 0)
	if err != nil || changed || sRepDup.HasUnread() || sRepDup.LastContentSeq != 4 {
		t.Fatalf("(c) same-turn duplicate should stay suppressed: s=%+v changed=%v err=%v", sRepDup, changed, err)
	}
	// New user turn + identical "Done." reply arriving together triggers unread.
	sRep1, changed, err := st.SyncSessionBaselineOrUpdate("codex", "s-repeat", 6, "Done.", 5, false, 0)
	if err != nil || !changed || !sRep1.HasUnread() || sRep1.LastContentSeq != 6 || sRep1.LastReadSeq != 4 || sRep1.LastUserSeq != 5 {
		t.Fatalf("(c) repeated 'Done.' on new user turn must be unread: s=%+v changed=%v err=%v", sRep1, changed, err)
	}
	// Two-poll variant: user prompt arrives first, then identical "Done." reply arrives in the next poll.
	sRep2a, changed, err := st.SyncSessionBaselineOrUpdate("codex", "s-repeat", 6, "Done.", 7, false, 0)
	if err != nil || changed || sRep2a.HasUnread() || sRep2a.LastReadSeq != 6 || sRep2a.LastUserSeq != 7 {
		t.Fatalf("(c) follow-up prompt before reply should clear prior unread: s=%+v changed=%v err=%v", sRep2a, changed, err)
	}
	sRep2b, changed, err := st.SyncSessionBaselineOrUpdate("codex", "s-repeat", 8, "Done.", 7, false, 0)
	if err != nil || !changed || !sRep2b.HasUnread() || sRep2b.LastContentSeq != 8 || sRep2b.LastReadSeq != 6 {
		t.Fatalf("(c) two-poll repeated 'Done.' after new user turn must be unread: s=%+v changed=%v err=%v", sRep2b, changed, err)
	}

	// (d) initialBaseline == true on an existing persisted row with LastReadSeq > 0 that progressed while daemon was stopped.
	sRestart0, changed, err := st.SyncSessionBaselineOrUpdate("codex", "s-restart", 4, "before stop", 3, true, 0)
	if err != nil || changed || sRestart0.LastReadSeq != 4 {
		t.Fatalf("(d) initial setup failed: s=%+v changed=%v err=%v", sRestart0, changed, err)
	}
	// Session advances while daemon is stopped; on restart initialBaseline == true suppresses notification spam.
	sRestart1, changed, err := st.SyncSessionBaselineOrUpdate("codex", "s-restart", 10, "progressed while stopped", 9, true, 0)
	if err != nil || changed || sRestart1.HasUnread() || sRestart1.LastContentSeq != 10 || sRestart1.LastReadSeq != 10 || sRestart1.LastUserSeq != 9 {
		t.Fatalf("(d) restart baseline must suppress unread/notification on progressed row: s=%+v changed=%v err=%v", sRestart1, changed, err)
	}
	persisted, err := st.Get("codex", "s-restart")
	if err != nil || persisted == nil || persisted.LastReadSeq != 10 || persisted.HasUnread() {
		t.Fatalf("(d) persisted state after restart baseline mismatch: got=%+v err=%v", persisted, err)
	}
}

func TestPinnedEverRemoteAndLegacyMigration(t *testing.T) {
	// 1. Legacy state.db without pinned / ever_remote columns migrates cleanly on Open.
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open legacy sqlite: %v", err)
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
INSERT INTO session_state (agent_type, session_id, last_content_seq, last_read_seq, watched, last_origin, updated_at)
VALUES ('codex', 'legacy-remote', 4, 4, 1, 'remote', 100),
       ('codex', 'legacy-local', 2, 2, 0, 'local', 100);
`)
	_ = rawDB.Close()
	if err != nil {
		t.Fatalf("seed legacy db: %v", err)
	}

	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open migrated db: %v", err)
	}
	defer st.Close()

	rem, err := st.Get("codex", "legacy-remote")
	if err != nil || rem == nil || !rem.EverRemote || rem.Pinned || !rem.Watched {
		t.Fatalf("legacy remote row migration mismatch: %+v err=%v", rem, err)
	}
	loc, err := st.Get("codex", "legacy-local")
	if err != nil || loc == nil || loc.EverRemote || loc.Pinned || loc.DismissedErrorAt != 0 {
		t.Fatalf("legacy local row migration mismatch: %+v err=%v", loc, err)
	}

	// 2. SetPinned upserts and toggles without clobbering cursors.
	if err := st.SetPinned("codex", "legacy-local", true); err != nil {
		t.Fatalf("SetPinned(true): %v", err)
	}
	loc, _ = st.Get("codex", "legacy-local")
	if !loc.Pinned || loc.LastContentSeq != 2 {
		t.Fatalf("expected pinned=true and cursor preserved, got %+v", loc)
	}
	if err := st.SetPinned("codex", "legacy-local", false); err != nil {
		t.Fatalf("SetPinned(false): %v", err)
	}
	loc, _ = st.Get("codex", "legacy-local")
	if loc.Pinned {
		t.Fatalf("expected pinned=false, got %+v", loc)
	}

	// 3. MarkRemoteOrigin latches EverRemote monotonically even after resetting LastOrigin to local.
	if err := st.MarkRemoteOrigin("codex", "legacy-local", true); err != nil {
		t.Fatalf("MarkRemoteOrigin(true): %v", err)
	}
	if err := st.MarkRemoteOrigin("codex", "legacy-local", false); err != nil {
		t.Fatalf("MarkRemoteOrigin(false): %v", err)
	}
	loc, _ = st.Get("codex", "legacy-local")
	if loc.LastOrigin != "local" || !loc.EverRemote {
		t.Fatalf("expected EverRemote to stay true after local reset: %+v", loc)
	}
}

func TestSameSeqContentGrowthReMarksUnread(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Initial assistant chunk at seq=2 arrives and user reads it.
	s1, changed, err := st.SyncSessionBaselineOrUpdate("kimi-code", "k1", 2, "First paragraph.", 1, false, 0)
	if err != nil || !changed || !s1.HasUnread() || s1.LastContentSeq != 2 {
		t.Fatalf("initial chunk unexpected: s=%+v changed=%v err=%v", s1, changed, err)
	}
	if err := st.MarkRead("kimi-code", "k1", 2); err != nil {
		t.Fatalf("MarkRead: %v", err)
	}

	// Identical text at seq=2 must NOT re-trigger unread.
	sDup, changed, err := st.SyncSessionBaselineOrUpdate("kimi-code", "k1", 2, "First paragraph.", 1, false, 0)
	if err != nil || changed || sDup.HasUnread() {
		t.Fatalf("identical content at same seq must not re-mark unread: s=%+v changed=%v err=%v", sDup, changed, err)
	}

	// Coalesced final paragraph appended to the same seq=2 mutates contentHash -> must emit update and mark unread.
	s2, changed, err := st.SyncSessionBaselineOrUpdate("kimi-code", "k1", 2, "First paragraph.\n\nFinal summary.", 1, false, 0)
	if err != nil || !changed || !s2.HasUnread() || s2.LastContentSeq != 2 || s2.LastContentHash == s1.LastContentHash {
		t.Fatalf("same-seq content growth must trigger update and unread: s=%+v changed=%v err=%v", s2, changed, err)
	}
}

func TestSetSessionConfigAndNativeTakeover(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	perm := "full-access"
	model := "gpt-6.2-sol"
	effort := "high"
	mode := "default"
	if err := st.SetSessionConfig("codex", "s-cfg", &perm, &model, &effort, &mode); err != nil {
		t.Fatalf("SetSessionConfig: %v", err)
	}
	got, err := st.Get("codex", "s-cfg")
	if err != nil || got == nil {
		t.Fatalf("Get: %+v err=%v", got, err)
	}
	if got.PermissionMode != "full-access" || got.Model != "gpt-6.2-sol" || got.Effort != "high" || got.AgentMode != "default" {
		t.Fatalf("unexpected persisted config: %+v", got)
	}

	// Partial update preserves untouched fields.
	newEffort := "xhigh"
	if err := st.SetSessionConfig("codex", "s-cfg", nil, nil, &newEffort, nil); err != nil {
		t.Fatalf("SetSessionConfig partial: %v", err)
	}
	got, _ = st.Get("codex", "s-cfg")
	if got.PermissionMode != "full-access" || got.Model != "gpt-6.2-sol" || got.Effort != "xhigh" || got.AgentMode != "default" {
		t.Fatalf("partial update clobbered fields: %+v", got)
	}

	// Native takeover records pane ID and marks ever_remote.
	if err := st.SetNativeTakeover("codex", "s-cfg", "%7"); err != nil {
		t.Fatalf("SetNativeTakeover: %v", err)
	}
	got, _ = st.Get("codex", "s-cfg")
	if got.NativeTakeoverPaneID != "%7" || !got.EverRemote || got.LastOrigin != "remote" {
		t.Fatalf("unexpected takeover state: %+v", got)
	}
}

func TestRewindLineageAndCheckpoints(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Pending rewind round-trip & cancel.
	if err := st.SetPendingRewind("agy", "s1", 5, "fix bug"); err != nil {
		t.Fatalf("SetPendingRewind: %v", err)
	}
	got, err := st.Get("agy", "s1")
	if err != nil || got == nil || got.PendingRewindBeforeSeq != 5 || got.PendingRewindPrompt != "fix bug" {
		t.Fatalf("unexpected pending rewind state: %+v err=%v", got, err)
	}
	if err := st.SetPendingRewind("agy", "s1", 0, ""); err != nil {
		t.Fatalf("clear pending rewind: %v", err)
	}
	got, _ = st.Get("agy", "s1")
	if got.PendingRewindBeforeSeq != 0 || got.PendingRewindPrompt != "" {
		t.Fatalf("expected cleared pending rewind: %+v", got)
	}

	// MarkSuperseded hides old session.
	if err := st.MarkSuperseded("agy", "s1", "s2"); err != nil {
		t.Fatalf("MarkSuperseded: %v", err)
	}
	got, _ = st.Get("agy", "s1")
	if !got.Hidden || got.SupersededBy != "s2" {
		t.Fatalf("expected hidden superseded session: %+v", got)
	}

	// SaveReboundSession + ListSeededSessions + ClearPendingContextSeed.
	if err := st.SaveReboundSession(SessionState{
		AgentType:          "agy",
		SessionID:          "s2",
		Pinned:             true,
		Watched:            true,
		EverRemote:         true,
		HistoryPrefixJSON:  `[{"seq":1,"role":"user","markdown":"hi"}]`,
		PendingContextSeed: true,
		SeededProjectPath:  "/tmp/proj",
		SeededTitle:        "Fork: hi",
	}); err != nil {
		t.Fatalf("SaveReboundSession: %v", err)
	}
	seeded, err := st.ListSeededSessions()
	if err != nil || len(seeded) != 1 || seeded[0].SessionID != "s2" || seeded[0].SeededTitle != "Fork: hi" {
		t.Fatalf("unexpected seeded sessions: %+v err=%v", seeded, err)
	}
	if err := st.ClearPendingContextSeed("agy", "s2"); err != nil {
		t.Fatalf("ClearPendingContextSeed: %v", err)
	}
	seeded, _ = st.ListSeededSessions()
	if len(seeded) != 0 {
		t.Fatalf("expected 0 seeded sessions after clear, got %+v", seeded)
	}

	// ResetCursorsAfterRewind moves cursors backward cleanly.
	_, _, _ = st.SyncSessionBaselineOrUpdate("codex", "c1", 6, "turn 3", 5, false, 0)
	if err := st.ResetCursorsAfterRewind("codex", "c1", 2, "turn 1", 1); err != nil {
		t.Fatalf("ResetCursorsAfterRewind: %v", err)
	}
	c1, _ := st.Get("codex", "c1")
	if c1.LastContentSeq != 2 || c1.LastReadSeq != 2 || c1.LastUserSeq != 1 || c1.HasUnread() {
		t.Fatalf("expected rewound cursors: %+v", c1)
	}

	// Checkpoint CRUD, copy, seq-prune, and retention pruning.
	for i, seq := range []int64{1, 3, 5} {
		if err := st.SaveCheckpoint(SessionCheckpoint{
			ID:          fmt.Sprintf("cp-%d", i+1),
			AgentType:   "agy",
			SessionID:   "s1",
			UserMsgSeq:  seq,
			ProjectPath: "/tmp/proj",
			TreeSHA:     fmt.Sprintf("sha-%d", i+1),
			Kind:        "pre_turn",
			CreatedAt:   int64(100 + i),
		}); err != nil {
			t.Fatalf("SaveCheckpoint %d: %v", i, err)
		}
	}
	if err := st.SaveCheckpoint(SessionCheckpoint{
		ID:          "cp-pre-restore",
		AgentType:   "agy",
		SessionID:   "s1",
		ProjectPath: "/tmp/proj",
		TreeSHA:     "sha-restore",
		Kind:        "pre_restore",
		CreatedAt:   110,
	}); err != nil {
		t.Fatalf("SaveCheckpoint pre_restore: %v", err)
	}

	cp3, err := st.FindPreTurnCheckpoint("agy", "s1", 3)
	if err != nil || cp3 == nil || cp3.TreeSHA != "sha-2" {
		t.Fatalf("FindPreTurnCheckpoint(3): %+v err=%v", cp3, err)
	}
	seqs, err := st.ListPreTurnCheckpointSeqs("agy", "s1")
	if err != nil || !seqs[1] || !seqs[3] || !seqs[5] || len(seqs) != 3 {
		t.Fatalf("ListPreTurnCheckpointSeqs: %+v err=%v", seqs, err)
	}

	copied, err := st.CopyCheckpoints("agy", "s1", "s2", "s2cp", 3)
	if err != nil || len(copied) != 2 {
		t.Fatalf("CopyCheckpoints(<=3): %+v err=%v", copied, err)
	}
	s2Seqs, _ := st.ListPreTurnCheckpointSeqs("agy", "s2")
	if !s2Seqs[1] || !s2Seqs[3] || s2Seqs[5] {
		t.Fatalf("unexpected s2 copied seqs: %+v", s2Seqs)
	}

	pruned, err := st.PruneCheckpointsFromSeq("agy", "s1", 3)
	if err != nil || len(pruned) != 2 {
		t.Fatalf("PruneCheckpointsFromSeq(>=3): %+v err=%v", pruned, err)
	}
	// pre_restore row must survive PruneCheckpointsFromSeq.
	preRest, err := st.GetCheckpointByID("cp-pre-restore")
	if err != nil || preRest == nil {
		t.Fatalf("expected pre_restore checkpoint preserved, got %+v err=%v", preRest, err)
	}

	prunedOld, err := st.PruneOldCheckpoints("agy", "s1", 1)
	if err != nil || len(prunedOld) != 1 || prunedOld[0] != "cp-1" {
		t.Fatalf("PruneOldCheckpoints(1): %+v err=%v", prunedOld, err)
	}
}

func TestDismissErrorMonotonicityAndPersistence(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// Upsert on a brand-new row works cleanly.
	if err := st.DismissError("codex", "s-dismiss", 1700000100); err != nil {
		t.Fatalf("DismissError upsert: %v", err)
	}
	got, err := st.Get("codex", "s-dismiss")
	if err != nil || got == nil || got.DismissedErrorAt != 1700000100 {
		t.Fatalf("expected DismissedErrorAt=1700000100, got %+v err=%v", got, err)
	}

	// Monotonic: smaller timestamp must NOT regress watermark.
	if err := st.DismissError("codex", "s-dismiss", 1700000050); err != nil {
		t.Fatalf("DismissError older: %v", err)
	}
	got, _ = st.Get("codex", "s-dismiss")
	if got.DismissedErrorAt != 1700000100 {
		t.Fatalf("DismissError regressed: %+v", got)
	}

	// Advancing watermark preserves existing cursors and flags.
	if _, _, err := st.SyncSessionBaselineOrUpdate("codex", "s-dismiss", 4, "hello", 3, false, 0); err != nil {
		t.Fatalf("SyncSessionBaselineOrUpdate: %v", err)
	}
	if err := st.SetPinned("codex", "s-dismiss", true); err != nil {
		t.Fatalf("SetPinned: %v", err)
	}
	if err := st.DismissError("codex", "s-dismiss", 1700000200); err != nil {
		t.Fatalf("DismissError advance: %v", err)
	}
	got, _ = st.Get("codex", "s-dismiss")
	if got.DismissedErrorAt != 1700000200 || got.LastContentSeq != 4 || !got.Pinned {
		t.Fatalf("DismissError clobbered row fields: %+v", got)
	}

	// Survives DB reopen (simulating agent-server restart).
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	st2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer st2.Close()

	got2, err := st2.Get("codex", "s-dismiss")
	if err != nil || got2 == nil || got2.DismissedErrorAt != 1700000200 || got2.LastContentSeq != 4 || !got2.Pinned {
		t.Fatalf("DismissedErrorAt did not persist across reopen: %+v err=%v", got2, err)
	}
}
