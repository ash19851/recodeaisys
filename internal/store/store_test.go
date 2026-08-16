package store

import (
	"context"
	"path/filepath"
	"testing"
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
	n, err := s.InsertMessages(id, msgs)
	if err != nil || n != 2 {
		t.Fatalf("first insert: n=%d err=%v", n, err)
	}
	// Re-insert same seqs: nothing new, and content stays as first written.
	dup := []Message{
		{Seq: 1, Role: "user", Content: "CHANGED CONTENT"},
		{Seq: 3, Role: "system", Content: "new one"},
	}
	n, err = s.InsertMessages(id, dup)
	if err != nil || n != 1 {
		t.Fatalf("second insert: n=%d err=%v (want 1)", n, err)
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
	sid, inserted, err := s.Ingest(context.Background(), in)
	if err != nil || inserted != 1 {
		t.Fatalf("ingest: inserted=%d err=%v", inserted, err)
	}
	// Same batch again: no new messages, no duplicate links.
	in.Messages = []Message{{Seq: 1, Role: "user", Content: "m1"}}
	sid2, inserted, err := s.Ingest(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if sid2 != sid || inserted != 0 {
		t.Fatalf("re-ingest: sid=%d/%d inserted=%d, want same id and 0", sid, sid2, inserted)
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
		RepoURL: "git@x:a/r.git", StartedAt: "2026-01-01T00:00:00Z"})
	s2, _ := s.UpsertSession(SessionUpsert{UserID: u1.ID, Agent: "opencode", ExternalSessionID: "s2",
		RepoURL: "git@x:b/r.git", StartedAt: "2026-02-01T00:00:00Z"})
	s3, _ := s.UpsertSession(SessionUpsert{UserID: u2.ID, Agent: "kimi-code", ExternalSessionID: "s1",
		RepoURL: "git@x:a/r.git"})
	_ = s3
	s.InsertMessages(s1, []Message{{Seq: 1, Role: "user", Content: "fix the database pool overflow"}})
	s.InsertMessages(s2, []Message{{Seq: 1, Role: "user", Content: "unrelated topic"}})
	s.AddGitLink(s1, "git@x:a/r.git", "abc123def", nil, "auto")
	s.AddGitLink(s1, "git@x:a/r.git", "abd999", nil, "auto")

	cases := []struct {
		name   string
		f      SessionFilter
		wantID []int64
	}{
		{"user isolation", SessionFilter{UserID: u1.ID}, []int64{s2, s1}},
		{"repo", SessionFilter{UserID: u1.ID, Repo: "git@x:a/r.git"}, []int64{s1}},
		{"agent", SessionFilter{UserID: u1.ID, Agent: "kimi-code"}, []int64{s1}},
		{"commit prefix", SessionFilter{UserID: u1.ID, Commit: "abc"}, []int64{s1}},
		{"commit exact-ish prefix", SessionFilter{UserID: u1.ID, Commit: "abc123d"}, []int64{s1}},
		{"commit no match", SessionFilter{UserID: u1.ID, Commit: "zzz"}, nil},
		{"fts", SessionFilter{UserID: u1.ID, Query: "pool"}, []int64{s1}},
		{"fts no match", SessionFilter{UserID: u1.ID, Query: "nonexistentterm"}, nil},
		{"time range", SessionFilter{UserID: u1.ID, From: "2026-01-15T00:00:00Z", To: "2026-03-01T00:00:00Z"}, []int64{s2}},
		{"from only", SessionFilter{UserID: u1.ID, From: "2025-12-01T00:00:00Z"}, []int64{s2, s1}},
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
