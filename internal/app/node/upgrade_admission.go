package node

import (
	"fmt"
	"strings"
	"sync"
)

// beginBackendUpgrade and StartRun share the admission lock. An upgrade cannot
// race a just-admitted run, and a second upgrade cannot enter while one is busy.
func (m *RunManager) beginBackendUpgrade(backend string) (func(), error) {
	if m == nil {
		return func() {}, nil
	}
	backend = strings.ToLower(strings.TrimSpace(backend))
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.upgrading[backend] {
		return nil, fmt.Errorf("%w: backend %s upgrade in progress", ErrBackendBusy, backend)
	}
	for _, run := range m.runs {
		if run != nil && run.info.Backend == backend {
			return nil, fmt.Errorf("%w: node has active runs for backend %s", ErrBackendBusy, backend)
		}
	}
	if m.activeSessionCheck != nil && m.activeSessionCheck(backend) {
		return nil, fmt.Errorf("%w: node has active interactive sessions for backend %s", ErrBackendBusy, backend)
	}
	if m.upgrading == nil {
		m.upgrading = map[string]bool{}
	}
	m.upgrading[backend] = true
	var once sync.Once
	return func() { once.Do(func() { m.mu.Lock(); delete(m.upgrading, backend); m.mu.Unlock() }) }, nil
}
