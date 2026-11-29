package clientcore

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ourchive/ourchive/internal/hubaddr"
	"github.com/ourchive/ourchive/internal/hubsession"
)

// Hub is a hub the user has saved in the client.
type Hub struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	URL     string    `json:"url"`
	AddedAt time.Time `json:"added_at"`
	// Identity remembers that this device's identity is on the hub, so the app can say so while
	// the identity is locked (its own hub list is encrypted). Refreshed on every unlock.
	Identity bool `json:"identity,omitempty"`
}

type storedSession struct {
	Token   string    `json:"token"`
	Expires time.Time `json:"expires,omitempty"`
}

type storeFile struct {
	Hubs   []Hub  `json:"hubs"`
	Active string `json:"active,omitempty"`
	// Sessions, by hub ID, are what versions before sessions.json kept here. They are moved to
	// the session store (hubsession) on start and removed.
	Sessions map[string]storedSession `json:"sessions,omitempty"`
}

// HubStore persists saved hubs and the active hub (state.json). Hub sessions live in hubsession.
type HubStore struct {
	mu   sync.Mutex
	path string
	now  func() time.Time
	st   storeFile
}

// ErrUnknownHub is returned for an ID that is not saved.
var ErrUnknownHub = errors.New("unknown hub")

// OpenHubStore loads path, or starts empty if it does not exist yet. An empty path keeps
// everything in memory (tests).
func OpenHubStore(path string) (*HubStore, error) {
	s := &HubStore{path: path, now: time.Now}
	if path == "" {
		return s, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &s.st); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return s, nil
}

// hubID derives a stable ID from a normalized hub URL.
func hubID(normalizedURL string) string {
	u, _ := url.Parse(normalizedURL)
	var b strings.Builder
	for _, r := range u.Host {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	id := strings.Trim(b.String(), "-.")
	if u.Scheme == "http" {
		id = "http-" + id
	}
	return id
}

// List returns saved hubs in the order they were added.
func (s *HubStore) List() []Hub {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Hub(nil), s.st.Hubs...)
}

// Get returns a saved hub.
func (s *HubStore) Get(id string) (Hub, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getLocked(id)
}

// FindByURL returns the saved hub with this address, if any.
func (s *HubStore) FindByURL(rawURL string) (Hub, bool) {
	norm, err := hubaddr.Normalize(rawURL)
	if err != nil {
		return Hub{}, false
	}
	return s.Get(hubID(norm))
}

func (s *HubStore) getLocked(id string) (Hub, bool) {
	for _, h := range s.st.Hubs {
		if h.ID == id {
			return h, true
		}
	}
	return Hub{}, false
}

// Add saves a hub (or returns the existing one with the same address). The first hub saved
// becomes active.
func (s *HubStore) Add(name, rawURL string) (Hub, error) {
	norm, err := hubaddr.Normalize(rawURL)
	if err != nil {
		return Hub{}, err
	}
	id := hubID(norm)
	s.mu.Lock()
	defer s.mu.Unlock()
	if h, ok := s.getLocked(id); ok {
		return h, nil
	}
	name = strings.TrimSpace(name)
	if name == "" {
		u, _ := url.Parse(norm)
		name = u.Host
	}
	h := Hub{ID: id, Name: name, URL: norm, AddedAt: s.now().UTC()}
	s.st.Hubs = append(s.st.Hubs, h)
	if s.st.Active == "" {
		s.st.Active = id
	}
	return h, s.saveLocked()
}

// Rename changes a hub's display name, e.g. to the name the hub reports about itself.
func (s *HubStore) Rename(id, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.st.Hubs {
		if s.st.Hubs[i].ID == id {
			if s.st.Hubs[i].Name == name {
				return nil
			}
			s.st.Hubs[i].Name = name
			return s.saveLocked()
		}
	}
	return ErrUnknownHub
}

// Remove forgets a hub (the caller clears its session). If it was active, the next saved hub
// becomes active.
func (s *HubStore) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := -1
	for i, h := range s.st.Hubs {
		if h.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return ErrUnknownHub
	}
	s.st.Hubs = append(s.st.Hubs[:idx], s.st.Hubs[idx+1:]...)
	delete(s.st.Sessions, id)
	if s.st.Active == id {
		s.st.Active = ""
		if len(s.st.Hubs) > 0 {
			s.st.Active = s.st.Hubs[0].ID
		}
	}
	return s.saveLocked()
}

// SetIdentity records whether this device's identity is on a hub.
func (s *HubStore) SetIdentity(id string, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.st.Hubs {
		if s.st.Hubs[i].ID == id {
			if s.st.Hubs[i].Identity == on {
				return nil
			}
			s.st.Hubs[i].Identity = on
			return s.saveLocked()
		}
	}
	return ErrUnknownHub
}

// SetActive selects the hub the UI and proxy talk to.
func (s *HubStore) SetActive(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.getLocked(id); !ok {
		return ErrUnknownHub
	}
	if s.st.Active == id {
		return nil
	}
	s.st.Active = id
	return s.saveLocked()
}

// Active returns the active hub, if any.
func (s *HubStore) Active() (Hub, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getLocked(s.st.Active)
}

// legacySessions returns the sessions versions before sessions.json kept in this file, for
// saved hubs.
func (s *HubStore) legacySessions() []hubsession.Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []hubsession.Entry
	for id, sess := range s.st.Sessions {
		if h, ok := s.getLocked(id); ok && sess.Token != "" {
			out = append(out, hubsession.Entry{HubURL: h.URL, Token: sess.Token, Expires: sess.Expires})
		}
	}
	return out
}

// dropLegacySessions removes those sessions from this file once they have moved.
func (s *HubStore) dropLegacySessions() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.st.Sessions) == 0 {
		return nil
	}
	s.st.Sessions = nil
	return s.saveLocked()
}

// saveLocked writes the store atomically with owner-only permissions.
func (s *HubStore) saveLocked() error {
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s.st, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".state-*.json")
	if err != nil {
		return err
	}
	// os.CreateTemp creates the file with mode 0600: it held session tokens before sessions.json,
	// and may until they have moved.
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, s.path)
}
