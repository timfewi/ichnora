package core

import (
	"sync"
	"time"
)

// Wrapper identifies the process at the other end of the service socket.
// It is used only to detect disappearance. It cannot authorize an update.
type Wrapper interface {
	Exited() bool
	Close() error
}

// Handles are an optional, bounded acceleration of lease recovery. They never
// enter SQLite or the protocol. After a restart a heartbeat can attach again.
type wrapperSet struct {
	mu     sync.Mutex
	active map[string]*wrapperWatch
	closed bool
}

type wrapperWatch struct {
	process Wrapper
	timer   *time.Timer
	expires time.Time
}

const maxWrapperHandles = 256

func (s *wrapperSet) attach(id string, open func() Wrapper) {
	if open == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	expires := time.Now().Add(leaseSeconds * time.Second)
	if w := s.active[id]; w != nil {
		w.expires = expires
		return
	}
	if len(s.active) >= maxWrapperHandles {
		return
	}
	p := open()
	if p == nil {
		return
	}
	if s.active == nil {
		s.active = make(map[string]*wrapperWatch)
	}
	w := &wrapperWatch{process: p, expires: expires}
	s.active[id] = w
	w.timer = time.AfterFunc(leaseSeconds*time.Second, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.active[id] != w {
			return
		}
		if remaining := time.Until(w.expires); remaining > 0 {
			w.timer.Reset(remaining)
			return
		}
		s.remove(id)
	})
}

func (s *wrapperSet) exited(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.active[id]
	return w != nil && w.process.Exited()
}

func (s *wrapperSet) remove(id string) {
	if w := s.active[id]; w != nil {
		w.timer.Stop()
		_ = w.process.Close()
		delete(s.active, id)
	}
}

func (s *wrapperSet) detach(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.remove(id)
}

// CloseWrappers releases all volatile process handles on service shutdown.
func (c *Core) CloseWrappers() {
	s := &c.wrappers
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for id := range s.active {
		s.remove(id)
	}
}
