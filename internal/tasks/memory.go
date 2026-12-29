package tasks

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"
)

// MemoryStore is for the local demo and tests. Persist snapshots so callers
// can't change stored results or audit events through a shared slice or map.
type MemoryStore struct {
	mu   sync.RWMutex
	open map[string]int
	rows map[string][]byte
	keys map[requestKey]submission
}

type requestKey struct{ creator, key string }
type submission struct{ id, fingerprint string }

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{open: make(map[string]int), rows: make(map[string][]byte), keys: make(map[requestKey]submission)}
}

func (s *MemoryStore) Insert(_ context.Context, t Task, key, fingerprint string) (Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := requestKey{t.CreatedBy, key}
	if prev, ok := s.keys[k]; ok {
		if prev.fingerprint != fingerprint {
			return Task{}, ErrConflict
		}
		return s.read(prev.id)
	}
	if s.open[t.CreatedBy] >= MaxOpen {
		active := 0
		for id := range s.rows {
			row, err := s.read(id)
			if err != nil {
				return Task{}, err
			}
			if due := row.EffectiveDeadline(); row.CreatedBy == t.CreatedBy && !row.Terminal() && (due == nil || due.After(t.CreatedAt)) {
				active++
			}
		}
		if active >= MaxOpen {
			return Task{}, ErrQuota
		}
	}
	data, err := json.Marshal(t)
	if err != nil {
		return Task{}, err
	}
	s.open[t.CreatedBy]++
	s.rows[t.ID] = data
	if key != "" {
		s.keys[k] = submission{t.ID, fingerprint}
	}
	return t, nil
}

func (s *MemoryStore) Replay(_ context.Context, creator, key, fingerprint string) (Task, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	prev, ok := s.keys[requestKey{creator, key}]
	if !ok {
		return Task{}, ErrNotFound
	}
	if prev.fingerprint != fingerprint {
		return Task{}, ErrConflict
	}
	return s.read(prev.id)
}

func (s *MemoryStore) read(id string) (Task, error) {
	data, ok := s.rows[id]
	if !ok {
		return Task{}, ErrNotFound
	}
	var t Task
	err := json.Unmarshal(data, &t)
	return t, err
}

func (s *MemoryStore) Get(_ context.Context, id string) (Task, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.read(id)
}

func (s *MemoryStore) List(_ context.Context, creator string, f Filter, now time.Time) (Page, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var list []Task
	for id := range s.rows {
		t, err := s.read(id)
		if err != nil {
			return Page{}, err
		}
		if creator != "" && creator != t.CreatedBy || f.ContextID != "" && f.ContextID != t.ContextID {
			continue
		}
		if f.Kind != "" && f.Kind != t.Kind || f.Assignee != "" && f.Assignee != t.Assignee {
			continue
		}
		if f.Query != "" {
			q := strings.ToLower(f.Query)
			reqMatch := t.Requester != nil && (strings.Contains(strings.ToLower(t.Requester.Name), q) ||
				strings.Contains(strings.ToLower(t.Requester.Email), q) ||
				strings.Contains(strings.ToLower(t.Requester.Phone), q))
			if !reqMatch &&
				!strings.Contains(strings.ToLower(t.Title), q) &&
				!strings.Contains(strings.ToLower(t.ID), q) &&
				!strings.Contains(strings.ToLower(t.CreatedBy), q) &&
				!strings.Contains(strings.ToLower(t.Assignee), q) &&
				!strings.Contains(strings.ToLower(t.Description), q) {
				continue
			}
		}
		status, updated := t.Status, t.UpdatedAt
		if due := t.EffectiveDeadline(); due != nil && !due.After(now) {
			status, updated = "expired", now
		}
		if f.Statuses != nil && !slices.Contains(f.Statuses, status) || f.After != nil && !updated.After(*f.After) {
			continue
		}
		list = append(list, t)
	}
	slices.SortFunc(list, func(a, b Task) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(b.ID, a.ID)
	})
	start := min(f.Offset, len(list))
	return Page{Total: len(list), Tasks: list[start:min(start+f.Limit, len(list))]}, nil
}

func (s *MemoryStore) Update(_ context.Context, t Task, previous int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, err := s.read(t.ID)
	if err != nil {
		return err
	}
	if old.Version != previous {
		return ErrConflict
	}
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	if t.Terminal() && !old.Terminal() {
		s.open[t.CreatedBy]--
	}
	s.rows[t.ID] = data
	return nil
}

func (s *MemoryStore) Delete(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, err := s.read(id)
	if err != nil {
		return err
	}
	if !old.Terminal() {
		s.open[old.CreatedBy]--
	}
	delete(s.rows, id)
	for k, sub := range s.keys {
		if sub.id == id {
			delete(s.keys, k)
		}
	}
	return nil
}

func (s *MemoryStore) DeleteAll(_ context.Context) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.rows)
	clear(s.rows)
	clear(s.open)
	clear(s.keys)
	return n, nil
}

func (s *MemoryStore) Due(ctx context.Context, now time.Time) ([]Task, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var due []Task
	for id := range s.rows {
		t, err := s.read(id)
		if err != nil {
			return nil, err
		}
		if deadline := t.EffectiveDeadline(); deadline != nil && !deadline.After(now) {
			due = append(due, t)
			if len(due) == 100 {
				break
			}
		}
	}
	return due, nil
}
