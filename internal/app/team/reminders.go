package team

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	remindersLedgerFile    = "team-reminders.json"
	maxReminderLogEntries  = 500
	defaultReminderListCap = 50
)

type ReminderStatus string

const (
	ReminderActive   ReminderStatus = "active"
	ReminderFired    ReminderStatus = "fired"
	ReminderCanceled ReminderStatus = "canceled"
)

type Reminder struct {
	ID            string         `json:"id"`
	ProjectID     string         `json:"projectId"`
	RoleID        string         `json:"roleId"`
	Target        string         `json:"target"`
	TaskID        string         `json:"taskId,omitempty"`
	Message       string         `json:"message"`
	FireAt        time.Time      `json:"fireAt"`
	RepeatEveryMs int64          `json:"repeatEveryMs,omitempty"`
	Repeat        string         `json:"repeat,omitempty"`
	Status        ReminderStatus `json:"status"`
	FireSeq       int            `json:"fireSeq"`
	LastFiredAt   time.Time      `json:"lastFiredAt,omitempty"`
	CreatedAt     time.Time      `json:"createdAt"`
	UpdatedAt     time.Time      `json:"updatedAt"`
}

type ReminderLogEntry struct {
	ID         string    `json:"id"`
	ReminderID string    `json:"reminderId"`
	ProjectID  string    `json:"projectId"`
	RoleID     string    `json:"roleId"`
	Event      string    `json:"event"`
	Detail     string    `json:"detail,omitempty"`
	At         time.Time `json:"at"`
}

type DueReminder struct {
	Reminder Reminder `json:"reminder"`
	FireSeq  int      `json:"fireSeq"`
}

type ReminderScheduleRequest struct {
	ProjectID   string
	RoleID      string
	Target      string
	TaskID      string
	Message     string
	In          time.Duration
	At          time.Time
	RepeatEvery time.Duration
}

type ReminderUpdateRequest struct {
	Target      *string
	TaskID      *string
	Message     *string
	In          *time.Duration
	At          *time.Time
	RepeatEvery *time.Duration
}

type reminderStoreDisk struct {
	Reminders []Reminder         `json:"reminders"`
	Logs      []ReminderLogEntry `json:"logs,omitempty"`
}

// ReminderStore persists agent-scheduled one-shot and repeating reminders in
// `<stateDir>/team-reminders.json` without modifying the 12-table SQLite schema.
type ReminderStore struct {
	mu        sync.Mutex
	filePath  string
	now       func() time.Time
	reminders map[string]*Reminder
	logs      []ReminderLogEntry
}

func NewReminderStore(stateDir string, now func() time.Time) *ReminderStore {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	var filePath string
	if dir := strings.TrimSpace(stateDir); dir != "" {
		filePath = filepath.Join(filepath.Clean(dir), remindersLedgerFile)
	}
	s := &ReminderStore{
		filePath:  filePath,
		now:       now,
		reminders: map[string]*Reminder{},
	}
	s.loadLocked()
	return s
}

func (s *ReminderStore) loadLocked() {
	if s.filePath == "" {
		return
	}
	raw, err := os.ReadFile(s.filePath)
	if err != nil {
		return
	}
	var disk reminderStoreDisk
	if err := json.Unmarshal(raw, &disk); err != nil {
		return
	}
	for i := range disk.Reminders {
		r := disk.Reminders[i]
		if strings.TrimSpace(r.ID) == "" {
			continue
		}
		cp := r
		s.reminders[r.ID] = &cp
	}
	if len(disk.Logs) > maxReminderLogEntries {
		disk.Logs = disk.Logs[len(disk.Logs)-maxReminderLogEntries:]
	}
	s.logs = append([]ReminderLogEntry(nil), disk.Logs...)
}

