package session

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kunalmalvi/ai-codebase-brain/internal/datadir"
	"github.com/kunalmalvi/ai-codebase-brain/internal/logger"
)

type Message struct {
	Role    string    `json:"role"`
	Content string    `json:"content"`
	Time    time.Time `json:"time"`
}

type Session struct {
	ID        string                 `json:"id"`
	ProjectID string                 `json:"project_id"`
	Messages  []Message              `json:"messages"`
	CreatedAt time.Time              `json:"created_at"`
	UpdatedAt time.Time              `json:"updated_at"`
	Metadata  map[string]interface{} `json:"metadata"`
}

type SessionManager struct {
	mu       sync.RWMutex
	sessions map[string]*Session
	storage  string
}

// MaxMessageBytes caps one stored message so a runaway client cannot fill the
// disk or the next response.
const MaxMessageBytes = 256 << 10

func NewSessionManager(projectPath string) (*SessionManager, error) {
	storageDir, err := datadir.Ensure(projectPath, "sessions")
	if err != nil {
		return nil, fmt.Errorf("failed to create sessions dir: %w", err)
	}

	mgr := &SessionManager{
		sessions: make(map[string]*Session),
		storage:  storageDir,
	}
	mgr.loadSessions()
	return mgr, nil
}

func (m *SessionManager) CreateSession(projectID string) (*Session, error) {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		projectID = "default"
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	var id string
	for attempts := 0; attempts < 10; attempts++ {
		candidate, err := generateID()
		if err != nil {
			return nil, fmt.Errorf("failed to generate session id: %w", err)
		}
		if _, exists := m.sessions[candidate]; !exists {
			id = candidate
			break
		}
	}
	if id == "" {
		return nil, fmt.Errorf("failed to allocate a unique session id")
	}

	now := time.Now().UTC()
	session := &Session{
		ID:        id,
		ProjectID: projectID,
		Messages:  []Message{},
		CreatedAt: now,
		UpdatedAt: now,
		Metadata:  make(map[string]interface{}),
	}
	if err := m.saveSession(session); err != nil {
		return nil, fmt.Errorf("failed to persist new session: %w", err)
	}
	m.sessions[id] = session
	return cloneSession(session), nil
}

func (m *SessionManager) GetSession(id string) (*Session, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	session, ok := m.sessions[id]
	if !ok {
		return nil, false
	}
	return cloneSession(session), true
}

func (m *SessionManager) AddMessage(sessionID, role, content string) error {
	if role != "user" && role != "assistant" {
		return fmt.Errorf("role must be 'user' or 'assistant'")
	}
	if len(content) > MaxMessageBytes {
		return fmt.Errorf("message is %d bytes; the limit is %d", len(content), MaxMessageBytes)
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	session, ok := m.sessions[sessionID]
	if !ok {
		return fmt.Errorf("session not found: %s", sessionID)
	}

	updated := cloneSession(session)
	updated.Messages = append(updated.Messages, Message{
		Role:    role,
		Content: content,
		Time:    time.Now().UTC(),
	})
	updated.UpdatedAt = time.Now().UTC()
	if err := m.saveSession(updated); err != nil {
		return err
	}
	m.sessions[sessionID] = updated
	return nil
}

func (m *SessionManager) GetMessages(sessionID string) []Message {
	m.mu.RLock()
	defer m.mu.RUnlock()
	session, ok := m.sessions[sessionID]
	if !ok {
		return []Message{}
	}
	messages := make([]Message, len(session.Messages))
	copy(messages, session.Messages)
	return messages
}

func (m *SessionManager) ListSessions() []*Session {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]*Session, 0, len(m.sessions))
	for _, session := range m.sessions {
		result = append(result, cloneSession(session))
	}
	sortSessions(result)
	return result
}

func (m *SessionManager) ListSessionsByProject(projectID string) []*Session {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]*Session, 0)
	for _, session := range m.sessions {
		if session.ProjectID == projectID {
			result = append(result, cloneSession(session))
		}
	}
	sortSessions(result)
	return result
}

func (m *SessionManager) DeleteSession(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.sessions[id]; !ok {
		return fmt.Errorf("session not found: %s", id)
	}
	if !validSessionID(id) {
		return fmt.Errorf("invalid session id")
	}
	if err := os.Remove(filepath.Join(m.storage, id+".json")); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to delete session file: %w", err)
	}
	delete(m.sessions, id)
	return nil
}

func (m *SessionManager) saveSession(session *Session) error {
	if !validSessionID(session.ID) {
		return fmt.Errorf("invalid session id")
	}
	data, err := json.MarshalIndent(session, "", "  ")
	if err != nil {
		return err
	}
	filePath := filepath.Join(m.storage, session.ID+".json")
	temp, err := os.CreateTemp(m.storage, ".session-*.tmp")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer os.Remove(tempName)

	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	// Windows refuses to replace a file another process has open (for
	// example a second server loading sessions), so retry briefly.
	for attempt := 0; ; attempt++ {
		err = os.Rename(tempName, filePath)
		if err == nil || attempt >= 40 {
			return err
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (m *SessionManager) loadSessions() {
	entries, err := os.ReadDir(m.storage)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(m.storage, entry.Name()))
		if err != nil {
			logger.Warn("failed to read session %s: %v", entry.Name(), err)
			continue
		}
		var session Session
		if err := json.Unmarshal(data, &session); err != nil {
			logger.Warn("failed to decode session %s: %v", entry.Name(), err)
			continue
		}
		expectedID := strings.TrimSuffix(entry.Name(), ".json")
		if session.ID == "" || session.ID != expectedID || !validSessionID(session.ID) {
			logger.Warn("ignoring session with invalid id in %s", entry.Name())
			continue
		}
		if session.Metadata == nil {
			session.Metadata = make(map[string]interface{})
		}
		if session.Messages == nil {
			session.Messages = []Message{}
		}
		m.sessions[session.ID] = &session
	}
}

func generateID() (string, error) {
	random := make([]byte, 12)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d-%s", time.Now().Unix(), hex.EncodeToString(random)), nil
}

func validSessionID(id string) bool {
	if id == "" || len(id) > 128 || filepath.Base(id) != id {
		return false
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

func cloneSession(session *Session) *Session {
	if session == nil {
		return nil
	}
	clone := *session
	clone.Messages = append([]Message(nil), session.Messages...)
	clone.Metadata = make(map[string]interface{}, len(session.Metadata))
	for key, value := range session.Metadata {
		clone.Metadata[key] = value
	}
	return &clone
}

func sortSessions(sessions []*Session) {
	sort.Slice(sessions, func(i, j int) bool {
		if !sessions[i].UpdatedAt.Equal(sessions[j].UpdatedAt) {
			return sessions[i].UpdatedAt.After(sessions[j].UpdatedAt)
		}
		return sessions[i].ID < sessions[j].ID
	})
}
