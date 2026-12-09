// Package scheduler persists reminders atomically with per-user quotas.
package scheduler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

var ErrQuota = errors.New("task quota exceeded")

type Task struct {
	ID        string    `json:"id"`
	Target    string    `json:"target"` // digits
	Message   string    `json:"message"`
	DueAt     time.Time `json:"due_at"`
	CreatedBy string    `json:"created_by"`
}

type Scheduler struct {
	mu      sync.Mutex
	path    string
	tasks   []Task
	perUser int
}

func Open(dir string, perUser int) (*Scheduler, error) {
	s := &Scheduler{path: filepath.Join(dir, "tasks.json"), perUser: perUser}
	b, err := os.ReadFile(s.path)
	if err == nil {
		err = json.Unmarshal(b, &s.tasks)
	} else if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return s, err
}

func (s *Scheduler) Add(t Task) (Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, x := range s.tasks {
		if x.CreatedBy == t.CreatedBy {
			n++
		}
	}
	if n >= s.perUser {
		return Task{}, ErrQuota
	}
	if t.DueAt.Before(time.Now()) || t.DueAt.After(time.Now().AddDate(1, 0, 0)) {
		return Task{}, errors.New("due time must be within the next year")
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	t.ID = hex.EncodeToString(b[:])
	s.tasks = append(s.tasks, t)
	return t, s.persist()
}

// persist writes atomically (tmp + fsync + rename), mode 0600.
func (s *Scheduler) persist() error {
	b, err := json.Marshal(s.tasks)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".tasks-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}

// Run fires due tasks every interval until ctx is cancelled.
func (s *Scheduler) Run(ctx context.Context, every time.Duration, fire func(Task) bool) {
	tk := time.NewTicker(every)
	defer tk.Stop()
	for {
		s.fireDue(fire)
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
		}
	}
}

func (s *Scheduler) fireDue(fire func(Task) bool) {
	s.mu.Lock()
	now := time.Now()
	var due, keep []Task
	for _, t := range s.tasks {
		if !t.DueAt.After(now) {
			due = append(due, t)
		} else {
			keep = append(keep, t)
		}
	}
	s.mu.Unlock()
	if len(due) == 0 {
		return
	}
	var retry []Task
	for _, t := range due {
		if !fire(t) && now.Sub(t.DueAt) < giveUpAfter {
			retry = append(retry, t) // e.g. WhatsApp disconnected: try next tick
		}
	}
	s.mu.Lock()
	sent := map[string]bool{}
	for _, t := range due {
		sent[t.ID] = true
	}
	for _, t := range retry {
		delete(sent, t.ID)
	}
	var rest []Task
	for _, t := range s.tasks {
		if !sent[t.ID] {
			rest = append(rest, t)
		}
	}
	s.tasks = rest
	_ = s.persist()
	s.mu.Unlock()
}

// giveUpAfter: a reminder that still cannot be delivered this long after its
// due time is dropped.
const giveUpAfter = 30 * time.Minute

func (s *Scheduler) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.tasks)
}

// List returns a copy of pending tasks.
func (s *Scheduler) List() []Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Task(nil), s.tasks...)
}

// Delete removes a task by id.
func (s *Scheduler) Delete(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, t := range s.tasks {
		if t.ID == id {
			s.tasks = append(s.tasks[:i], s.tasks[i+1:]...)
			return true, s.persist()
		}
	}
	return false, nil
}
