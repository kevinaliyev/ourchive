package hosthealth

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Event is one line of the local host-health log, shown on the app's Host health page. Hubs
// never receive it; they only get status fields.
type Event struct {
	At time.Time `json:"at"`
	// Hub is the hub the share or file belongs to.
	Hub     string `json:"hub,omitempty"`
	MountID string `json:"mount_id,omitempty"`
	// Ref names a referenced file ("share:<slug>", "tag:<id>"); empty for a share's own check.
	Ref string `json:"ref,omitempty"`
	// Name is the share's name or the file's label, as shown.
	Name string `json:"name,omitempty"`
	// Kind is "check" (a file pass finished), "status" (a status changed), "action" (the user
	// confirmed a removal, relinked, accepted a change, ignored or un-ignored) or "removed" (a
	// share with a problem is no longer shared from here).
	Kind   string `json:"kind"`
	From   Status `json:"from,omitempty"`
	To     Status `json:"to,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// LogKeep is how many events the log keeps; older ones are dropped when it grows past twice that.
const LogKeep = 2000

// Log appends events to a JSON-lines file.
type Log struct {
	path    string
	mu      sync.Mutex
	appends int
}

// OpenLog returns a log at path, creating its directory.
func OpenLog(path string) (*Log, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	l := &Log{path: path}
	l.mu.Lock()
	l.trimLocked()
	l.mu.Unlock()
	return l, nil
}

// Path is the log file.
func (l *Log) Path() string { return l.path }

// Append writes one event.
func (l *Log) Append(e Event) error {
	if e.At.IsZero() {
		e.At = time.Now().UTC()
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	_ = f.Close()
	l.appends++
	if l.appends%LogKeep == 0 {
		l.trimLocked()
	}
	return err
}

// trimLocked keeps the latest LogKeep lines once the file holds more than twice that.
func (l *Log) trimLocked() {
	data, err := os.ReadFile(l.path)
	if err != nil {
		return
	}
	lines := bytes.Split(bytes.TrimRight(data, "\n"), []byte("\n"))
	if len(lines) <= 2*LogKeep {
		return
	}
	kept := append(bytes.Join(lines[len(lines)-LogKeep:], []byte("\n")), '\n')
	tmp := l.path + ".tmp"
	if os.WriteFile(tmp, kept, 0o600) == nil {
		_ = os.Rename(tmp, l.path)
	}
}

// Recent returns up to n of the latest events, oldest first. Unreadable lines are skipped.
func (l *Log) Recent(n int) ([]Event, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := os.Open(l.path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var all []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		var e Event
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			all = append(all, e)
		}
	}
	if len(all) > n {
		all = all[len(all)-n:]
	}
	return all, sc.Err()
}
