package planner

import "time"

// SetModelTimeout shortens how long a model call may take, for one test.
func SetModelTimeout(d time.Duration) (restore func()) {
	old := modelTimeout
	modelTimeout = d
	return func() { modelTimeout = old }
}

// OnQueued sets fn to run when a start or replan finds another one running and waits its turn.
func (p *Planner) OnQueued(fn func()) { p.queued = fn }
