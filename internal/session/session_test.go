package session

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/kunalmalvi/ai-codebase-brain/internal/datadir"
)

func TestSessionsPersistAcrossRestart(t *testing.T) {
	root := t.TempDir()
	manager, err := NewSessionManager(root)
	if err != nil {
		t.Fatal(err)
	}
	empty, err := manager.CreateSession("project")
	if err != nil {
		t.Fatal(err)
	}
	withMessages, err := manager.CreateSession("project")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.AddMessage(withMessages.ID, "user", "remember the login bug"); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddMessage(withMessages.ID, "assistant", "noted"); err != nil {
		t.Fatal(err)
	}

	reloaded, err := NewSessionManager(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.GetSession(empty.ID); !ok {
		t.Fatal("a session with no messages must survive a restart")
	}
	messages := reloaded.GetMessages(withMessages.ID)
	if len(messages) != 2 || messages[0].Content != "remember the login bug" || messages[1].Role != "assistant" {
		t.Fatalf("messages not restored: %+v", messages)
	}
	if listed := reloaded.ListSessions(); len(listed) != 2 || listed[0].ID != withMessages.ID {
		t.Fatalf("expected the most recently updated session first, got %+v", listed)
	}
}

func TestAddMessageValidation(t *testing.T) {
	manager, err := NewSessionManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	created, err := manager.CreateSession("p")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.AddMessage(created.ID, "system", "x"); err == nil {
		t.Fatal("unknown role must be rejected")
	}
	if err := manager.AddMessage(created.ID, "user", strings.Repeat("x", MaxMessageBytes+1)); err == nil {
		t.Fatal("oversized message must be rejected")
	}
	if err := manager.AddMessage("missing", "user", "x"); err == nil {
		t.Fatal("unknown session must be rejected")
	}
}

func TestReturnedSessionsAreCopies(t *testing.T) {
	manager, err := NewSessionManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	created, _ := manager.CreateSession("p")
	if err := manager.AddMessage(created.ID, "user", "original"); err != nil {
		t.Fatal(err)
	}
	got, _ := manager.GetSession(created.ID)
	got.Messages[0].Content = "mutated"
	again, _ := manager.GetSession(created.ID)
	if again.Messages[0].Content != "original" {
		t.Fatal("callers must not be able to mutate stored sessions")
	}
}

func TestConcurrentMessages(t *testing.T) {
	root := t.TempDir()
	manager, err := NewSessionManager(root)
	if err != nil {
		t.Fatal(err)
	}
	created, _ := manager.CreateSession("p")
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				if err := manager.AddMessage(created.ID, "user", "message"); err != nil {
					t.Error(err)
				}
				manager.ListSessions()
			}
		}()
	}
	wg.Wait()
	reloaded, _ := NewSessionManager(root)
	if got := len(reloaded.GetMessages(created.ID)); got != 80 {
		t.Fatalf("expected 80 persisted messages, got %d", got)
	}
}

func TestCorruptOrForgedSessionFilesAreIgnored(t *testing.T) {
	root := t.TempDir()
	manager, err := NewSessionManager(root)
	if err != nil {
		t.Fatal(err)
	}
	dir := manager.storage
	if err := os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	forged := `{"id":"../escape","project_id":"p","messages":[]}`
	if err := os.WriteFile(filepath.Join(dir, "forged.json"), []byte(forged), 0o600); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewSessionManager(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.ListSessions(); len(got) != 0 {
		t.Fatalf("invalid session files must be skipped, got %+v", got)
	}
}

func TestDataDirectoryIsGitignored(t *testing.T) {
	root := t.TempDir()
	if _, err := NewSessionManager(root); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, datadir.Name, ".gitignore"))
	if err != nil || !strings.Contains(string(data), "*") {
		t.Fatalf("expected a .gitignore that ignores everything, got %q, %v", data, err)
	}
}

func TestDeleteSession(t *testing.T) {
	root := t.TempDir()
	manager, _ := NewSessionManager(root)
	created, _ := manager.CreateSession("p")
	if err := manager.DeleteSession(created.ID); err != nil {
		t.Fatal(err)
	}
	reloaded, _ := NewSessionManager(root)
	if _, ok := reloaded.GetSession(created.ID); ok {
		t.Fatal("deleted session came back after restart")
	}
}
