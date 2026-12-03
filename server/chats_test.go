package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func chatJSON(id, title, updated string, messages ...string) string {
	msgs := make([]map[string]string, 0, len(messages))
	for i, m := range messages {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs = append(msgs, map[string]string{"role": role, "content": m})
	}
	b, _ := json.Marshal(map[string]any{"id": id, "title": title, "updatedAt": updated, "messages": msgs})
	return string(b)
}

func listChats(t *testing.T, s *server) []ChatSummary {
	t.Helper()
	rec := do(t, s.routes(), "GET", "/api/chats", "")
	if rec.Code != 200 {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	var list []ChatSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	return list
}

func TestChatsRoundTrip(t *testing.T) {
	s, h := newMessagesServer(t)
	if got := listChats(t, s); len(got) != 0 {
		t.Fatalf("no chats yet: %+v", got)
	}

	older := chatJSON("aaaa1111", "Water", "2026-12-03T10:00:00.000Z", "How do I purify water?", "Boil it.")
	newer := chatJSON("bbbb2222", "Fire", "2026-12-03T11:00:00.000Z", "Ferro rod?")
	for id, body := range map[string]string{"aaaa1111": older, "bbbb2222": newer} {
		if rec := do(t, h, "PUT", "/api/chats/"+id, body); rec.Code != 204 {
			t.Fatalf("save %s: %d %s", id, rec.Code, rec.Body)
		}
	}

	list := listChats(t, s)
	if len(list) != 2 || list[0].ID != "bbbb2222" || list[1].Title != "Water" || list[1].MessageCount != 2 {
		t.Fatalf("list should be newest first with titles and counts: %+v", list)
	}

	rec := do(t, h, "GET", "/api/chats/aaaa1111", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Boil it.") {
		t.Fatalf("get: %d %s", rec.Code, rec.Body)
	}

	// Saving again replaces the chat and moves it to the top.
	updated := chatJSON("aaaa1111", "Water", "2026-12-03T12:00:00.000Z", "How do I purify water?", "Boil it.", "For how long?", "One minute.")
	if rec := do(t, h, "PUT", "/api/chats/aaaa1111", updated); rec.Code != 204 {
		t.Fatalf("resave: %d", rec.Code)
	}
	if list := listChats(t, s); list[0].ID != "aaaa1111" || list[0].MessageCount != 4 {
		t.Fatalf("after resave: %+v", list)
	}
	if _, err := os.Stat(filepath.Join(s.root, "data", "chats", "aaaa1111.json.tmp")); err == nil {
		t.Error("the temporary file should be renamed into place")
	}

	if rec := do(t, h, "DELETE", "/api/chats/aaaa1111", ""); rec.Code != 204 {
		t.Fatalf("delete: %d", rec.Code)
	}
	if rec := do(t, h, "GET", "/api/chats/aaaa1111", ""); rec.Code != 404 {
		t.Errorf("deleted chat: %d, want 404", rec.Code)
	}
	if list := listChats(t, s); len(list) != 1 || list[0].ID != "bbbb2222" {
		t.Fatalf("after delete: %+v", list)
	}
	if rec := do(t, h, "DELETE", "/api/chats/aaaa1111", ""); rec.Code != 204 {
		t.Errorf("deleting twice should be fine: %d", rec.Code)
	}
}

func TestChatsSkipDamagedFiles(t *testing.T) {
	s, h := newMessagesServer(t)
	do(t, h, "PUT", "/api/chats/goodgood", chatJSON("goodgood", "Good", "2026-12-03T10:00:00Z", "hi"))
	dir := filepath.Join(s.root, "data", "chats")
	write(t, filepath.Join(dir, "badbadba.json"), `{"id":"badbadba","title":"cut sh`) // drive dropped mid-write
	write(t, filepath.Join(dir, "otherid1.json"), chatJSON("someelse", "Wrong id", "x"))
	write(t, filepath.Join(dir, "goodgood.json.tmp"), "partial")
	if list := listChats(t, s); len(list) != 1 || list[0].ID != "goodgood" {
		t.Fatalf("only the intact chat should be listed: %+v", list)
	}
}

func TestChatsRejectBadInput(t *testing.T) {
	s, h := newMessagesServer(t)
	cases := []struct {
		method, url, body string
		want              int
	}{
		{"GET", "/api/chats/..%2f..%2flibrary", "", 400},
		{"GET", "/api/chats/short", "", 400},
		{"GET", "/api/chats/UPPERCASE1", "", 400},
		{"PUT", "/api/chats/aaaa1111", `[1,2]`, 400},
		{"PUT", "/api/chats/aaaa1111", chatJSON("bbbb2222", "t", "x"), 400},  // id doesn't match
		{"PUT", "/api/chats/aaaa1111", `{"id":"aaaa1111","title":"t"}`, 400}, // no messages
		{"PUT", "/api/chats/aaaa1111", chatJSON("aaaa1111", strings.Repeat("x", maxChatTitle+1), "x"), 400},
		{"PUT", "/api/chats/aaaa1111", chatJSON("aaaa1111", "t", "x", strings.Repeat("x", maxChatBytes)), 413},
	}
	for _, c := range cases {
		if rec := do(t, h, c.method, c.url, c.body); rec.Code != c.want {
			t.Errorf("%s %s: got %d, want %d (%s)", c.method, c.url, rec.Code, c.want, rec.Body)
		}
	}
	if _, err := os.Stat(filepath.Join(s.root, "data")); err == nil {
		t.Error("rejected requests should not create files")
	}
}

func TestChatsNeedLibrary(t *testing.T) {
	s, h := newMessagesServer(t)
	os.Remove(filepath.Join(s.root, "library.json")) // drive unplugged
	for _, c := range []struct{ method, url, body string }{
		{"GET", "/api/chats", ""},
		{"PUT", "/api/chats/aaaa1111", chatJSON("aaaa1111", "t", "x", "hi")},
		{"DELETE", "/api/chats/aaaa1111", ""},
	} {
		if rec := do(t, h, c.method, c.url, c.body); rec.Code != 503 {
			t.Errorf("%s %s without the drive: %d, want 503", c.method, c.url, rec.Code)
		}
	}
	if _, err := os.Stat(filepath.Join(s.root, "data")); err == nil {
		t.Error("nothing should be written without a library")
	}
}
