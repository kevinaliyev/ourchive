package hubsession

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ourchive/ourchive/internal/hubaddr"
)

type stored struct {
	Token   string    `json:"token,omitempty"`
	Expires time.Time `json:"expires,omitempty"`
	// SignedOut marks a hub the user signed out of in the hub's UI. It has no token, and key
	// sign-in leaves it alone until the user signs in again (any Set clears it).
	SignedOut bool `json:"signed_out,omitempty"`
}

type storeFile struct {
	// Sessions is keyed by normalized hub address.
	Sessions map[string]stored `json:"sessions"`
}

// Store persists one session per hub in an owner-only file (sessions.json). One process keeps
// it at a time (the service, or the window without one), but the file is re-read whenever it
// changed on disk, so a hand-over between them never works from an old copy.
type Store struct {
	mu   sync.Mutex
	path string
	now  func() time.Time
	st   storeFile
	// seen is the file as last read or written, to notice another process's change.
	seen fileStamp

	watchMu  sync.Mutex
	watchers []func()
}

type fileStamp struct {
	mod  time.Time
	size int64
}

// errDamaged marks a sessions file that isn't valid JSON.
var errDamaged = errors.New("damaged sessions file")

// Open loads path, or starts empty if it doesn't exist yet. An empty path keeps sessions in
// memory (tests). A damaged file starts the app signed out rather than not at all: sessions
// are only a cache of sign-ins, and the next save replaces the file.
func Open(path string) (*Store, error) {
	s := &Store{path: path, now: time.Now, st: storeFile{Sessions: map[string]stored{}}}
	if err := s.reloadLocked(true); err != nil {
		if !errors.Is(err, errDamaged) {
			return nil, err
		}
		log.Printf("hub sessions: %v; starting signed out", err)
	}
	return s, nil
}

// reloadLocked re-reads the file if it changed since it was last read or written (always, with
// force). When the file can't be parsed, the copy in memory stays.
func (s *Store) reloadLocked(force bool) error {
	if s.path == "" {
		return nil
	}
	info, err := os.Stat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	stamp := fileStamp{mod: info.ModTime(), size: info.Size()}
	if !force && stamp == s.seen {
		return nil
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return err
	}
	s.seen = stamp // don't parse the same damaged file again
	var st storeFile
	if err := json.Unmarshal(data, &st); err != nil {
		return fmt.Errorf("%w %s: %v", errDamaged, s.path, err)
	}
	if st.Sessions == nil {
		st.Sessions = map[string]stored{}
	}
	s.st = st
	return nil
}

// lock takes the store's lock with the file's latest contents.
func (s *Store) lock() {
	s.mu.Lock()
	_ = s.reloadLocked(false)
}

// key normalizes a hub address, so the service never keys a session by an address the app
// wouldn't accept (the https-except-localhost rule).
func key(hubURL string) (string, error) {
	if strings.TrimSpace(hubURL) == "" {
		return "", errors.New("hub_url is required")
	}
	return hubaddr.Normalize(hubURL)
}

// Token returns hubURL's unexpired session.
func (s *Store) Token(hubURL string) (string, bool) {
	k, err := key(hubURL)
	if err != nil {
		return "", false
	}
	s.lock()
	defer s.mu.Unlock()
	e, ok := s.st.Sessions[k]
	if !ok || e.Token == "" || s.expired(e) {
		return "", false
	}
	return e.Token, true
}

func (s *Store) expired(e stored) bool {
	return !e.Expires.IsZero() && s.now().After(e.Expires)
}

// Set saves hubURL's session. A zero expires means "until the hub rejects it".
func (s *Store) Set(hubURL, token string, expires time.Time) error {
	k, err := key(hubURL)
	if err != nil {
		return err
	}
	if token == "" {
		return errors.New("token is required")
	}
	s.lock()
	if cur, ok := s.st.Sessions[k]; ok && cur.Token == token && cur.Expires.Equal(expires.UTC()) {
		s.mu.Unlock()
		return nil
	}
	s.st.Sessions[k] = stored{Token: token, Expires: expires.UTC()}
	err = s.saveLocked()
	s.mu.Unlock()
	s.notify()
	return err
}

