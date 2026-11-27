package daemon

import "os"

func (a *App) effectiveHeadlessBaseEnvLocked() []string {
	if a != nil && len(a.headlessRuntime.BaseEnv) > 0 {
		return append([]string(nil), a.headlessRuntime.BaseEnv...)
	}
	return os.Environ()
}

func (a *App) effectiveHeadlessBaseEnv() []string {
	if a == nil {
		return os.Environ()
	}
	a.mu.Lock()
	env := a.effectiveHeadlessBaseEnvLocked()
	a.mu.Unlock()
	return env
}
