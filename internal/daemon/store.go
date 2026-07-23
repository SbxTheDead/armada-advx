package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Store is the daemon's durable memory: every task lives here, on your disk, in
// a single JSON file. There is no database and no server — the file IS the state,
// and it never leaves the machine. Writes are serialized and flushed on every
// change so a crash or reboot loses nothing.
type Store struct {
	mu    sync.Mutex
	path  string
	tasks map[string]*Task
}

// OpenStore loads the task file at path, creating its parent directory if
// needed. A missing file is an empty store, not an error.
func OpenStore(path string) (*Store, error) {
	s := &Store{path: path, tasks: make(map[string]*Task)}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create state dir: %w", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return nil, fmt.Errorf("read state: %w", err)
	}
	var list []*Task
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("parse state %s: %w", path, err)
	}
	for _, t := range list {
		s.tasks[t.ID] = t
	}
	return s, nil
}

// List returns every task, newest first.
func (s *Store) List() []*Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Task, 0, len(s.tasks))
	for _, t := range s.tasks {
		cp := *t
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

// Get returns a copy of one task.
func (s *Store) Get(id string) (*Task, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok {
		return nil, false
	}
	cp := *t
	return &cp, true
}

// Add stores a new task, assigning it an id and creation time.
func (s *Store) Add(t *Task) (*Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.ID == "" {
		t.ID = newID()
	}
	if t.CreatedAt.IsZero() {
		t.CreatedAt = time.Now().UTC()
	}
	if t.State == "" {
		t.State = StatePending
	}
	s.tasks[t.ID] = t
	if err := s.save(); err != nil {
		return nil, err
	}
	cp := *t
	return &cp, nil
}

// Remove deletes a task. It reports whether the task existed.
func (s *Store) Remove(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.tasks[id]; !ok {
		return false
	}
	delete(s.tasks, id)
	_ = s.save()
	return true
}

// Update applies fn to a task under the lock and persists the result. A missing
// task is a no-op.
func (s *Store) Update(id string, fn func(*Task)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok {
		return
	}
	fn(t)
	_ = s.save()
}

// save writes the whole store atomically. The caller must hold the lock.
func (s *Store) save() error {
	list := make([]*Task, 0, len(s.tasks))
	for _, t := range s.tasks {
		list = append(list, t)
	}
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
