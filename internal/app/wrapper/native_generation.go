package wrapper

import "sync"

// childGeneration serializes native runtime resets against frame observation
// and event projection. No process or pipe IO may run under this gate.
type childGeneration struct {
	mu      sync.RWMutex
	current int64
}

func (g *childGeneration) id() int64 { g.mu.RLock(); defer g.mu.RUnlock(); return g.current }
func (g *childGeneration) observe(id int64, project func()) bool {
	if g == nil {
		project()
		return true
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.current != id {
		return false
	}
	project()
	return true
}
func (g *childGeneration) prepare(id int64, prepare func() error) error {
	if g == nil {
		return prepare()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := prepare(); err != nil {
		return err
	}
	g.current = id
	return nil
}
