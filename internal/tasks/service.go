// Package tasks owns the lifecycle shared by all HEL transports.
package tasks

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const MaxOpen = 100

var (
	ErrQuota     = errors.New("open task limit reached")
	ErrInvalid   = errors.New("invalid input")
	ErrForbidden = errors.New("permission denied")
	ErrNotFound  = errors.New("task not found")
	ErrConflict  = errors.New("task state or idempotency conflict")
)

type Actor struct {
	ID   string `json:"id"`
	Role string `json:"role"`
}

type actorKey struct{}

func WithActor(ctx context.Context, actor Actor) context.Context {
	return context.WithValue(ctx, actorKey{}, actor)
}

func ActorFrom(ctx context.Context) Actor {
	actor, _ := ctx.Value(actorKey{}).(Actor)
	return actor
}

type CreateInput struct {
	Title       string     `json:"title"`
	Description string     `json:"description,omitempty"`
	Kind        string     `json:"kind,omitempty"`
	ContextID   string     `json:"context_id,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
}

type ActionInput struct {
	Result map[string]any `json:"result,omitempty"`
	Reason string         `json:"reason,omitempty"`
}

type Event struct {
	Action string    `json:"action"`
	Actor  string    `json:"actor"`
	At     time.Time `json:"at"`
}

type Task struct {
	ID          string         `json:"id"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Kind        string         `json:"kind"`
	ContextID   string         `json:"context_id"`
	Status      string         `json:"status"`
	CreatedBy   string         `json:"created_by"`
	Assignee    string         `json:"assignee,omitempty"`
	Result      map[string]any `json:"result,omitempty"`
	Reason      string         `json:"reason,omitempty"`
	ExpiresAt   *time.Time     `json:"expires_at,omitempty"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
	Version     int            `json:"version"`
	Events      []Event        `json:"events"`
}

// UnmarshalJSON preserves result numbers across JSONB and demo store reads.
func (t *Task) UnmarshalJSON(data []byte) error {
	type plain Task
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return dec.Decode((*plain)(t))
}

func (t Task) Terminal() bool {
	switch t.Status {
	case "completed", "approved", "rejected", "cancelled", "expired":
		return true
	}
	return false
}

type Delivery struct {
	Task    Task
	Attempt int
}

type Filter struct {
	Limit, Offset int
	ContextID     string
	Statuses      []string
	After         *time.Time
	Kind          string
	Assignee      string
	Query         string
}

type Page struct {
	Tasks []Task `json:"tasks"`
	Total int    `json:"total"`
}

type Store interface {
	Replay(ctx context.Context, creator, key, fingerprint string) (Task, error)
	Insert(ctx context.Context, task Task, key, fingerprint string) (Task, error)
	Get(ctx context.Context, id string) (Task, error)
	List(ctx context.Context, creator string, f Filter, now time.Time) (Page, error)
	Update(ctx context.Context, task Task, previousVersion int) error
	Delete(ctx context.Context, id string) error
	DeleteAll(ctx context.Context) (int, error)
	Due(ctx context.Context, now time.Time) ([]Task, error)
}

type Service struct {
	store Store
	now   func() time.Time
}

func New(store Store) *Service {
	return &Service{store: store, now: func() time.Time { return time.Now().UTC() }}
}

func (s *Service) Create(ctx context.Context, actor Actor, in CreateInput, key string) (Task, error) {
	if actor.Role != "agent" || actor.ID == "" {
		return Task{}, ErrForbidden
	}
	in.Title = strings.TrimSpace(in.Title)
	if in.Kind == "" {
		in.Kind = "task"
	}
	if in.Kind != "task" && in.Kind != "approval" {
		return Task{}, fmt.Errorf("%w: kind must be task or approval", ErrInvalid)
	}
	if in.Title == "" || utf8.RuneCountInString(in.Title) > 200 {
		return Task{}, fmt.Errorf("%w: title must contain 1–200 characters", ErrInvalid)
	}
	if utf8.RuneCountInString(in.Description) > 16000 || len(key) > 256 || len(in.ContextID) > 256 {
		return Task{}, fmt.Errorf("%w: description, context ID or idempotency key too long", ErrInvalid)
	}
	if strings.ContainsAny(in.Title+in.Description+key+in.ContextID, "\x00") {
		return Task{}, ErrInvalid
	}
	now := s.now()
	payload, err := json.Marshal(in)
	if err != nil {
		return Task{}, ErrInvalid
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256(payload))
	if in.ExpiresAt != nil && !in.ExpiresAt.After(now) {
		if key != "" {
			existing, err := s.store.Replay(ctx, actor.ID, key, fingerprint)
			if err == nil {
				return s.expire(ctx, existing, now)
			}
			if !errors.Is(err, ErrNotFound) {
				return Task{}, err
			}
		}
		return Task{}, fmt.Errorf("%w: deadline must be in the future", ErrInvalid)
	}
	id := uuid.NewString()
	if in.ContextID == "" {
		in.ContextID = id
	}
	t := Task{
		ID: id, Title: in.Title, Description: in.Description, Kind: in.Kind,
		ContextID: in.ContextID, ExpiresAt: in.ExpiresAt,
		CreatedAt: now, CreatedBy: actor.ID,
	}
	t.record("pending", "create", actor.ID, now)
	return s.store.Insert(ctx, t, key, fingerprint)
}

func (t *Task) record(status, action, actor string, now time.Time) {
	t.Status = status
	t.UpdatedAt = now
	t.Version++
	t.Events = append(t.Events, Event{Action: action, Actor: actor, At: now})
}

func (s *Service) Get(ctx context.Context, actor Actor, id string) (Task, error) {
	if actor.ID == "" || (actor.Role != "human" && actor.Role != "agent" && actor.Role != "admin") {
		return Task{}, ErrForbidden
	}
	if id == "" || len(id) > 256 || strings.ContainsRune(id, 0) {
		return Task{}, ErrInvalid
	}
	t, err := s.store.Get(ctx, id)
	if err != nil {
		return Task{}, err
	}
	if actor.Role == "agent" && actor.ID != t.CreatedBy {
		return Task{}, ErrNotFound
	}
	return s.expire(ctx, t, s.now())
}

func (s *Service) List(ctx context.Context, actor Actor, f Filter) (Page, error) {
	if actor.ID == "" || (actor.Role != "human" && actor.Role != "agent" && actor.Role != "admin") {
		return Page{}, ErrForbidden
	}
	if f.Limit < 1 || f.Limit > 100 || f.Offset < 0 || strings.ContainsAny(f.ContextID+f.Kind+f.Assignee+f.Query, "\x00") {
		return Page{}, ErrInvalid
	}
	if f.Kind != "" && f.Kind != "task" && f.Kind != "approval" {
		return Page{}, ErrInvalid
	}
	creator := ""
	if actor.Role == "agent" {
		creator = actor.ID
	}
	now := s.now()
	page, err := s.store.List(ctx, creator, f, now)
	if err != nil {
		return Page{}, err
	}
	for i, t := range page.Tasks {
		page.Tasks[i], err = s.expire(ctx, t, now)
		if err != nil {
			return Page{}, err
		}
	}
	if page.Tasks == nil {
		page.Tasks = []Task{}
	}
	return page, nil
}

func (s *Service) Act(ctx context.Context, actor Actor, id, action string, in ActionInput) (Task, error) {
	t, err := s.Get(ctx, actor, id)
	if err != nil {
		return Task{}, err
	}
	if action == "cancel" && actor.Role != "agent" || action != "cancel" && actor.Role != "human" {
		return Task{}, ErrForbidden
	}
	if t.Terminal() {
		return Task{}, ErrConflict
	}
	if actor.Role == "human" && t.Assignee != "" && actor.ID != t.Assignee {
		return Task{}, ErrForbidden
	}
	status, err := t.transition(actor, action, in)
	if err != nil {
		return Task{}, err
	}
	now := s.now()
	if t.ExpiresAt != nil && !now.Before(*t.ExpiresAt) {
		return Task{}, ErrConflict
	}
	previous := t.Version
	t.record(status, action, actor.ID, now)
	if err := s.store.Update(ctx, t, previous); err != nil {
		return Task{}, err
	}
	return t, nil
}

func (t *Task) transition(actor Actor, action string, in ActionInput) (string, error) {
	if action != "complete" && in.Result != nil || action != "reject" && in.Reason != "" {
		return "", ErrInvalid
	}
	switch action {
	case "cancel":
		return "cancelled", nil
	case "claim":
		if t.Status != "pending" {
			return "", ErrConflict
		}
		t.Assignee = actor.ID
		return "assigned", nil
	case "start":
		if t.Status != "assigned" {
			return "", ErrConflict
		}
		return "in_progress", nil
	case "approve":
		if t.Kind != "approval" || t.Assignee == "" {
			return "", ErrConflict
		}
		return "approved", nil
	case "complete":
		if t.Kind != "task" || t.Status != "in_progress" {
			return "", ErrConflict
		}
		if len(in.Result) == 0 {
			return "", fmt.Errorf("%w: a nonempty result object is required", ErrInvalid)
		}
		if containsNUL(in.Result) {
			return "", fmt.Errorf("%w: result contains a null character", ErrInvalid)
		}
		t.Result = in.Result
		return "completed", nil
	case "reject":
		if t.Assignee == "" {
			return "", ErrConflict
		}
		t.Reason = strings.TrimSpace(in.Reason)
		if t.Reason == "" || utf8.RuneCountInString(t.Reason) > 2000 || strings.ContainsRune(t.Reason, 0) {
			return "", fmt.Errorf("%w: rejection reason must contain 1–2000 characters", ErrInvalid)
		}
		return "rejected", nil
	default:
		return "", fmt.Errorf("%w: unknown action", ErrInvalid)
	}
}

// PostgreSQL jsonb cannot store U+0000 in keys or string values.
func containsNUL(value any) bool {
	switch v := value.(type) {
	case string:
		return strings.ContainsRune(v, 0)
	case map[string]any:
		for key, item := range v {
			if strings.ContainsRune(key, 0) || containsNUL(item) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if containsNUL(item) {
				return true
			}
		}
	}
	return false
}

func (s *Service) Delete(ctx context.Context, actor Actor, id string) error {
	if actor.ID == "" || actor.Role != "admin" {
		return ErrForbidden
	}
	if id == "" || len(id) > 256 || strings.ContainsRune(id, 0) {
		return ErrInvalid
	}
	return s.store.Delete(ctx, id)
}

func (s *Service) DeleteAll(ctx context.Context, actor Actor) (int, error) {
	if actor.ID == "" || actor.Role != "admin" {
		return 0, ErrForbidden
	}
	return s.store.DeleteAll(ctx)
}

// ExpireDue handles idle tasks. Reads also enforce deadlines between sweeps.
func (s *Service) ExpireDue(ctx context.Context) error {
	now := s.now()
	list, err := s.store.Due(ctx, now)
	if err != nil {
		return err
	}
	for _, t := range list {
		if _, err := s.expire(ctx, t, now); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) expire(ctx context.Context, t Task, now time.Time) (Task, error) {
	for !t.Terminal() && t.ExpiresAt != nil && !now.Before(*t.ExpiresAt) {
		previous := t.Version
		t.record("expired", "expire", "system", now)
		err := s.store.Update(ctx, t, previous)
		if !errors.Is(err, ErrConflict) {
			return t, err
		}
		// Another operation committed first. Re-evaluate against its version.
		t, err = s.store.Get(ctx, t.ID)
		if err != nil {
			return Task{}, err
		}
	}
	return t, nil
}