// Clear forgets hubURL's session, and a signed-out mark with it (the hub was removed, or the
// session is known to be gone).
func (s *Store) Clear(hubURL string) error {
	k, err := key(hubURL)
	if err != nil {
		return err
	}
	s.lock()
	if _, ok := s.st.Sessions[k]; !ok {
		s.mu.Unlock()
		return nil
	}
	delete(s.st.Sessions, k)
	err = s.saveLocked()
	s.mu.Unlock()
	s.notify()
	return err
}

// SignOut forgets hubURL's session and marks the hub signed out, so key sign-in doesn't sign
// it back in behind the user's back. The next Set clears the mark.
func (s *Store) SignOut(hubURL string) error {
	k, err := key(hubURL)
	if err != nil {
		return err
	}
	s.lock()
	if cur, ok := s.st.Sessions[k]; ok && cur.SignedOut {
		s.mu.Unlock()
		return nil
	}
	s.st.Sessions[k] = stored{SignedOut: true}
	err = s.saveLocked()
	s.mu.Unlock()
	s.notify()
	return err
}

// SignedOut reports whether the user signed out of hubURL and hasn't signed in since.
func (s *Store) SignedOut(hubURL string) bool {
	k, err := key(hubURL)
	if err != nil {
		return false
	}
	s.lock()
	defer s.mu.Unlock()
	return s.st.Sessions[k].SignedOut
}

// Expires returns when hubURL's unexpired session ends (zero: no expiry), and whether it has one.
func (s *Store) Expires(hubURL string) (time.Time, bool) {
	k, err := key(hubURL)
	if err != nil {
		return time.Time{}, false
	}
	s.lock()
	defer s.mu.Unlock()
	e, ok := s.st.Sessions[k]
	if !ok || e.Token == "" || s.expired(e) {
		return time.Time{}, false
	}
	return e.Expires, true
}

// Watch calls fn (on another goroutine's stack, never under the store's lock) after every
// change this process makes: a session set, cleared or signed out. Changes another process
// makes to the file aren't reported.
func (s *Store) Watch(fn func()) {
	s.watchMu.Lock()
	s.watchers = append(s.watchers, fn)
	s.watchMu.Unlock()
}

func (s *Store) notify() {
	s.watchMu.Lock()
	ws := append([]func(){}, s.watchers...)
	s.watchMu.Unlock()
	for _, fn := range ws {
		fn()
	}
}

// Import saves the entries whose hub has no unexpired session yet, and skips any that are
// expired or invalid. It returns how many it saved.
func (s *Store) Import(entries []Entry) (int, error) {
	s.lock()
	defer s.mu.Unlock()
	n := 0
	for _, e := range entries {
		k, err := key(e.HubURL)
		if err != nil || e.Token == "" {
			continue
		}
		in := stored{Token: e.Token, Expires: e.Expires.UTC()}
		if s.expired(in) {
			continue
		}
		if cur, ok := s.st.Sessions[k]; ok && cur.Token != "" && !s.expired(cur) {
			continue
		}
		s.st.Sessions[k] = in
		n++
	}
	if n == 0 {
		return 0, nil
	}
	if err := s.saveLocked(); err != nil {
		return 0, err
	}
	go s.notify()
	return n, nil
}

// List returns the hubs with an unexpired session and their expiry, without tokens.
func (s *Store) List() []Entry {
	s.lock()
	defer s.mu.Unlock()
	out := []Entry{}
	for k, e := range s.st.Sessions {
		if e.Token != "" && !s.expired(e) {
			out = append(out, Entry{HubURL: k, Expires: e.Expires})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].HubURL < out[j].HubURL })
	return out
}

// saveLocked writes the file atomically. os.CreateTemp makes it 0600, so the tokens stay
// owner-only; on Windows the profile folder's ACL does the same.
func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s.st, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".sessions-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return err
	}
	if info, err := os.Stat(s.path); err == nil {
		s.seen = fileStamp{mod: info.ModTime(), size: info.Size()}
	}
	return nil
}
