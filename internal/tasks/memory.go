package tasks

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"
)

// MemoryStore is for the local demo and tests. Persist snapshots so callers
// can't change stored results or audit events through a shared slice or map.
type MemoryStore struct {
	mu   sync.RWMutex
	rows map[string][]byte
	keys map[requestKey]submission
}

type requestKey struct{ creator, key string }
type submission struct{ id, fingerprint string }

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{rows: make(map[string][]byte), keys: make(map[requestKey]submission)}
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
	data, err := json.Marshal(t)
	if err != nil {
		return Task{}, err
	}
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

func (s *MemoryStore) List(_ context.Context, creator string) ([]Task, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var list []Task
	for id := range s.rows {
		t, err := s.read(id)
		if err != nil {
			return nil, err
		}
		if creator == "" || creator == t.CreatedBy {
			list = append(list, t)
		}
	}
	slices.SortFunc(list, func(a, b Task) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return list, nil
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
	s.rows[t.ID] = data
	return nil
}

func (s *MemoryStore) Due(ctx context.Context, now time.Time) ([]Task, error) {
	list, err := s.List(ctx, "")
	return slices.DeleteFunc(list, func(t Task) bool {
		return t.Terminal() || t.ExpiresAt == nil || t.ExpiresAt.After(now)
	}), err
}
