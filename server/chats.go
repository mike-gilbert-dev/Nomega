package main

// Chat history for the built-in Chat screen. Each conversation is one file,
// OfflineLibrary/data/chats/<id>.json, so history travels with the drive and
// deleting a chat deletes its file. A chat is rewritten whole after each
// answer, through a temporary file and a rename, so a drive dropping out
// mid-save leaves the previous version intact.
//
// The UI defines the messages' shape; the server checks only what it needs
// to list chats: the id, a title and when the chat was last updated.

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	maxChatBytes = 4 << 20 // one conversation, thinking included
	maxChatTitle = 200     // characters
)

// Chat ids are made by the UI: 8 to 40 lowercase letters and digits.
var chatIDPattern = regexp.MustCompile(`^[a-z0-9]{8,40}$`)

var chatFileMu sync.Mutex

// chatHeader is the part of a saved chat the server reads.
type chatHeader struct {
	ID        string            `json:"id"`
	Title     string            `json:"title"`
	UpdatedAt string            `json:"updatedAt"` // ISO 8601 from the UI; sorts as text
	Messages  []json.RawMessage `json:"messages"`
}

// ChatSummary is one entry in GET /api/chats.
type ChatSummary struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	UpdatedAt    string `json:"updatedAt"`
	MessageCount int    `json:"messageCount"`
}

func (s *server) chatsDir() string { return filepath.Join(s.root, "data", "chats") }

func (s *server) chatFile(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !chatIDPattern.MatchString(id) {
		http.Error(w, "bad chat id", http.StatusBadRequest)
		return "", false
	}
	if !s.libraryPresent() {
		http.Error(w, "The library drive isn't available, so chats can't be read or saved.", http.StatusServiceUnavailable)
		return "", false
	}
	return filepath.Join(s.chatsDir(), id+".json"), true
}

func (s *server) handleListChats(w http.ResponseWriter, r *http.Request) {
	if !s.libraryPresent() {
		http.Error(w, "The library drive isn't available, so chats can't be read.", http.StatusServiceUnavailable)
		return
	}
	entries, err := os.ReadDir(s.chatsDir())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		http.Error(w, "Saved chats can't be read right now.", http.StatusServiceUnavailable)
		return
	}
	list := []ChatSummary{}
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() || !chatIDPattern.MatchString(id) {
			continue // e.g. a leftover .tmp file
		}
		data, err := os.ReadFile(filepath.Join(s.chatsDir(), e.Name()))
		if err != nil {
			continue
		}
		var h chatHeader
		if json.Unmarshal(data, &h) != nil || h.ID != id {
			continue // damaged: leave it alone rather than guess
		}
		list = append(list, ChatSummary{ID: id, Title: h.Title, UpdatedAt: h.UpdatedAt, MessageCount: len(h.Messages)})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].UpdatedAt != list[j].UpdatedAt {
			return list[i].UpdatedAt > list[j].UpdatedAt
		}
		return list[i].ID < list[j].ID
	})
	writeJSON(w, list)
}

func (s *server) handleGetChat(w http.ResponseWriter, r *http.Request) {
	path, ok := s.chatFile(w, r)
	if !ok {
		return
	}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		http.Error(w, "That chat has been deleted.", http.StatusNotFound)
	case err != nil:
		http.Error(w, "That chat can't be read right now.", http.StatusServiceUnavailable)
	case !json.Valid(data):
		http.Error(w, "That chat's file is damaged.", http.StatusUnprocessableEntity)
	default:
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(data)
	}
}

func (s *server) handleSaveChat(w http.ResponseWriter, r *http.Request) {
	path, ok := s.chatFile(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxChatBytes))
	if err != nil {
		http.Error(w, "This chat is too long to save. Start a new chat.", http.StatusRequestEntityTooLarge)
		return
	}
	var h chatHeader
	if err := json.Unmarshal(body, &h); err != nil {
		http.Error(w, "expected a chat as a JSON object", http.StatusBadRequest)
		return
	}
	switch {
	case h.ID != r.PathValue("id"):
		http.Error(w, "the chat's id doesn't match the address", http.StatusBadRequest)
		return
	case h.Messages == nil:
		http.Error(w, "a chat needs a messages list", http.StatusBadRequest)
		return
	case utf8.RuneCountInString(h.Title) > maxChatTitle:
		http.Error(w, "the chat's title is too long", http.StatusBadRequest)
		return
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, body); err != nil {
		http.Error(w, "expected a chat as a JSON object", http.StatusBadRequest)
		return
	}

	chatFileMu.Lock()
	defer chatFileMu.Unlock()
	if err := writeFileAtomic(path, append(compact.Bytes(), '\n')); err != nil {
		http.Error(w, "This chat couldn't be saved to the drive.", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleDeleteChat(w http.ResponseWriter, r *http.Request) {
	path, ok := s.chatFile(w, r)
	if !ok {
		return
	}
	chatFileMu.Lock()
	defer chatFileMu.Unlock()
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		http.Error(w, "That chat couldn't be deleted from the drive.", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// writeFileAtomic writes data to a temporary file next to path, flushes it
// to the drive and renames it into place.
func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	serr := f.Sync()
	cerr := f.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