func (s *ReminderStore) saveLocked() error {
	if s.filePath == "" {
		return nil
	}
	dir := filepath.Dir(s.filePath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	rems := make([]Reminder, 0, len(s.reminders))
	for _, r := range s.reminders {
		rems = append(rems, *r)
	}
	sort.Slice(rems, func(i, j int) bool {
		if rems[i].CreatedAt.Equal(rems[j].CreatedAt) {
			return rems[i].ID < rems[j].ID
		}
		return rems[i].CreatedAt.Before(rems[j].CreatedAt)
	})
	logs := s.logs
	if len(logs) > maxReminderLogEntries {
		logs = logs[len(logs)-maxReminderLogEntries:]
	}
	payload, err := json.MarshalIndent(reminderStoreDisk{
		Reminders: rems,
		Logs:      logs,
	}, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".team-reminders-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, wErr := tmp.Write(payload); wErr != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return wErr
	}
	if cErr := tmp.Close(); cErr != nil {
		_ = os.Remove(tmpName)
		return cErr
	}
	return os.Rename(tmpName, s.filePath)
}

func (s *ReminderStore) appendLogLocked(reminderID, projectID, roleID, event, detail string, at time.Time) {
	s.logs = append(s.logs, ReminderLogEntry{
		ID:         NewID("rlog"),
		ReminderID: reminderID,
		ProjectID:  projectID,
		RoleID:     roleID,
		Event:      event,
		Detail:     compactLine(detail, 140),
		At:         at.UTC(),
	})
	if len(s.logs) > maxReminderLogEntries {
		s.logs = s.logs[len(s.logs)-maxReminderLogEntries:]
	}
}

func ParseReminderDuration(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, fmt.Errorf("empty duration")
	}
	if strings.HasSuffix(raw, "d") && !strings.ContainsAny(raw, "hms") {
		daysStr := strings.TrimSuffix(raw, "d")
		if days, err := strconv.Atoi(daysStr); err == nil && days > 0 {
			return time.Duration(days) * 24 * time.Hour, nil
		}
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid duration %q", raw)
	}
	return d, nil
}

func (s *ReminderStore) Schedule(req ReminderScheduleRequest) (Reminder, error) {
	if s == nil {
		return Reminder{}, fmt.Errorf("reminder store unavailable")
	}
	projectID := strings.TrimSpace(req.ProjectID)
	roleID := strings.TrimSpace(req.RoleID)
	msg := strings.TrimSpace(req.Message)
	if projectID == "" || roleID == "" || msg == "" {
		return Reminder{}, fmt.Errorf("%w: project, role, and message are required", ErrInvalidArgument)
	}
	now := s.now().UTC()
	var fireAt time.Time
	switch {
	case !req.At.IsZero():
		fireAt = req.At.UTC()
	case req.In > 0:
		fireAt = now.Add(req.In)
	default:
		return Reminder{}, fmt.Errorf("%w: either --in or --at is required", ErrInvalidArgument)
	}
	if req.RepeatEvery < 0 {
		return Reminder{}, fmt.Errorf("%w: repeat interval must be positive", ErrInvalidArgument)
	}
	target := strings.TrimSpace(req.Target)
	if target == "" {
		target = "#group"
	}
	rem := Reminder{
		ID:            NewID("rem"),
		ProjectID:     projectID,
		RoleID:        roleID,
		Target:        target,
		TaskID:        strings.TrimSpace(req.TaskID),
		Message:       msg,
		FireAt:        fireAt,
		RepeatEveryMs: req.RepeatEvery.Milliseconds(),
		Status:        ReminderActive,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if req.RepeatEvery > 0 {
		rem.Repeat = req.RepeatEvery.String()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.reminders[rem.ID] = &rem
	s.appendLogLocked(rem.ID, projectID, roleID, "scheduled", msg, now)
	if err := s.saveLocked(); err != nil {
		return Reminder{}, err
	}
	return rem, nil
}

func (s *ReminderStore) List(projectID, roleID string, includeInactive bool) []Reminder {
	if s == nil {
		return nil
	}
	projectID = strings.TrimSpace(projectID)
	roleID = strings.TrimSpace(roleID)
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Reminder, 0)
	for _, r := range s.reminders {
		if projectID != "" && r.ProjectID != projectID {
			continue
		}
		if roleID != "" && r.RoleID != roleID {
			continue
		}
		if !includeInactive && r.Status != ReminderActive {
			continue
		}
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].FireAt.Equal(out[j].FireAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].FireAt.Before(out[j].FireAt)
	})
	return out
}

