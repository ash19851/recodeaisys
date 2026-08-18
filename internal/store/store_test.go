package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func mustUser(t *testing.T, s *Store, name string) *User {
	t.Helper()
	u, err := s.CreateUser(name, "$2a$10$examplehashexamplehashexamplehash", false)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	return u
}

func strPtr(v string) *string { return &v }

// The versioned migration must upgrade both a fresh database and a legacy
// pre-versioning database (no schema_version, no task column) to head, and
// re-opening an already-migrated database must be a no-op.
func TestMigrateTaskColumn(t *testing.T) {
	assertMigrated := func(t *testing.T, s *Store) {
		t.Helper()
		var dflt sql.NullString
		var notnull int
		err := s.db.QueryRow(
			`SELECT dflt_value, "notnull" FROM pragma_table_info('sessions') WHERE name = 'task'`).
			Scan(&dflt, &notnull)
		if err != nil {
			t.Fatalf("task column missing: %v", err)
		}
		// dflt_value is the declared SQL literal, e.g. "''".
		if !dflt.Valid || strings.Trim(strings.TrimSpace(dflt.String), "'") != "" || notnull != 1 {
			t.Errorf("task column = dflt %v notnull %d, want NOT NULL DEFAULT ''", dflt.String, notnull)
		}
		v, err := s.GetMeta("schema_version")
		if err != nil || v != "4" {
			t.Errorf("schema_version = %q err=%v, want 4", v, err)
		}
		// v3: api_tokens.read_only exists with default 0.
		var dflt2 sql.NullString
		var notnull2 int
		if err := s.db.QueryRow(
			`SELECT dflt_value, "notnull" FROM pragma_table_info('api_tokens') WHERE name = 'read_only'`).
			Scan(&dflt2, &notnull2); err != nil {
			t.Errorf("read_only column missing: %v", err)
		} else if strings.Trim(strings.TrimSpace(dflt2.String), "'") != "0" || notnull2 != 1 {
			t.Errorf("read_only column = dflt %v notnull %d, want NOT NULL DEFAULT 0", dflt2.String, notnull2)
		}
		var name string
		if err := s.db.QueryRow(
			`SELECT name FROM sqlite_master WHERE type='index' AND name='idx_sessions_user_task'`).
			Scan(&name); err != nil {
			t.Errorf("(user_id, task) index missing: %v", err)
		}
	}

	t.Run("fresh db", func(t *testing.T) {
		s := testStore(t)
		assertMigrated(t, s)
	})

	t.Run("legacy db without task column", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "legacy.db")
		db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)")
		if err != nil {
			t.Fatal(err)
		}
		for _, stmt := range []string{
			`CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
			`CREATE TABLE sessions (
				id INTEGER PRIMARY KEY,
				user_id INTEGER NOT NULL,
				agent TEXT NOT NULL,
				external_session_id TEXT NOT NULL,
				title TEXT NOT NULL DEFAULT '',
				cwd TEXT NOT NULL DEFAULT '',
				repo_url TEXT NOT NULL DEFAULT '',
				started_at TEXT NOT NULL DEFAULT '',
				updated_at TEXT NOT NULL DEFAULT '',
				is_final INTEGER NOT NULL DEFAULT 0,
				UNIQUE(user_id, agent, external_session_id)
			)`,
			`INSERT INTO sessions(user_id, agent, external_session_id) VALUES (1, 'kimi-code', 'old-1')`,
		} {
			if _, err := db.Exec(stmt); err != nil {
				db.Close()
				t.Fatalf("seed legacy db: %v", err)
			}
		}
		db.Close()

		s, err := Open(path)
		if err != nil {
			t.Fatalf("open legacy db: %v", err)
		}
		t.Cleanup(func() { s.Close() })
		assertMigrated(t, s)
		// Pre-existing rows survive with the empty-string default.
		var task string
		if err := s.db.QueryRow(`SELECT task FROM sessions WHERE external_session_id = 'old-1'`).Scan(&task); err != nil || task != "" {
			t.Errorf("legacy row task = %q err=%v, want ''", task, err)
		}
		// Re-opening is idempotent (migration does not re-run ALTER).
		s2, err := Open(path)
		if err != nil {
			t.Fatalf("reopen migrated db: %v", err)
		}
		s2.Close()
	})

	t.Run("rejects newer schema than binary", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "future.db")
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SetMeta("schema_version", "99"); err != nil {
			s.Close()
			t.Fatal(err)
		}
		s.Close()
		if _, err := Open(path); err == nil {
			t.Error("database newer than binary must be rejected")
		}
	})
}

// v4 backfills repo URL normalization over rows written by pre-normalization
// binaries: raw spellings in sessions/git_links are rewritten in place,
// git_links duplicates that collide on the natural key after normalization
// are dropped (first row wins, like insert-time ON CONFLICT DO NOTHING), and
// project drill-in (ListProjects vs repo-filtered ListSessions) agrees.
func TestMigrateV4NormalizeLegacyRepoURLs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v3.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	u := mustUser(t, s, "alice")

	// Wind the schema back to v3 and seed rows as an old binary wrote
	// them: raw repo spellings in both tables.
	if err := s.SetMeta("schema_version", "3"); err != nil {
		t.Fatal(err)
	}
	seed := []struct{ ext, repo string }{
		{"s1", "git@example.com:a/r.git"}, // raw, normalizes
		{"s2", "https://Example.com/a/r"}, // raw, same normalized repo as s1
		{"s3", "example.org/b/r"},         // already normalized: untouched
		{"s4", ""},                        // no repo: untouched
	}
	ids := map[string]int64{}
	for _, r := range seed {
		res, err := s.db.Exec(
			`INSERT INTO sessions(user_id, agent, external_session_id, repo_url, started_at, updated_at)
			 VALUES(?, 'kimi-code', ?, ?, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
			u.ID, r.ext, r.repo)
		if err != nil {
			t.Fatalf("seed session %s: %v", r.ext, err)
		}
		id, _ := res.LastInsertId()
		ids[r.ext] = id
	}
	for _, l := range []struct {
		ext    string
		repo   string
		commit string
	}{
		{"s1", "git@example.com:a/r.git", "c1"},     // raw → normalized
		{"s1", "https://Example.com/a/r.git", "c1"}, // folds onto the row above: duplicate dropped
		{"s1", "example.com/a/r", "c2"},             // already normalized: untouched
		{"s2", "git@example.com:other/r.git", "c3"}, // raw, no collision
	} {
		if _, err := s.db.Exec(
			`INSERT INTO git_links(session_id, repo_url, commit_hash, created_by, created_at)
			 VALUES(?, ?, ?, 'auto', '2026-01-01T00:00:00Z')`, ids[l.ext], l.repo, l.commit); err != nil {
			t.Fatalf("seed link %s %s: %v", l.repo, l.commit, err)
		}
	}
	s.Close()

	openMigrated := func(t *testing.T) *Store {
		t.Helper()
		st, err := Open(path)
		if err != nil {
			t.Fatalf("reopen with v4 migration: %v", err)
		}
		t.Cleanup(func() { st.Close() })
		return st
	}
	s2 := openMigrated(t)
	if v, err := s2.GetMeta("schema_version"); err != nil || v != "4" {
		t.Fatalf("schema_version = %q err=%v, want 4", v, err)
	}

	// sessions.repo_url normalized; already-normalized and empty rows untouched.
	for ext, want := range map[string]string{
		"s1": "example.com/a/r",
		"s2": "example.com/a/r",
		"s3": "example.org/b/r",
		"s4": "",
	} {
		var got string
		if err := s2.db.QueryRow(
			`SELECT repo_url FROM sessions WHERE external_session_id = ?`, ext).Scan(&got); err != nil || got != want {
			t.Errorf("session %s repo_url = %q err=%v, want %q", ext, got, err, want)
		}
	}

	// git_links: raw spellings rewritten, colliding duplicate dropped
	// (first row kept), already-normalized rows untouched.
	type link struct {
		repo, commit string
	}
	var gotLinks []link
	rows, err := s2.db.Query(`SELECT repo_url, commit_hash FROM git_links ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var l link
		if err := rows.Scan(&l.repo, &l.commit); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		gotLinks = append(gotLinks, l)
	}
	rows.Close()
	wantLinks := []link{
		{"example.com/a/r", "c1"},
		{"example.com/a/r", "c2"},
		{"example.com/other/r", "c3"},
	}
	if fmt.Sprint(gotLinks) != fmt.Sprint(wantLinks) {
		t.Errorf("git_links = %v, want %v", gotLinks, wantLinks)
	}

	// The bug this fixes: project drill-in finds the sessions again, with
	// raw filter input normalized on the query side too.
	projects, err := s2.ListProjects(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 3 {
		t.Fatalf("got %d projects, want 3: %+v", len(projects), projects)
	}
	for _, p := range projects {
		got, total, err := s2.ListSessions(SessionFilter{UserID: u.ID, Repo: p.RepoURL})
		if err != nil || total != p.SessionCount || len(got) != p.SessionCount {
			t.Errorf("project %s: sessions total=%d rows=%d err=%v, want %d",
				p.RepoURL, total, len(got), err, p.SessionCount)
		}
	}
	if got, total, _ := s2.ListSessions(SessionFilter{UserID: u.ID, Repo: "git@example.com:a/r.git"}); total != 2 || len(got) != 2 {
		t.Errorf("raw repo filter after migration: total=%d rows=%d, want 2 (s1+s2)", total, len(got))
	}

	// Idempotent: re-opening the migrated database changes nothing.
	s3 := openMigrated(t)
	got, total, err := s3.ListSessions(SessionFilter{UserID: u.ID, Repo: "example.com/a/r"})
	if err != nil || total != 2 || len(got) != 2 {
		t.Errorf("after re-run: total=%d rows=%d err=%v, want 2", total, len(got), err)
	}
	var nLinks int
	if err := s3.db.QueryRow(`SELECT COUNT(*) FROM git_links`).Scan(&nLinks); err != nil || nLinks != 3 {
		t.Errorf("re-run changed git_links: n=%d err=%v, want 3", nLinks, err)
	}
}

// Task follows the same upsert semantics as title: empty never overwrites,
// non-empty updates.
func TestSessionTaskUpsertSemantics(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	id, err := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "kimi-code", ExternalSessionID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetSession(id, u.ID)
	if got.Task != "" {
		t.Errorf("fresh session task = %q, want ''", got.Task)
	}

	// Empty → non-empty: tagged.
	if _, err := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "kimi-code", ExternalSessionID: "s1", Task: "t1"}); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetSession(id, u.ID)
	if got.Task != "t1" {
		t.Errorf("task = %q, want t1", got.Task)
	}

	// Non-empty → empty: preserved (no drift on untagged resends).
	if _, err := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "kimi-code", ExternalSessionID: "s1"}); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetSession(id, u.ID)
	if got.Task != "t1" {
		t.Errorf("task = %q, want preserved t1", got.Task)
	}

	// Non-empty → non-empty: retagged.
	if _, err := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "kimi-code", ExternalSessionID: "s1", Task: "t2"}); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetSession(id, u.ID)
	if got.Task != "t2" {
		t.Errorf("task = %q, want t2", got.Task)
	}
}

func TestSessionUpsertSameKeySameID(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")

	up := SessionUpsert{
		UserID: u.ID, Agent: "kimi-code", ExternalSessionID: "sess-1",
		Title: "first title", Cwd: "/tmp", RepoURL: "git@example.com:a/r.git",
		StartedAt: "2026-01-02T03:04:05Z", Final: false,
	}
	id1, err := s.UpsertSession(up)
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	id2, err := s.UpsertSession(SessionUpsert{
		UserID: u.ID, Agent: "kimi-code", ExternalSessionID: "sess-1",
		Title: "second title", Final: true,
	})
	if err != nil {
		t.Fatalf("upsert again: %v", err)
	}
	if id1 != id2 {
		t.Fatalf("expected same session id, got %d and %d", id1, id2)
	}

	got, err := s.GetSession(id1, u.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Title != "second title" {
		t.Errorf("title = %q, want updated", got.Title)
	}
	if got.Cwd != "/tmp" {
		t.Errorf("cwd = %q, want preserved value from first upsert", got.Cwd)
	}
	if got.StartedAt != "2026-01-02T03:04:05Z" {
		t.Errorf("started_at = %q, want preserved", got.StartedAt)
	}
	if !got.IsFinal {
		t.Errorf("is_final should stick once set")
	}
}

func TestGetSessionIsolatedByUser(t *testing.T) {
	s := testStore(t)
	u1 := mustUser(t, s, "alice")
	u2 := mustUser(t, s, "bob")
	id, err := s.UpsertSession(SessionUpsert{UserID: u1.ID, Agent: "manual", ExternalSessionID: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSession(id, u2.ID); err != ErrNotFound {
		t.Errorf("expected ErrNotFound for other user, got %v", err)
	}
}

func TestMessageIdempotency(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	id, err := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "opencode", ExternalSessionID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	msgs := []Message{
		{Seq: 1, Role: "user", Content: "hello world", CreatedAt: "2026-01-01T00:00:00Z"},
		{Seq: 2, Role: "assistant", Content: "hi there", ToolName: nil},
	}
	stats, err := s.InsertMessages(id, msgs)
	if err != nil || stats.Inserted != 2 {
		t.Fatalf("first insert: %+v err=%v", stats, err)
	}
	// Re-insert same seqs: without external ids the stored row wins and the
	// drift is reported via Conflicted.
	dup := []Message{
		{Seq: 1, Role: "user", Content: "CHANGED CONTENT"},
		{Seq: 3, Role: "system", Content: "new one"},
	}
	stats, err = s.InsertMessages(id, dup)
	if err != nil || stats.Inserted != 1 || stats.Conflicted != 1 {
		t.Fatalf("second insert: %+v err=%v (want 1 inserted, 1 conflicted)", stats, err)
	}
	got, err := s.ListMessages(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("stored %d messages, want 3", len(got))
	}
	if got[0].Content != "hello world" {
		t.Errorf("seq 1 content = %q, want original", got[0].Content)
	}
	if got[2].Seq != 3 {
		t.Errorf("messages not ordered by seq")
	}
}

// opencode tool parts migrate from input (tool_call) to output (tool_result)
// with the same part id: the resend must update the stored row in place via
// external_message_id instead of being dropped by the seq conflict.
func TestInsertMessagesExternalIDUpdatesContent(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	id, err := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "opencode", ExternalSessionID: "s"})
	if err != nil {
		t.Fatal(err)
	}

	stats, err := s.InsertMessages(id, []Message{
		{Seq: 1, Role: "user", Content: "run tests", ExternalMessageID: strPtr("p1")},
		{Seq: 2, Role: "tool_call", Content: `{"cmd":"go test"}`, ToolName: strPtr("bash"), ExternalMessageID: strPtr("p2"), CreatedAt: "2026-01-01T00:00:00Z"},
	})
	if err != nil || stats.Inserted != 2 {
		t.Fatalf("first insert: %+v err=%v", stats, err)
	}

	stats, err = s.InsertMessages(id, []Message{
		{Seq: 1, Role: "user", Content: "run tests", ExternalMessageID: strPtr("p1")},
		{Seq: 2, Role: "tool_result", Content: "all tests passed", ToolName: strPtr("bash"), ExternalMessageID: strPtr("p2"), CreatedAt: "2026-01-01T00:00:09Z"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if stats.Updated != 2 || stats.Inserted != 0 || stats.Conflicted != 0 {
		t.Fatalf("migration batch: %+v, want 2 updated (matched by external id)", stats)
	}

	got, err := s.ListMessages(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("stored %d messages, want 2 (no duplicate rows)", len(got))
	}
	m := got[1]
	if m.Role != "tool_result" || m.Content != "all tests passed" || m.ToolName == nil || *m.ToolName != "bash" {
		t.Errorf("migrated row: %+v", m)
	}
	if m.Seq != 2 || m.CreatedAt != "2026-01-01T00:00:00Z" {
		t.Errorf("seq/created_at must stay as first stored: %d/%q", m.Seq, m.CreatedAt)
	}
}

// A part that was previously empty consumes no seq on first upload; once it
// materializes it shifts every later seq. The batch must neither duplicate
// the tail parts nor drop the new one: existing parts update in place by
// external_message_id and the new part is appended.
func TestInsertMessagesSeqDriftWithExternalID(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	id, err := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "opencode", ExternalSessionID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	// p3 was empty: parts p1, p2, p4, p5 got seqs 1..4.
	if _, err := s.InsertMessages(id, []Message{
		{Seq: 1, Role: "user", Content: "c1", ExternalMessageID: strPtr("p1")},
		{Seq: 2, Role: "assistant", Content: "c2", ExternalMessageID: strPtr("p2")},
		{Seq: 3, Role: "user", Content: "c4", ExternalMessageID: strPtr("p4")},
		{Seq: 4, Role: "assistant", Content: "c5", ExternalMessageID: strPtr("p5")},
	}); err != nil {
		t.Fatal(err)
	}

	// p3 materialized: now seqs are p1=1, p2=2, p3=3, p4=4, p5=5.
	stats, err := s.InsertMessages(id, []Message{
		{Seq: 1, Role: "user", Content: "c1", ExternalMessageID: strPtr("p1")},
		{Seq: 2, Role: "assistant", Content: "c2", ExternalMessageID: strPtr("p2")},
		{Seq: 3, Role: "tool_call", Content: "c3", ExternalMessageID: strPtr("p3")},
		{Seq: 4, Role: "user", Content: "c4", ExternalMessageID: strPtr("p4")},
		{Seq: 5, Role: "assistant", Content: "c5", ExternalMessageID: strPtr("p5")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if stats.Inserted != 1 || stats.Updated != 4 || stats.Conflicted != 0 {
		t.Fatalf("drift batch: %+v, want 1 appended + 4 matched (p1..p2, p4..p5)", stats)
	}

	got, err := s.ListMessages(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 {
		t.Fatalf("stored %d messages, want 5", len(got))
	}
	byExt := map[string]*Message{}
	for _, m := range got {
		byExt[*m.ExternalMessageID] = m
	}
	for _, want := range []struct{ ext, content string }{
		{"p1", "c1"}, {"p2", "c2"}, {"p3", "c3"}, {"p4", "c4"}, {"p5", "c5"},
	} {
		if m := byExt[want.ext]; m == nil || m.Content != want.content {
			t.Errorf("part %s: got %+v, want content %q", want.ext, m, want.content)
		}
	}
	// Re-sending the drifted batch changes nothing: every part resolves by
	// external_message_id, identical rows included.
	stats, err = s.InsertMessages(id, []Message{
		{Seq: 3, Role: "tool_call", Content: "c3", ExternalMessageID: strPtr("p3")},
		{Seq: 4, Role: "user", Content: "c4", ExternalMessageID: strPtr("p4")},
		{Seq: 5, Role: "assistant", Content: "c5", ExternalMessageID: strPtr("p5")},
	})
	if err != nil || stats.Inserted != 0 || stats.Updated != 3 || stats.Conflicted != 0 {
		t.Fatalf("converged batch: %+v err=%v", stats, err)
	}
	got2, _ := s.ListMessages(id)
	if len(got2) != 5 {
		t.Fatalf("re-send grew the session to %d rows", len(got2))
	}
}

// Without external_message_id, a same-seq same-content replay is a no-op and
// a same-seq different-content replay keeps the stored row (content-hash
// fallback) and reports the conflict instead of overwriting stored data.
func TestInsertMessagesHashFallback(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	id, err := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "zcode", ExternalSessionID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessages(id, []Message{
		{Seq: 1, Role: "user", Content: "original"},
		{Seq: 2, Role: "assistant", Content: "reply"},
	}); err != nil {
		t.Fatal(err)
	}

	stats, err := s.InsertMessages(id, []Message{
		{Seq: 1, Role: "user", Content: "original"}, // exact duplicate
		{Seq: 2, Role: "assistant", Content: "rewritten"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if stats.Inserted != 0 || stats.Updated != 0 || stats.Conflicted != 1 {
		t.Fatalf("fallback batch: %+v, want 1 conflicted", stats)
	}

	got, _ := s.ListMessages(id)
	if len(got) != 2 || got[1].Content != "reply" {
		t.Fatalf("stored rows must be untouched: %+v", got)
	}
}

// Same content re-sent under a different external id (id churn) must not
// create duplicate rows: the seq conflict with equal content is a duplicate.
func TestInsertMessagesEqualContentDifferentIDSkips(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	id, _ := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "kimi-code", ExternalSessionID: "s"})
	if _, err := s.InsertMessages(id, []Message{
		{Seq: 1, Role: "user", Content: "same", ExternalMessageID: strPtr("a")},
	}); err != nil {
		t.Fatal(err)
	}
	stats, err := s.InsertMessages(id, []Message{
		{Seq: 1, Role: "user", Content: "same", ExternalMessageID: strPtr("b")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if stats.Inserted != 0 || stats.Updated != 0 || stats.Conflicted != 0 {
		t.Fatalf("dup under new id: %+v, want all-zero", stats)
	}
	got, _ := s.ListMessages(id)
	if len(got) != 1 {
		t.Fatalf("stored %d rows, want 1", len(got))
	}
}

// The repo filter matches sessions whose repo appears only in git_links
// (multi-repo sessions, manual links), in addition to the sessions.repo_url
// main field; COUNT and rows agree; raw filter input is normalized too.
func TestRepoFilterMatchesGitLinks(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	other := mustUser(t, s, "bob")

	// s1: main repo a/r plus an extra repo reachable only via git_links.
	s1, _ := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "kimi-code", ExternalSessionID: "s1",
		RepoURL: "git@x:a/r.git", StartedAt: "2026-01-01T00:00:00Z"})
	s.AddGitLink(s1, "https://X.com/extra/r.git", "c1", nil, "manual")
	// s2: no main repo; the repo lives only in git_links.
	s2, _ := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "opencode", ExternalSessionID: "s2",
		StartedAt: "2026-02-01T00:00:00Z"})
	s.AddGitLink(s2, "git@x:only-link/r.git", "c2", nil, "manual")
	// s3: unrelated repo, must not leak into the results.
	s3, _ := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "zcode", ExternalSessionID: "s3",
		RepoURL: "git@x:other/r.git", StartedAt: "2026-03-01T00:00:00Z"})
	// Another user's session carrying the same repo: isolated out.
	s.UpsertSession(SessionUpsert{UserID: other.ID, Agent: "kimi-code", ExternalSessionID: "s4",
		RepoURL: "git@x:only-link/r.git", StartedAt: "2026-04-01T00:00:00Z"})

	cases := []struct {
		name   string
		f      SessionFilter
		wantID []int64
	}{
		{"main field still matches", SessionFilter{UserID: u.ID, Repo: "git@x:a/r.git"}, []int64{s1}},
		{"git_links repo of multi-repo session", SessionFilter{UserID: u.ID, Repo: "x.com/extra/r"}, []int64{s1}},
		{"repo only in git_links", SessionFilter{UserID: u.ID, Repo: "x/only-link/r"}, []int64{s2}},
		{"raw https filter normalized", SessionFilter{UserID: u.ID, Repo: "https://x.com/extra/r.git"}, []int64{s1}},
		{"no cross-repo leakage", SessionFilter{UserID: u.ID, Repo: "x/other/r"}, []int64{s3}},
		{"commit + git_links repo combo", SessionFilter{UserID: u.ID, Repo: "x/only-link/r", Commit: "c2"}, []int64{s2}},
		{"commit mismatch excludes", SessionFilter{UserID: u.ID, Repo: "x/only-link/r", Commit: "zz"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, total, err := s.ListSessions(tc.f)
			if err != nil {
				t.Fatal(err)
			}
			if total != len(tc.wantID) {
				t.Errorf("total = %d, want %d", total, len(tc.wantID))
			}
			if len(got) != len(tc.wantID) {
				t.Fatalf("got %d sessions, want %d", len(got), len(tc.wantID))
			}
			for i, sess := range got {
				if sess.ID != tc.wantID[i] {
					t.Errorf("result[%d].ID = %d, want %d", i, sess.ID, tc.wantID[i])
				}
			}
		})
	}
}

// Projects aggregate per repo: membership = sessions.repo_url OR git_links
// (deduped), empty repos excluded, ordered by last_activity desc,
// user-isolated.
func TestListProjects(t *testing.T) {
	s := testStore(t)
	u1 := mustUser(t, s, "alice")
	u2 := mustUser(t, s, "bob")

	// a/r: two sessions via the main field (one also carries a b/r link).
	s1, _ := s.UpsertSession(SessionUpsert{UserID: u1.ID, Agent: "kimi-code", ExternalSessionID: "p1",
		RepoURL: "x/a/r", StartedAt: "2026-01-01T00:00:00Z", Task: "t"})
	s.UpsertSession(SessionUpsert{UserID: u1.ID, Agent: "opencode", ExternalSessionID: "p2",
		RepoURL: "https://x/a/r.git", StartedAt: "2026-02-01T00:00:00Z"}) // same repo, different spelling
	s.AddGitLink(s1, "x/b/r", "c1", nil, "manual")
	// c/r: one session whose repo exists only in git_links.
	s3, _ := s.UpsertSession(SessionUpsert{UserID: u1.ID, Agent: "zcode", ExternalSessionID: "p3",
		StartedAt: "2026-03-01T00:00:00Z"})
	s.AddGitLink(s3, "git@x:c/r.git", "c2", nil, "manual")
	// No repo at all: excluded.
	s.UpsertSession(SessionUpsert{UserID: u1.ID, Agent: "manual", ExternalSessionID: "p4"})
	// Another user's a/r session: isolated out.
	s.UpsertSession(SessionUpsert{UserID: u2.ID, Agent: "kimi-code", ExternalSessionID: "p5",
		RepoURL: "x/a/r", StartedAt: "2026-04-01T00:00:00Z"})

	projects, err := s.ListProjects(u1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 3 {
		t.Fatalf("got %d projects, want 3: %+v", len(projects), projects)
	}
	byRepo := map[string]*Project{}
	for _, p := range projects {
		byRepo[p.RepoURL] = p
	}
	if p := byRepo["x/a/r"]; p == nil || p.SessionCount != 2 {
		t.Errorf("x/a/r project = %+v, want 2 sessions (main field, spellings folded)", p)
	}
	if p := byRepo["x/b/r"]; p == nil || p.SessionCount != 1 {
		t.Errorf("x/b/r project = %+v, want 1 session (git_links-only repo)", p)
	}
	if p := byRepo["x/c/r"]; p == nil || p.SessionCount != 1 {
		t.Errorf("x/c/r project = %+v, want 1 session (git_links-only repo)", p)
	}
	if _, ok := byRepo[""]; ok {
		t.Error("empty repo must not be listed")
	}
	// last_activity is the max updated_at of the group; ordering desc.
	for i := 1; i < len(projects); i++ {
		if projects[i-1].LastActivity < projects[i].LastActivity {
			t.Errorf("projects not ordered by last_activity desc: %+v", projects)
		}
	}
	if p := byRepo["x/a/r"]; p.LastActivity == "" {
		t.Error("last_activity must be set")
	}

	if got, _ := s.ListProjects(u2.ID); len(got) != 1 || got[0].RepoURL != "x/a/r" {
		t.Errorf("other user's projects = %+v, want only their own x/a/r", got)
	}
}

// sort=started_at + order=asc/desc reorder the list; invalid values fall
// back to the updated_at desc default.
func TestListSessionsSortOrder(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	// Distinct started_at; upserts happen in this order so updated_at and
	// id order run opposite to started_at.
	mk := func(ext, started string) int64 {
		id, _ := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "manual",
			ExternalSessionID: ext, StartedAt: started})
		return id
	}
	older := mk("old", "2026-01-01T00:00:00Z")
	mid := mk("mid", "2026-02-01T00:00:00Z")
	newer := mk("new", "2026-03-01T00:00:00Z")

	ids := func(f SessionFilter) []int64 {
		got, _, err := s.ListSessions(f)
		if err != nil {
			t.Fatal(err)
		}
		var out []int64
		for _, sess := range got {
			out = append(out, sess.ID)
		}
		return out
	}

	if got := ids(SessionFilter{UserID: u.ID, Sort: "started_at", Order: "asc"}); len(got) != 3 || got[0] != older || got[2] != newer {
		t.Errorf("started_at asc = %v, want [%d %d %d]", got, older, mid, newer)
	}
	if got := ids(SessionFilter{UserID: u.ID, Sort: "started_at", Order: "desc"}); len(got) != 3 || got[0] != newer || got[2] != older {
		t.Errorf("started_at desc = %v, want [%d %d %d]", got, newer, mid, older)
	}
	// Invalid values fall back to the default (updated_at desc).
	def := ids(SessionFilter{UserID: u.ID})
	bad := ids(SessionFilter{UserID: u.ID, Sort: "bogus", Order: "sideways"})
	if len(def) != len(bad) {
		t.Fatalf("fallback length mismatch: %v vs %v", def, bad)
	}
	for i := range def {
		if def[i] != bad[i] {
			t.Errorf("invalid sort/order must fall back to default: %v vs %v", def, bad)
		}
	}
}

// The list rows carry the most recent git_links commit of each session.
func TestListSessionsLatestCommit(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	s1, _ := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "kimi-code", ExternalSessionID: "lc1"})
	s2, _ := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "opencode", ExternalSessionID: "lc2"})

	// Same created_at second for both links: newest wins by id (insertion).
	s.AddGitLink(s1, "x/a", "aaaa111", nil, "auto")
	s.AddGitLink(s1, "x/a", "bbbb222", nil, "auto")

	got, _, err := s.ListSessions(SessionFilter{UserID: u.ID})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[int64]*Session{}
	for _, sess := range got {
		byID[sess.ID] = sess
	}
	if byID[s1].LatestCommit != "bbbb222" {
		t.Errorf("s1 latest_commit = %q, want most recent link", byID[s1].LatestCommit)
	}
	if byID[s2].LatestCommit != "" {
		t.Errorf("s2 latest_commit = %q, want empty without links", byID[s2].LatestCommit)
	}
}

// FTS snippets: up to 3 excerpts per session ordered by seq, hit wrapped in
// \x01/\x02 markers; none attached without a query; raw content (incl. HTML
// metacharacters) passes through untouched — escaping is the frontend's job.
func TestListSessionsSnippets(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	s1, _ := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "kimi-code", ExternalSessionID: "sn1"})
	s2, _ := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "opencode", ExternalSessionID: "sn2"})
	s.InsertMessages(s1, []Message{
		{Seq: 1, Role: "user", Content: "unrelated opener"},
		{Seq: 2, Role: "assistant", Content: "needle <script>alert(1)</script> first"},
		{Seq: 3, Role: "user", Content: "needle second hit here"},
		{Seq: 4, Role: "assistant", Content: "needle third hit"},
		{Seq: 5, Role: "user", Content: "needle fourth hit must be dropped"},
	})
	s.InsertMessages(s2, []Message{{Seq: 1, Role: "user", Content: "nothing relevant"}})

	got, _, err := s.ListSessions(SessionFilter{UserID: u.ID, Query: "needle"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != s1 {
		t.Fatalf("only the matching session should be listed: %+v", got)
	}
	sn := got[0].Snippets
	if len(sn) != 3 {
		t.Fatalf("got %d snippets, want 3 (capped)", len(sn))
	}
	for i, want := range []int64{2, 3, 4} {
		if sn[i].Seq != want {
			t.Errorf("snippet[%d].seq = %d, want %d (ascending)", i, sn[i].Seq, want)
		}
		if !strings.Contains(sn[i].Text, "needle") {
			t.Errorf("snippet[%d] lost the hit: %q", i, sn[i].Text)
		}
		if !strings.Contains(sn[i].Text, "\x01needle\x02") && !strings.Contains(sn[i].Text, "\x01needle") {
			t.Errorf("snippet[%d] missing start marker: %q", i, sn[i].Text)
		}
	}
	// Markers are control chars — the frontend substitutes fixed literals,
	// so no markup can ride in through content (here: a <script> tag that
	// must survive verbatim — snippet() may truncate, but never escape —
	// and be escaped client-side).
	if !strings.Contains(sn[0].Text, "<script") || strings.Contains(sn[0].Text, "&lt;") || strings.Contains(sn[0].Text, "<mark>") {
		t.Errorf("snippet must carry raw content without HTML decoration: %q", sn[0].Text)
	}

	// No query → no snippet work at all.
	got, _, err = s.ListSessions(SessionFilter{UserID: u.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, sess := range got {
		if sess.Snippets != nil {
			t.Errorf("session %d got snippets without a query", sess.ID)
		}
	}
}

// Queries shorter than 3 runes cannot hit the trigram index; they degrade
// to a LIKE substring scan (with pagination-correct totals) and get Go-side
// snippets with the same markers as the FTS path.
func TestFTSShortQueryFallback(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	mk := func(ext, content string) int64 {
		id, _ := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "zcode", ExternalSessionID: ext,
			StartedAt: "2026-01-01T00:00:00Z"})
		s.InsertMessages(id, []Message{{Seq: 1, Role: "user", Content: content}})
		return id
	}
	s1 := mk("q1", "数据库连接池配置错误，请修复")
	mk("q2", "完全无关的内容")
	mk("q3", "先看连接数再查超时")

	// 2-rune Chinese word: found via LIKE, total correct, snippet marked.
	got, total, err := s.ListSessions(SessionFilter{UserID: u.ID, Query: "连接"})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(got) != 2 {
		t.Fatalf("short query: total=%d rows=%d, want 2/2", total, len(got))
	}
	var first *Session
	for _, sess := range got {
		if sess.ID == s1 {
			first = sess
		}
	}
	if first == nil {
		t.Fatalf("session with the hit not returned: %+v", got)
	}
	if len(first.Snippets) != 1 || !strings.Contains(first.Snippets[0].Text, "\x01连接\x02") {
		t.Fatalf("short-query snippet missing markers: %+v", first.Snippets)
	}
	if first.Snippets[0].Seq != 1 {
		t.Errorf("snippet seq = %d, want 1", first.Snippets[0].Seq)
	}

	// Pagination stays correct on the LIKE path.
	got, total, err = s.ListSessions(SessionFilter{UserID: u.ID, Query: "连接", Limit: 1, Offset: 1})
	if err != nil || total != 2 || len(got) != 1 {
		t.Fatalf("paged short query: total=%d rows=%d err=%v", total, len(got), err)
	}

	// ASCII case folding mirrors SQL LIKE: "OO" finds "pool".
	mk("q4", "tune the connection Pool size")
	if _, total, _ := s.ListSessions(SessionFilter{UserID: u.ID, Query: "ool"}); total != 1 {
		t.Errorf("case-insensitive short query: total=%d, want 1", total)
	}

	// Query containing LIKE wildcards matches literally (escapeLike).
	mk("q5", "progress stands at 100 pct")
	if _, total, _ := s.ListSessions(SessionFilter{UserID: u.ID, Query: "0 p"}); total != 1 {
		t.Errorf("wildcard-bearing short query: total=%d, want 1 (literal match)", total)
	}

	// 3 runes and above still ride the FTS path.
	if _, total, _ := s.ListSessions(SessionFilter{UserID: u.ID, Query: "连接池"}); total != 1 {
		t.Errorf("3-rune query must stay on FTS: total=%d, want 1", total)
	}
}

// The LIKE-path excerpt builder marks the hit and clamps to rune boundaries.
func TestLikeSnippet(t *testing.T) {
	if text, ok := likeSnippet("数据库连接池配置错误", "连接"); !ok ||
		!strings.Contains(text, "\x01连接\x02") || strings.Contains(text, "<") {
		t.Fatalf("chinese hit: %q ok=%v", text, ok)
	}
	// Case-insensitive ASCII match; the exact-case occurrence wins and the
	// original casing is what gets marked.
	if text, ok := likeSnippet("fix the Pool overflow", "pool"); !ok || !strings.Contains(text, "\x01Pool\x02") {
		t.Fatalf("ascii fold: %q ok=%v", text, ok)
	}
	// No hit → no snippet.
	if _, ok := likeSnippet("nothing here", "needle"); ok {
		t.Error("unmatched content must not produce a snippet")
	}
	// Long content gets a bounded excerpt with ellipses, hit centered.
	long := strings.Repeat("前文", 60) + "needle" + strings.Repeat("后文", 60)
	text, ok := likeSnippet(long, "needle")
	if !ok || !strings.HasPrefix(text, "…") || !strings.HasSuffix(text, "…") || !strings.Contains(text, "\x01needle\x02") {
		t.Fatalf("bounded excerpt wrong: ok=%v %q", ok, text)
	}
	if n := strings.Count(text, "\x01"); n != 1 {
		t.Errorf("marker count = %d, want 1", n)
	}
}

// List rows carry the per-session message count.
func TestListSessionsMessageCount(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	empty, _ := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "manual", ExternalSessionID: "e"})
	busy, _ := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "manual", ExternalSessionID: "b"})
	s.InsertMessages(busy, []Message{
		{Seq: 1, Role: "user", Content: "a"},
		{Seq: 2, Role: "assistant", Content: "b"},
		{Seq: 5, Role: "user", Content: "c"},
	})
	got, _, err := s.ListSessions(SessionFilter{UserID: u.ID})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[int64]*Session{}
	for _, sess := range got {
		byID[sess.ID] = sess
	}
	if byID[empty].MessageCount != 0 {
		t.Errorf("empty session count = %d, want 0", byID[empty].MessageCount)
	}
	if byID[busy].MessageCount != 3 {
		t.Errorf("busy session count = %d, want 3", byID[busy].MessageCount)
	}
}

// Backwards transcript paging: beforeSeq is an exclusive upper bound, the
// window is newest-first internally and delivered ascending.
func TestListMessagesBefore(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	id, _ := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "manual", ExternalSessionID: "s"})
	var msgs []Message
	for i := 1; i <= 10; i++ {
		msgs = append(msgs, Message{Seq: int64(i), Role: "user", Content: "m"})
	}
	if _, err := s.InsertMessages(id, msgs); err != nil {
		t.Fatal(err)
	}

	seqs := func(ms []*Message) []int64 {
		var out []int64
		for _, m := range ms {
			out = append(out, m.Seq)
		}
		return out
	}

	// Latest window, no upper bound.
	got, err := s.ListMessagesBefore(id, 0, 4)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(seqs(got)) != "[7 8 9 10]" {
		t.Errorf("latest window = %v, want [7 8 9 10]", seqs(got))
	}
	// Load earlier below seq 7.
	got, err = s.ListMessagesBefore(id, 7, 4)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(seqs(got)) != "[3 4 5 6]" {
		t.Errorf("earlier window = %v, want [3 4 5 6]", seqs(got))
	}
	// Short tail near the beginning.
	got, err = s.ListMessagesBefore(id, 3, 4)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(seqs(got)) != "[1 2]" {
		t.Errorf("tail window = %v, want [1 2]", seqs(got))
	}
	// Everything, limit above total.
	got, err = s.ListMessagesBefore(id, 0, 100)
	if err != nil || len(got) != 10 {
		t.Errorf("full window: n=%d err=%v", len(got), err)
	}
}

// Deleting a session cascades to messages and links (FTS stays in sync via
// triggers); ownership is enforced; prune removes only old-enough sessions
// of the calling user and reports the count.
func TestDeleteAndPruneSessions(t *testing.T) {
	s := testStore(t)
	u1 := mustUser(t, s, "alice")
	u2 := mustUser(t, s, "bob")

	mk := func(u int64, ext, updated string) int64 {
		id, _ := s.UpsertSession(SessionUpsert{UserID: u, Agent: "manual", ExternalSessionID: ext})
		// Force a known updated_at (ingest rewrites it each upsert).
		s.db.Exec(`UPDATE sessions SET updated_at = ? WHERE id = ?`, updated, id)
		return id
	}
	old1 := mk(u1.ID, "old1", "2026-01-01T00:00:00Z")
	old2 := mk(u1.ID, "old2", "2026-02-01T00:00:00Z")
	keep := mk(u1.ID, "keep", "2026-06-01T00:00:00Z")
	otherUser := mk(u2.ID, "old3", "2026-01-15T00:00:00Z")
	_ = otherUser

	for _, id := range []int64{old1, old2, keep} {
		s.InsertMessages(id, []Message{{Seq: 1, Role: "user", Content: "cascade me"}})
		s.AddGitLink(id, "x/p/r", "abc123", nil, "manual")
	}

	// Ownership: another user's delete is ErrNotFound.
	if err := s.DeleteSession(old1, u2.ID); err != ErrNotFound {
		t.Fatalf("cross-user delete: %v, want ErrNotFound", err)
	}
	if err := s.DeleteSession(old1, u1.ID); err != nil {
		t.Fatal(err)
	}
	// Cascade: messages and links gone (and re-deleting is not-found).
	if msgs, _ := s.ListMessages(old1); len(msgs) != 0 {
		t.Errorf("messages survived delete: %d", len(msgs))
	}
	if links, _ := s.ListGitLinks(old1); len(links) != 0 {
		t.Errorf("links survived delete: %d", len(links))
	}
	if err := s.DeleteSession(old1, u1.ID); err != ErrNotFound {
		t.Errorf("re-delete: %v, want ErrNotFound", err)
	}

	// Prune: only u1's sessions older than the cutoff go.
	n, err := s.PruneSessions(u1.ID, "2026-03-01T00:00:00Z")
	if err != nil || n != 1 {
		t.Fatalf("prune: n=%d err=%v, want 1 (old2)", n, err)
	}
	if _, err := s.GetSession(old2, u1.ID); err != ErrNotFound {
		t.Errorf("old2 should be pruned: %v", err)
	}
	if _, err := s.GetSession(keep, u1.ID); err != nil {
		t.Errorf("recent session must survive: %v", err)
	}
	if _, err := s.GetSession(otherUser, u2.ID); err != nil {
		t.Errorf("other user's old session must survive: %v", err)
	}
	// FTS no longer matches the pruned content.
	_, total, _ := s.ListSessions(SessionFilter{UserID: u1.ID, Query: "cascade"})
	if total != 1 { // only `keep`
		t.Errorf("FTS rows after prune: total=%d, want 1", total)
	}
}

// The token touch is throttled: last_used_at moves at most once per minute;
// concurrent double-touches stay harmless.
func TestTouchAPITokenThrottled(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	tok, err := s.CreateAPIToken(u.ID, "t", "hash-x")
	if err != nil {
		t.Fatal(err)
	}

	// First touch: NULL → set.
	if err := s.TouchAPIToken(tok.ID); err != nil {
		t.Fatal(err)
	}
	first, _ := s.GetAPITokenByHash("hash-x")
	if first.LastUsedAt == nil {
		t.Fatal("first touch did not set last_used_at")
	}

	// Immediate second touch: throttled away.
	if err := s.TouchAPIToken(tok.ID); err != nil {
		t.Fatal(err)
	}
	second, _ := s.GetAPITokenByHash("hash-x")
	if *second.LastUsedAt != *first.LastUsedAt {
		t.Fatalf("unthrottled touch moved last_used_at: %q → %q", *first.LastUsedAt, *second.LastUsedAt)
	}

	// Backdate past the threshold: the next touch refreshes.
	old := time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339)
	if _, err := s.db.Exec(`UPDATE api_tokens SET last_used_at = ? WHERE id = ?`, old, tok.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchAPIToken(tok.ID); err != nil {
		t.Fatal(err)
	}
	third, _ := s.GetAPITokenByHash("hash-x")
	if *third.LastUsedAt == old {
		t.Fatal("stale last_used_at was not refreshed")
	}
}

// Read-only tokens are created with the flag and round-trip through the
// store.
func TestCreateAPITokenReadOnly(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	ro, err := s.CreateAPITokenFlag(u.ID, "ro", "hash-ro", true)
	if err != nil || !ro.ReadOnly {
		t.Fatalf("create read-only: %+v err=%v", ro, err)
	}
	rw, err := s.CreateAPIToken(u.ID, "rw", "hash-rw")
	if err != nil || rw.ReadOnly {
		t.Fatalf("create default: %+v err=%v", rw, err)
	}
	got, _ := s.GetAPITokenByHash("hash-ro")
	if !got.ReadOnly {
		t.Error("read-only flag lost on read path")
	}
	list, _ := s.ListAPITokens(u.ID)
	flags := map[string]bool{}
	for _, t2 := range list {
		flags[t2.TokenHash] = t2.ReadOnly
	}
	if !flags["hash-ro"] || flags["hash-rw"] {
		t.Errorf("list read_only flags wrong: %+v", flags)
	}
}

func TestIngestAtomicAndIdempotent(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	in := IngestInput{
		Session: SessionUpsert{UserID: u.ID, Agent: "kimi-code", ExternalSessionID: "s1", Title: "t"},
		Links: []LinkInput{
			{RepoURL: "git@x:a/r.git", CommitHash: "abc123"},
			{RepoURL: "git@x:a/r.git", CommitHash: "def456"},
		},
		Messages: []Message{{Seq: 1, Role: "user", Content: "m1"}},
	}
	sid, stats, err := s.Ingest(context.Background(), in)
	if err != nil || stats.Inserted != 1 {
		t.Fatalf("ingest: %+v err=%v", stats, err)
	}
	// Same batch again: no new messages, no duplicate links.
	in.Messages = []Message{{Seq: 1, Role: "user", Content: "m1"}}
	sid2, stats, err := s.Ingest(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if sid2 != sid || stats.Inserted != 0 {
		t.Fatalf("re-ingest: sid=%d/%d inserted=%d, want same id and 0", sid, sid2, stats.Inserted)
	}
	links, err := s.ListGitLinks(sid)
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 2 {
		t.Fatalf("got %d links, want 2", len(links))
	}
	for _, l := range links {
		if l.CreatedBy != "auto" {
			t.Errorf("link created_by = %q, want auto", l.CreatedBy)
		}
	}
}

// Ingest accepts commit-less links: they mark logical-project membership
// (marker-file association) with created_by 'auto', idempotently.
func TestIngestCommitlessProjectLink(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	in := IngestInput{
		Session:  SessionUpsert{UserID: u.ID, Agent: "opencode", ExternalSessionID: "s1"},
		Links:    []LinkInput{{RepoURL: "git@X.com:mono/main.git"}},
		Messages: []Message{{Seq: 1, Role: "user", Content: "m1"}},
	}
	sid, _, err := s.Ingest(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	links, err := s.ListGitLinks(sid)
	if err != nil || len(links) != 1 {
		t.Fatalf("links = %+v err=%v", links, err)
	}
	if links[0].RepoURL != "x.com/mono/main" || links[0].CommitHash != "" || links[0].CreatedBy != "auto" {
		t.Errorf("link = %+v, want normalized repo, empty hash, auto", links[0])
	}
	// Re-ingest stays idempotent.
	if _, _, err := s.Ingest(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if links, _ := s.ListGitLinks(sid); len(links) != 1 {
		t.Fatalf("after re-ingest: %d links, want 1", len(links))
	}
	// The session counts toward the project.
	projects, err := s.ListProjects(u.ID)
	if err != nil || len(projects) != 1 || projects[0].RepoURL != "x.com/mono/main" {
		t.Fatalf("projects = %+v err=%v", projects, err)
	}
}

func TestGitLinkDedupAndOwnership(t *testing.T) {
	s := testStore(t)
	u1 := mustUser(t, s, "alice")
	u2 := mustUser(t, s, "bob")
	sid, err := s.UpsertSession(SessionUpsert{UserID: u1.ID, Agent: "manual", ExternalSessionID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	_, created, err := s.AddGitLink(sid, "git@x:a/r.git", "abc123", strPtr("note"), "manual")
	if err != nil || !created {
		t.Fatalf("add link: created=%v err=%v", created, err)
	}
	link2, created, err := s.AddGitLink(sid, "git@x:a/r.git", "abc123", nil, "manual")
	if err != nil || created || link2.ID == 0 {
		t.Fatalf("duplicate add: created=%v err=%v", created, err)
	}
	if *link2.Note != "note" {
		t.Errorf("duplicate add should keep original note")
	}

	if err := s.DeleteGitLink(link2.ID, u2.ID); err != ErrNotFound {
		t.Errorf("other user delete: want ErrNotFound, got %v", err)
	}
	if err := s.DeleteGitLink(link2.ID, u1.ID); err != nil {
		t.Errorf("owner delete: %v", err)
	}
	if err := s.DeleteGitLink(link2.ID, u1.ID); err != ErrNotFound {
		t.Errorf("second delete: want ErrNotFound, got %v", err)
	}
}

func TestListSessionsFilters(t *testing.T) {
	s := testStore(t)
	u1 := mustUser(t, s, "alice")
	u2 := mustUser(t, s, "bob")

	s1, _ := s.UpsertSession(SessionUpsert{UserID: u1.ID, Agent: "kimi-code", ExternalSessionID: "s1",
		RepoURL: "git@x:a/r.git", StartedAt: "2026-01-01T00:00:00Z", Task: "payment"})
	s2, _ := s.UpsertSession(SessionUpsert{UserID: u1.ID, Agent: "opencode", ExternalSessionID: "s2",
		RepoURL: "git@x:b/r.git", StartedAt: "2026-02-01T00:00:00Z"})
	s3, _ := s.UpsertSession(SessionUpsert{UserID: u2.ID, Agent: "kimi-code", ExternalSessionID: "s1",
		RepoURL: "git@x:a/r.git", Task: "payment"})
	_ = s3
	s4, _ := s.UpsertSession(SessionUpsert{UserID: u1.ID, Agent: "zcode", ExternalSessionID: "s4",
		Task: "payment", StartedAt: "2026-02-15T00:00:00Z"})
	s.InsertMessages(s1, []Message{{Seq: 1, Role: "user", Content: "fix the database pool overflow"}})
	s.InsertMessages(s2, []Message{{Seq: 1, Role: "user", Content: "unrelated topic"}})
	s.AddGitLink(s1, "git@x:a/r.git", "abc123def", nil, "auto")
	s.AddGitLink(s1, "git@x:a/r.git", "abd999", nil, "auto")

	cases := []struct {
		name   string
		f      SessionFilter
		wantID []int64
	}{
		{"user isolation", SessionFilter{UserID: u1.ID}, []int64{s4, s2, s1}},
		{"task", SessionFilter{UserID: u1.ID, Task: "payment"}, []int64{s4, s1}},
		{"task no match", SessionFilter{UserID: u1.ID, Task: "nope"}, nil},
		{"repo", SessionFilter{UserID: u1.ID, Repo: "git@x:a/r.git"}, []int64{s1}},
		{"agent", SessionFilter{UserID: u1.ID, Agent: "kimi-code"}, []int64{s1}},
		{"commit prefix", SessionFilter{UserID: u1.ID, Commit: "abc"}, []int64{s1}},
		{"commit exact-ish prefix", SessionFilter{UserID: u1.ID, Commit: "abc123d"}, []int64{s1}},
		{"commit no match", SessionFilter{UserID: u1.ID, Commit: "zzz"}, nil},
		{"fts", SessionFilter{UserID: u1.ID, Query: "pool"}, []int64{s1}},
		{"fts no match", SessionFilter{UserID: u1.ID, Query: "nonexistentterm"}, nil},
		{"time range", SessionFilter{UserID: u1.ID, From: "2026-01-15T00:00:00Z", To: "2026-03-01T00:00:00Z"}, []int64{s4, s2}},
		{"from only", SessionFilter{UserID: u1.ID, From: "2025-12-01T00:00:00Z"}, []int64{s4, s2, s1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, total, err := s.ListSessions(tc.f)
			if err != nil {
				t.Fatal(err)
			}
			if total != len(tc.wantID) {
				t.Errorf("total = %d, want %d", total, len(tc.wantID))
			}
			if len(got) != len(tc.wantID) {
				t.Fatalf("got %d sessions, want %d", len(got), len(tc.wantID))
			}
			for i, sess := range got {
				if sess.ID != tc.wantID[i] {
					t.Errorf("result[%d].ID = %d, want %d", i, sess.ID, tc.wantID[i])
				}
			}
		})
	}
}

func TestListSessionsPagination(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	for i := 0; i < 5; i++ {
		s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "manual",
			ExternalSessionID: "s" + string(rune('0'+i)), StartedAt: "2026-01-01T00:00:00Z"})
	}
	got, total, err := s.ListSessions(SessionFilter{UserID: u.ID, Limit: 2})
	if err != nil || total != 5 {
		t.Fatalf("total=%d err=%v, want 5", total, err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d, want 2", len(got))
	}
	got2, _, err := s.ListSessions(SessionFilter{UserID: u.ID, Limit: 2, Offset: 4})
	if err != nil {
		t.Fatal(err)
	}
	if len(got2) != 1 {
		t.Fatalf("offset page: got %d, want 1", len(got2))
	}
	if got2[0].ID == got[0].ID {
		t.Errorf("pages should not overlap")
	}
}

func TestFTSSearchChinese(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	s1, _ := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "zcode", ExternalSessionID: "s1"})
	s2, _ := s.UpsertSession(SessionUpsert{UserID: u.ID, Agent: "zcode", ExternalSessionID: "s2"})
	s.InsertMessages(s1, []Message{{Seq: 1, Role: "user", Content: "数据库连接池配置错误，请修复"}})
	s.InsertMessages(s2, []Message{{Seq: 1, Role: "user", Content: "完全无关的内容"}})

	got, total, err := s.ListSessions(SessionFilter{UserID: u.ID, Query: "连接池"})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(got) != 1 || got[0].ID != s1 {
		t.Fatalf("FTS match: total=%d got=%v, want only session %d", total, got, s1)
	}
	_, total, _ = s.ListSessions(SessionFilter{UserID: u.ID, Query: "不存在的短语"})
	if total != 0 {
		t.Errorf("no-match query returned %d", total)
	}
}

func TestAPITokenLifecycle(t *testing.T) {
	s := testStore(t)
	u1 := mustUser(t, s, "alice")
	u2 := mustUser(t, s, "bob")

	tok, err := s.CreateAPIToken(u1.ID, "ci", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAPIToken(u1.ID, "dup", "hash-1"); err == nil {
		t.Fatalf("duplicate token hash accepted")
	}
	got, err := s.GetAPITokenByHash("hash-1")
	if err != nil || got.UserID != u1.ID || got.Name != "ci" || tok.ID != got.ID {
		t.Fatalf("get by hash: %+v err=%v", got, err)
	}
	if err := s.TouchAPIToken(got.ID); err != nil {
		t.Fatal(err)
	}
	after, _ := s.GetAPITokenByHash("hash-1")
	if after.LastUsedAt == nil {
		t.Errorf("last_used_at not set after touch")
	}
	list, err := s.ListAPITokens(u1.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %v %d", err, len(list))
	}
	if err := s.DeleteAPIToken(u2.ID, got.ID); err != ErrNotFound {
		t.Errorf("other user delete: want ErrNotFound, got %v", err)
	}
	if err := s.DeleteAPIToken(u1.ID, got.ID); err != nil {
		t.Errorf("delete: %v", err)
	}
	if _, err := s.GetAPITokenByHash("hash-1"); err != ErrNotFound {
		t.Errorf("token should be gone, got %v", err)
	}
}

func TestTimestampsNormalizedToUTC(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	sid, _, err := s.Ingest(context.Background(), IngestInput{
		Session:  SessionUpsert{UserID: u.ID, Agent: "manual", ExternalSessionID: "s", StartedAt: "2026-06-01T08:00:00+08:00"},
		Messages: []Message{{Seq: 1, Role: "user", Content: "x", CreatedAt: "2026-06-01T08:00:00+08:00"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sess, _ := s.GetSession(sid, u.ID)
	if sess.StartedAt != "2026-06-01T00:00:00Z" {
		t.Errorf("started_at = %q, want normalized UTC", sess.StartedAt)
	}
	msgs, _ := s.ListMessages(sid)
	if msgs[0].CreatedAt != "2026-06-01T00:00:00Z" {
		t.Errorf("message created_at = %q, want normalized UTC", msgs[0].CreatedAt)
	}
	// UTC-normalized bounds must behave consistently with offset input.
	_, total, err := s.ListSessions(SessionFilter{UserID: u.ID, From: "2026-06-01T00:00:00Z", To: "2026-06-01T00:00:00Z"})
	if err != nil || total != 1 {
		t.Fatalf("time filter on normalized ts: total=%d err=%v", total, err)
	}
}

// SetSessionTask is the manual side of task grouping: set, change and clear
// a session's task label; ownership is enforced.
func TestSetSessionTask(t *testing.T) {
	s := testStore(t)
	u1 := mustUser(t, s, "alice")
	u2 := mustUser(t, s, "bob")
	sid, err := s.UpsertSession(SessionUpsert{UserID: u1.ID, Agent: "kimi-code", ExternalSessionID: "s"})
	if err != nil {
		t.Fatal(err)
	}

	if err := s.SetSessionTask(sid, u1.ID, "payment"); err != nil {
		t.Fatal(err)
	}
	sess, _ := s.GetSession(sid, u1.ID)
	if sess.Task != "payment" {
		t.Errorf("task = %q, want payment", sess.Task)
	}
	// Clearing with "" works (unlike ingest upsert, where empty never
	// overwrites).
	if err := s.SetSessionTask(sid, u1.ID, ""); err != nil {
		t.Fatal(err)
	}
	sess, _ = s.GetSession(sid, u1.ID)
	if sess.Task != "" {
		t.Errorf("task = %q, want cleared", sess.Task)
	}
	if err := s.SetSessionTask(sid, u2.ID, "x"); err != ErrNotFound {
		t.Errorf("other user's session: want ErrNotFound, got %v", err)
	}
	if err := s.SetSessionTask(999999, u1.ID, "x"); err != ErrNotFound {
		t.Errorf("missing session: want ErrNotFound, got %v", err)
	}
}

// RenameTask relabels every session of the user carrying `from` (empty `to`
// dissolves the group), reports the affected row count and leaves other
// users' groups untouched; a missing `from` is a 0-row no-op.
func TestRenameTask(t *testing.T) {
	s := testStore(t)
	u1 := mustUser(t, s, "alice")
	u2 := mustUser(t, s, "bob")
	mk := func(u int64, ext, task string) int64 {
		id, err := s.UpsertSession(SessionUpsert{UserID: u, Agent: "kimi-code", ExternalSessionID: ext, Task: task})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	a1 := mk(u1.ID, "a1", "t1")
	a2 := mk(u1.ID, "a2", "t1")
	a3 := mk(u1.ID, "a3", "t2")
	b1 := mk(u2.ID, "b1", "t1")

	taskOf := func(id int64) string {
		sess, err := s.GetSession(id, u1.ID)
		if err != nil {
			t.Fatal(err)
		}
		return sess.Task
	}

	// Rename merges the two groups into one.
	n, err := s.RenameTask(u1.ID, "t1", "t2")
	if err != nil || n != 2 {
		t.Fatalf("rename: n=%d err=%v, want 2", n, err)
	}
	for _, id := range []int64{a1, a2, a3} {
		if got := taskOf(id); got != "t2" {
			t.Errorf("session %d task = %q, want t2", id, got)
		}
	}
	// Other users' data is isolated.
	if got, _ := s.GetSession(b1, u2.ID); got.Task != "t1" {
		t.Errorf("bob's task = %q, want untouched t1", got.Task)
	}
	// Dissolve with to="": the whole group loses its label.
	n, err = s.RenameTask(u1.ID, "t2", "")
	if err != nil || n != 3 {
		t.Fatalf("dissolve: n=%d err=%v, want 3", n, err)
	}
	for _, id := range []int64{a1, a2, a3} {
		if got := taskOf(id); got != "" {
			t.Errorf("session %d task = %q, want cleared", id, got)
		}
	}
	// Missing label: 0 rows, no error.
	if n, err = s.RenameTask(u1.ID, "missing", "x"); err != nil || n != 0 {
		t.Errorf("missing label: n=%d err=%v, want 0", n, err)
	}
}

// SetSessionTitle sets and clears a session's title; ownership is enforced.
func TestSetSessionTitle(t *testing.T) {
	s := testStore(t)
	u1 := mustUser(t, s, "alice")
	u2 := mustUser(t, s, "bob")
	sid, err := s.UpsertSession(SessionUpsert{UserID: u1.ID, Agent: "kimi-code", ExternalSessionID: "s", Title: "original"})
	if err != nil {
		t.Fatal(err)
	}

	if err := s.SetSessionTitle(sid, u1.ID, "renamed"); err != nil {
		t.Fatal(err)
	}
	sess, _ := s.GetSession(sid, u1.ID)
	if sess.Title != "renamed" {
		t.Errorf("title = %q, want renamed", sess.Title)
	}
	// Clearing with "" is allowed (unlike ingest upsert, where empty never
	// overwrites).
	if err := s.SetSessionTitle(sid, u1.ID, ""); err != nil {
		t.Fatal(err)
	}
	sess, _ = s.GetSession(sid, u1.ID)
	if sess.Title != "" {
		t.Errorf("title = %q, want cleared", sess.Title)
	}
	if err := s.SetSessionTitle(sid, u2.ID, "x"); err != ErrNotFound {
		t.Errorf("other user's session: want ErrNotFound, got %v", err)
	}
	if err := s.SetSessionTitle(999999, u1.ID, "x"); err != ErrNotFound {
		t.Errorf("missing session: want ErrNotFound, got %v", err)
	}
}

// The list view carries TaskCount (sessions sharing the label) so the UI can
// show group size on every row; empty-task sessions report 0.
func TestListSessionsTaskCount(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	for _, seed := range []struct{ ext, task string }{
		{"s1", "payment"}, {"s2", "payment"}, {"s3", "other"}, {"s4", ""},
	} {
		if _, err := s.UpsertSession(SessionUpsert{
			UserID: u.ID, Agent: "kimi-code", ExternalSessionID: seed.ext, Task: seed.task,
			StartedAt: "2026-01-01T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	got, total, err := s.ListSessions(SessionFilter{UserID: u.ID})
	if err != nil || total != 4 {
		t.Fatalf("total=%d err=%v", total, err)
	}
	byExt := map[string]*Session{}
	for _, sess := range got {
		byExt[sess.ExternalSessionID] = sess
	}
	if n := byExt["s1"].TaskCount; n != 2 {
		t.Errorf("s1 TaskCount = %d, want 2", n)
	}
	if n := byExt["s3"].TaskCount; n != 1 {
		t.Errorf("s3 TaskCount = %d, want 1 (itself)", n)
	}
	if n := byExt["s4"].TaskCount; n != 0 {
		t.Errorf("s4 TaskCount = %d, want 0 (no task)", n)
	}
}

// A manual link without a commit hash means "this session belongs to the
// project" (never-committed subprocess work): it counts for project
// membership and the repo filter, but yields no LatestCommit and never
// shadows a real commit.
func TestProjectOnlyLink(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	sid, err := s.UpsertSession(SessionUpsert{
		UserID: u.ID, Agent: "opencode", ExternalSessionID: "s", StartedAt: "2026-01-01T00:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AddGitLink(sid, "git@x.com:a/r.git", "", nil, "manual"); err != nil {
		t.Fatal(err)
	}

	projects, err := s.ListProjects(u.ID)
	if err != nil || len(projects) != 1 || projects[0].RepoURL != "x.com/a/r" {
		t.Fatalf("projects = %+v err=%v, want the linked repo", projects, err)
	}
	got, total, err := s.ListSessions(SessionFilter{UserID: u.ID, Repo: "x.com/a/r"})
	if err != nil || total != 1 || len(got) != 1 {
		t.Fatalf("repo filter: total=%d rows=%d err=%v", total, len(got), err)
	}
	if got[0].LatestCommit != "" {
		t.Errorf("LatestCommit = %q, want empty for a project-only link", got[0].LatestCommit)
	}
	// A real commit added later becomes LatestCommit; the project-only row
	// must not shadow it.
	if _, _, err := s.AddGitLink(sid, "x.com/a/r", "abc123", nil, "auto"); err != nil {
		t.Fatal(err)
	}
	got, _, _ = s.ListSessions(SessionFilter{UserID: u.ID})
	if got[0].LatestCommit != "abc123" {
		t.Errorf("LatestCommit = %q, want abc123", got[0].LatestCommit)
	}
	// Commit filters never match the empty-hash row.
	if _, total, _ := s.ListSessions(SessionFilter{UserID: u.ID, Repo: "x.com/a/r", Commit: "zzz"}); total != 0 {
		t.Errorf("commit mismatch: total=%d, want 0", total)
	}
}

// List rows carry LinkedRepos (git_links membership) so the UI can show
// project relations beyond the main repo_url: project-only links included,
// duplicates folded, sorted deterministically.
func TestListSessionsLinkedRepos(t *testing.T) {
	s := testStore(t)
	u := mustUser(t, s, "alice")
	sid, err := s.UpsertSession(SessionUpsert{
		UserID: u.ID, Agent: "opencode", ExternalSessionID: "s",
		RepoURL: "x.com/a/r", StartedAt: "2026-01-01T00:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	// Main repo also linked (auto head_commit), an extra repo, a
	// project-only link, and a duplicate spelling of the extra repo.
	for _, l := range []struct{ repo, commit string }{
		{"x.com/a/r", "abc123"},
		{"git@x.com:extra/r.git", "def456"},
		{"x.com/proj-only", ""},
		{"https://x.com/extra/r", "999000"},
	} {
		if _, _, err := s.AddGitLink(sid, l.repo, l.commit, nil, "auto"); err != nil {
			t.Fatal(err)
		}
	}
	got, total, err := s.ListSessions(SessionFilter{UserID: u.ID})
	if err != nil || total != 1 || len(got) != 1 {
		t.Fatalf("total=%d rows=%d err=%v", total, len(got), err)
	}
	want := []string{"x.com/a/r", "x.com/extra/r", "x.com/proj-only"}
	if fmt.Sprint(got[0].LinkedRepos) != fmt.Sprint(want) {
		t.Errorf("LinkedRepos = %v, want %v", got[0].LinkedRepos, want)
	}
	// No links → nil, omitted from JSON by the server layer.
	sid2, _ := s.UpsertSession(SessionUpsert{
		UserID: u.ID, Agent: "kimi-code", ExternalSessionID: "s2", StartedAt: "2026-01-02T00:00:00Z"})
	_ = sid2
	got, _, _ = s.ListSessions(SessionFilter{UserID: u.ID})
	for _, sess := range got {
		if sess.ExternalSessionID == "s2" && len(sess.LinkedRepos) != 0 {
			t.Errorf("s2 LinkedRepos = %v, want none", sess.LinkedRepos)
		}
	}
}

// ListTaskTranscript merges a task group's messages across sessions,
// interleaved by created_at (oldest-first); limit keeps the most recent
// entries; results are user-isolated; an empty group is a no-error zero.
func TestListTaskTranscript(t *testing.T) {
	s := testStore(t)
	u1 := mustUser(t, s, "alice")
	u2 := mustUser(t, s, "bob")
	mk := func(u int64, agent, ext, task, started string) int64 {
		id, err := s.UpsertSession(SessionUpsert{
			UserID: u, Agent: agent, ExternalSessionID: ext, Task: task,
			Title: "t-" + ext, StartedAt: started})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	a1 := mk(u1.ID, "kimi-code", "a1", "relay", "2026-01-01T00:00:00Z")
	a2 := mk(u1.ID, "opencode", "a2", "relay", "2026-01-02T00:00:00Z")
	mk(u1.ID, "zcode", "a3", "other", "2026-01-03T00:00:00Z")
	b1 := mk(u2.ID, "kimi-code", "b1", "relay", "2026-01-04T00:00:00Z")

	msg := func(sid int64, seq int64, at, content string) {
		if _, err := s.InsertMessages(sid, []Message{
			{Seq: seq, Role: "user", Content: content, CreatedAt: at}}); err != nil {
			t.Fatal(err)
		}
	}
	// Timestamps interleave the two relay sessions of alice.
	msg(a1, 1, "2026-01-01T10:00:00Z", "a1-m1")
	msg(a2, 1, "2026-01-01T10:05:00Z", "a2-m1")
	msg(a1, 2, "2026-01-01T10:10:00Z", "a1-m2")
	msg(a2, 2, "2026-01-01T11:00:00Z", "a2-m2")
	msg(b1, 1, "2026-01-04T12:00:00Z", "b1-m1")

	sessions, entries, err := s.ListTaskTranscript(u1.ID, "relay", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 || sessions[0].ID != a1 || sessions[1].ID != a2 {
		t.Fatalf("sessions = %+v, want [a1 a2] by started_at", sessions)
	}
	if n := sessions[0].MessageCount; n != 2 {
		t.Errorf("session message_count = %d, want 2", n)
	}
	wantOrder := []string{"a1-m1", "a2-m1", "a1-m2", "a2-m2"}
	if len(entries) != len(wantOrder) {
		t.Fatalf("entries = %d, want %d", len(entries), len(wantOrder))
	}
	for i, want := range wantOrder {
		if entries[i].Content != want {
			t.Errorf("entries[%d] = %q, want %q (created_at interleave)", i, entries[i].Content, want)
		}
	}
	e := entries[1]
	if e.SessionID != a2 || e.Agent != "opencode" || e.SessionTitle != "t-a2" ||
		e.Seq != 1 || e.CreatedAt != "2026-01-01T10:05:00Z" {
		t.Errorf("entry fields wrong: %+v", e)
	}

	// Limit keeps the most recent entries, delivered oldest-first.
	_, limited, err := s.ListTaskTranscript(u1.ID, "relay", 2)
	if err != nil || len(limited) != 2 {
		t.Fatalf("limited: n=%d err=%v, want 2", len(limited), err)
	}
	if limited[0].Content != "a1-m2" || limited[1].Content != "a2-m2" {
		t.Errorf("limited = [%s %s], want the two newest oldest-first",
			limited[0].Content, limited[1].Content)
	}

	// User isolation: bob sees only his own session.
	bSessions, bEntries, err := s.ListTaskTranscript(u2.ID, "relay", 0)
	if err != nil || len(bSessions) != 1 || bSessions[0].ID != b1 ||
		len(bEntries) != 1 || bEntries[0].Content != "b1-m1" {
		t.Fatalf("bob's view: sessions=%d entries=%d err=%v", len(bSessions), len(bEntries), err)
	}

	// Empty group: no error, empty results.
	sessions, entries, err = s.ListTaskTranscript(u1.ID, "missing", 0)
	if err != nil || len(sessions) != 0 || len(entries) != 0 {
		t.Errorf("empty group: sessions=%d entries=%d err=%v, want zeros",
			len(sessions), len(entries), err)
	}
}
