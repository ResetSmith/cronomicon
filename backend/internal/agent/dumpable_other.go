//go:build !linux

package agent

// MakeUndumpable does nothing where there is no prctl(2): the agent is
// installed as a service on Linux only (RK-16).
func MakeUndumpable() error { return nil }