func (s *ReminderStore) mutateLocked(id, projectID, callerRoleID string, allowOverride bool, fn func(r *Reminder, now time.Time) (event, detail string, err error)) (Reminder, error) {
	id = strings.TrimSpace(id)
	projectID = strings.TrimSpace(projectID)
	if id == "" {
		return Reminder{}, fmt.Errorf("%w: reminder id is required", ErrInvalidArgument)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.reminders[id]
	if !ok || (projectID != "" && r.ProjectID != projectID) {
		return Reminder{}, ErrNotFound
	}
	if callerRoleID != "" && r.RoleID != callerRoleID && !allowOverride {
		return Reminder{}, fmt.Errorf("%w: reminder belongs to role %s", ErrForbidden, r.RoleID)
	}
	now := s.now().UTC()
	ev, detail, err := fn(r, now)
	if err != nil {
		return Reminder{}, err
	}
	r.UpdatedAt = now
	s.appendLogLocked(r.ID, r.ProjectID, r.RoleID, ev, detail, now)
	if err := s.saveLocked(); err != nil {
		return Reminder{}, err
	}
	return *r, nil
}

func (s *ReminderStore) Snooze(id, projectID, callerRoleID string, allowOverride bool, by time.Duration, until time.Time) (Reminder, error) {
	if s == nil {
		return Reminder{}, fmt.Errorf("reminder store unavailable")
	}
	return s.mutateLocked(id, projectID, callerRoleID, allowOverride, func(r *Reminder, now time.Time) (string, string, error) {
		if r.Status == ReminderCanceled {
			return "", "", fmt.Errorf("%w: reminder already canceled", ErrInvalidArgument)
		}
		var nextAt time.Time
		switch {
		case !until.IsZero():
			nextAt = until.UTC()
		case by > 0:
			base := now
			if r.Status == ReminderActive && r.FireAt.After(base) {
				base = r.FireAt
			}
			nextAt = base.Add(by)
		default:
			return "", "", fmt.Errorf("%w: either --in or --at is required to snooze", ErrInvalidArgument)
		}
		r.FireAt = nextAt
		r.Status = ReminderActive
		return "snoozed", nextAt.Format(time.RFC3339), nil
	})
}

func (s *ReminderStore) Update(id, projectID, callerRoleID string, allowOverride bool, req ReminderUpdateRequest) (Reminder, error) {
	if s == nil {
		return Reminder{}, fmt.Errorf("reminder store unavailable")
	}
	return s.mutateLocked(id, projectID, callerRoleID, allowOverride, func(r *Reminder, now time.Time) (string, string, error) {
		if r.Status == ReminderCanceled {
			return "", "", fmt.Errorf("%w: cannot update canceled reminder", ErrInvalidArgument)
		}
		if req.Target != nil {
			t := strings.TrimSpace(*req.Target)
			if t == "" {
				t = "#group"
			}
			r.Target = t
		}
		if req.TaskID != nil {
			r.TaskID = strings.TrimSpace(*req.TaskID)
		}
		if req.Message != nil {
			msg := strings.TrimSpace(*req.Message)
			if msg == "" {
				return "", "", fmt.Errorf("%w: message cannot be empty", ErrInvalidArgument)
			}
			r.Message = msg
		}
		if req.At != nil && !req.At.IsZero() {
			r.FireAt = req.At.UTC()
			r.Status = ReminderActive
		} else if req.In != nil && *req.In > 0 {
			r.FireAt = now.Add(*req.In)
			r.Status = ReminderActive
		}
		if req.RepeatEvery != nil {
			if *req.RepeatEvery < 0 {
				return "", "", fmt.Errorf("%w: negative repeat duration", ErrInvalidArgument)
			}
			r.RepeatEveryMs = req.RepeatEvery.Milliseconds()
			if *req.RepeatEvery > 0 {
				r.Repeat = req.RepeatEvery.String()
			} else {
				r.Repeat = ""
			}
		}
		return "updated", r.Message, nil
	})
}

func (s *ReminderStore) Cancel(id, projectID, callerRoleID string, allowOverride bool) (Reminder, error) {
	if s == nil {
		return Reminder{}, fmt.Errorf("reminder store unavailable")
	}
	return s.mutateLocked(id, projectID, callerRoleID, allowOverride, func(r *Reminder, _ time.Time) (string, string, error) {
		r.Status = ReminderCanceled
		return "canceled", r.Message, nil
	})
}

// CancelByTask cancels all active reminders in projectID bound to taskID or taskRef.
func (s *ReminderStore) CancelByTask(projectID, taskID, taskRef, reason string) int {
	if s == nil {
		return 0
	}
	projectID = strings.TrimSpace(projectID)
	taskID = strings.TrimSpace(taskID)
	taskRef = strings.TrimSpace(taskRef)
	if projectID == "" || (taskID == "" && taskRef == "") {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().UTC()
	canceled := 0
	for _, r := range s.reminders {
		if r == nil || r.ProjectID != projectID || r.Status != ReminderActive {
			continue
		}
		matchTask := taskID != "" && strings.TrimSpace(r.TaskID) == taskID
		matchRef := taskRef != "" && strings.EqualFold(strings.TrimSpace(r.Target), taskRef)
		if !matchTask && !matchRef {
			continue
		}
		r.Status = ReminderCanceled
		r.UpdatedAt = now
		s.appendLogLocked(r.ID, r.ProjectID, r.RoleID, "canceled", firstNonEmpty(strings.TrimSpace(reason), "task_terminal"), now)
		canceled++
	}
	if canceled > 0 {
		_ = s.saveLocked()
	}
	return canceled
}

func (s *ReminderStore) GetLog(projectID, reminderID string, limit int) []ReminderLogEntry {
	if s == nil {
		return nil
	}
	if limit <= 0 {
		limit = defaultReminderListCap
	}
	projectID = strings.TrimSpace(projectID)
	reminderID = strings.TrimSpace(reminderID)
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []ReminderLogEntry
	for i := len(s.logs) - 1; i >= 0; i-- {
		entry := s.logs[i]
		if projectID != "" && entry.ProjectID != projectID {
			continue
		}
		if reminderID != "" && entry.ReminderID != reminderID {
			continue
		}
		out = append(out, entry)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func (s *ReminderStore) PopDue(now time.Time) []DueReminder {
	if s == nil {
		return nil
	}
	if now.IsZero() {
		now = s.now().UTC()
	} else {
		now = now.UTC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var due []DueReminder
	changed := false
	for _, r := range s.reminders {
		if r.Status != ReminderActive || r.FireAt.After(now) {
			continue
		}
		changed = true
		r.FireSeq++
		r.LastFiredAt = now
		r.UpdatedAt = now
		dueCopy := *r
		due = append(due, DueReminder{Reminder: dueCopy, FireSeq: r.FireSeq})
		if r.RepeatEveryMs > 0 {
			interval := time.Duration(r.RepeatEveryMs) * time.Millisecond
			next := r.FireAt.Add(interval)
			for !next.After(now) {
				next = next.Add(interval)
			}
			r.FireAt = next
			r.Status = ReminderActive
		} else {
			r.Status = ReminderFired
		}
		s.appendLogLocked(r.ID, r.ProjectID, r.RoleID, "fired", r.Message, now)
	}
	if changed {
		sort.Slice(due, func(i, j int) bool {
			return due[i].Reminder.ID < due[j].Reminder.ID
		})
		_ = s.saveLocked()
	}
	return due
}
