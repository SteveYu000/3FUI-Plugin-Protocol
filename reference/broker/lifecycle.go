package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

type slot struct {
	h       *hub
	id      string
	pkg     *Package
	op      sync.Mutex // serialize this plugin's lifecycle without blocking callback dispatch
	mu      sync.Mutex
	live    *session
	gen     uint64
	idle    *time.Timer
	paused  bool
	state   string
	faults  []time.Time
	events  chan struct{}
	changes map[string]panelChange
}

func (s *slot) status() Object {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.pkg
	v := Object{"pluginId": s.id, "group": groupKey(p), "state": s.state, "generation": s.gen, "mode": p.Manifest.Activation.Mode, "isolation": p.Policy}
	if s.live != nil {
		v["pid"] = s.live.proc.pid
		v["subscribed"] = s.live.subscribed
		v["calls"] = s.live.calls
	}
	return v
}
func (s *slot) lose(x *session, reason string, fault bool) {
	s.mu.Lock()
	if s.live != x {
		s.mu.Unlock()
		return
	}
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	if fault && !x.stopping {
		s.faults = append(s.faults, time.Now())
	}
	s.live = nil
	s.state = "idle"
	if s.paused {
		s.state = "paused"
	}
	s.mu.Unlock()
	x.peer.close()
	data := Object{"pluginId": s.id, "generation": x.gen, "pid": x.proc.pid, "reason": reason}
	s.h.trace("ended", data)
	_ = s.h.host.notify("session/ended", data)
}
func (s *slot) lost(x *session) {
	s.mu.Lock()
	reason := x.stopReason
	s.mu.Unlock()
	if reason != "" {
		s.lose(x, reason, false)
		return
	}
	s.lose(x, "process-exit", true)
}
func (s *slot) isShared() bool {
	p := s.pkg
	return p.Manifest.Entry.Type == "managed" && (p.Policy.Mode == "grouped" || p.Policy.Mode == "shared")
}
func (s *slot) failed(x *session, cause error) {
	s.mu.Lock()
	if s.live != x {
		s.mu.Unlock()
		return
	}
	s.h.trace("failure", Object{"pluginId": s.id, "generation": x.gen, "error": cause.Error()})
	if s.isShared() {
		x.stopping = true
		x.ready = false
		s.state = "quarantined"
		s.paused = true
		if s.idle != nil {
			s.idle.Stop()
		}
		s.mu.Unlock()
		x.peer.close()
		_ = s.h.host.notify("session/ended", Object{"pluginId": s.id, "generation": x.gen, "reason": "quarantined"})
		return
	}
	s.mu.Unlock()
	x.proc.abort()
	x.proc.wait(s.h.grace)
	s.lose(x, "failed", true)
}
func (s *slot) arm(x *session) {
	if s.pkg.Manifest.Activation.Mode != "lazy" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.live != x || !x.ready || x.stopping {
		return
	}
	if s.idle != nil {
		s.idle.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(s.pkg.Manifest.idle(), func() {
		s.op.Lock()
		defer s.op.Unlock()
		s.mu.Lock()
		active := s.live == x && s.idle == timer
		s.mu.Unlock()
		if active {
			_ = s.stop("idle")
		}
	})
	s.idle = timer
}
func (s *slot) begin() (*session, error) {
	s.mu.Lock()
	if s.h.ctx.Err() != nil {
		s.mu.Unlock()
		return nil, closed
	}
	if s.paused {
		s.mu.Unlock()
		return nil, errors.New("plugin paused or quarantined")
	}
	if x := s.live; x != nil {
		if x.ready && !x.stopping {
			s.mu.Unlock()
			return x, nil
		}
		s.mu.Unlock()
		return nil, errors.New("session not ready")
	}
	s.faults = slices.DeleteFunc(s.faults, func(t time.Time) bool { return time.Since(t) > time.Minute })
	if len(s.faults) >= 3 {
		s.state = "blocked"
		s.mu.Unlock()
		return nil, errors.New("repeated failures; use explicit restart")
	}
	s.gen++
	x := &session{owner: s, gen: s.gen, loaded: make(chan error, 1), unloaded: make(chan error, 1)}
	s.state = "starting"
	s.mu.Unlock()
	if err := s.h.attach(x); err != nil {
		s.mu.Lock()
		s.state = "idle"
		s.faults = append(s.faults, time.Now())
		s.mu.Unlock()
		return nil, err
	}
	s.mu.Lock()
	s.live = x
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(s.h.ctx, s.h.timeout)
	defer cancel()
	m := s.pkg.Manifest
	if x.proc.mux {
		if err := x.command(ctx, "load", x.loaded); err != nil {
			if ctx.Err() != nil {
				s.failed(x, err)
			} else {
				x.remove()
				s.lose(x, "module-rejected", true)
			}
			return nil, err
		}
	}
	ident := Object{"pluginId": s.id, "generation": x.gen, "pid": x.proc.pid}
	s.h.trace("starting", ident)
	_ = s.h.host.notify("session/starting", ident)
	hello, err := x.peer.call(ctx, "initialize", Object{"pluginId": s.id, "protocol": m.Protocol(), "sessionId": fmt.Sprintf("%s/%d/%d", s.id, x.gen, x.proc.pid), "generation": x.gen, "capabilities": s.h.capabilities, "grants": m.Permissions})
	if err == nil {
		actions := stringList(dict(hello)["actions"])
		if dict(hello)["protocol"] != m.Protocol() {
			err = errors.New("wrong protocol")
		}
		for _, a := range m.Actions {
			if !slices.Contains(actions, a.ID) {
				err = errors.New("missing action " + a.ID)
			}
		}
	}
	if err != nil {
		if s.isShared() && ctx.Err() == nil {
			c, end := context.WithTimeout(context.Background(), s.h.grace)
			defer end()
			if x.command(c, "unload", x.unloaded) == nil {
				x.remove()
				s.lose(x, "handshake-rejected", true)
			} else {
				s.failed(x, err)
			}
		} else {
			s.failed(x, err)
		}
		return nil, err
	}
	s.mu.Lock()
	if s.live != x || x.stopping || x.peer.ctx.Err() != nil {
		s.mu.Unlock()
		s.lose(x, "lost during initialization", true)
		return nil, closed
	}
	x.implementation = str(dict(dict(hello)["implementation"])["name"])
	if len(x.implementation) > 48 {
		x.implementation = ""
	}
	x.ready = true
	s.state = "running"
	s.mu.Unlock()
	ident["implementation"] = dict(hello)["implementation"]
	s.h.trace("ready", ident)
	s.arm(x)
	return x, nil
}

// Stop is cooperative. An unload failure never kills a shared process implicitly.
func (s *slot) stop(reason string) error {
	s.mu.Lock()
	x := s.live
	if x == nil {
		s.mu.Unlock()
		return nil
	}
	if s.state == "quarantined" {
		s.mu.Unlock()
		return errors.New("plugin did not stop; explicitly restart its entire group if safe")
	}
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	x.stopping = true
	x.ready = false
	x.stopReason = reason
	s.state = "stopping"
	s.changes = nil
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), s.h.grace)
	defer cancel()
	ack, err := x.peer.call(ctx, "shutdown", Object{"reason": reason, "graceMs": s.h.grace.Milliseconds()})
	if err == nil && ack != nil {
		err = errors.New("expected null shutdown acknowledgment")
	}
	if err == nil {
		err = x.peer.notify("exit", Object{})
	}
	if err == nil && x.proc.mux {
		err = x.command(ctx, "unload", x.unloaded)
	}
	if err == nil && !x.proc.mux {
		select {
		case <-x.proc.done:
		case <-ctx.Done():
			err = ctx.Err()
		}
	}
	if err != nil {
		s.failed(x, err)
		if s.isShared() {
			return err
		}
	}
	x.remove()
	s.lose(x, reason, false)
	return nil
}
func (s *slot) control(op string) (Object, error) {
	s.op.Lock()
	defer s.op.Unlock()
	if op == "stop" {
		if e := s.stop("stop"); e != nil {
			return nil, e
		}
		s.mu.Lock()
		s.paused = true
		s.state = "paused"
		s.mu.Unlock()
		return s.status(), nil
	}
	if op == "restart" {
		if e := s.stop("restart"); e != nil {
			return nil, e
		}
	}
	s.mu.Lock()
	if s.state == "quarantined" {
		s.mu.Unlock()
		return nil, errors.New("quarantined")
	}
	s.paused = false
	s.faults = nil
	if s.live == nil {
		s.state = "idle"
	}
	s.mu.Unlock()
	if s.pkg.Manifest.Activation.Mode != "oneshot" {
		if _, e := s.begin(); e != nil {
			return nil, e
		}
	}
	return s.status(), nil
}

// Keep only the newest change per surface. Never hold the registry lock or
// a process write lock while another plugin action is running.
func (s *slot) runEvents() {
	for {
		select {
		case <-s.h.ctx.Done():
			return
		case <-s.events:
			s.mu.Lock()
			pending := s.changes
			s.changes = nil
			s.mu.Unlock()
			for _, data := range pending {
				s.op.Lock()
				s.deliver(data)
				s.op.Unlock()
			}
		}
	}
}

type panelChange struct {
	id       string
	lifetime uint64
	rev      int64
	fields   Object
}

func (s *slot) deliver(data panelChange) {
	id, rev := data.id, data.rev
	if now, ok := s.h.snapshot(id); !ok || now.lifetime != data.lifetime || now.rev != rev || s.h.ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	x, paused := s.live, s.paused
	s.mu.Unlock()
	if x == nil && !paused && slices.Contains(s.pkg.Manifest.Activation.OnEvents, changed) {
		x, _ = s.begin()
	}
	if x == nil {
		return
	}
	s.mu.Lock()
	send := x == s.live && x.subscribed && x.ready && !x.stopping
	s.mu.Unlock()
	if !send {
		return
	}
	if now, ok := s.h.snapshot(id); !ok || now.lifetime != data.lifetime || now.rev != rev {
		return
	}
	if e := x.peer.notify(changed, Object{"surfaceId": id, "revision": rev, "fields": data.fields}); e != nil {
		s.failed(x, e)
		return
	}
	s.arm(x)
	s.h.trace("event", Object{"pluginId": s.id, "generation": x.gen, "surfaceId": id, "revision": rev})
}
func (s *slot) postEvent(data panelChange) {
	id := data.id
	s.mu.Lock()
	if !s.paused && (s.live != nil || s.pkg.Manifest.Activation.Mode == "persistent" || len(s.pkg.Manifest.Activation.OnEvents) > 0) {
		if s.changes == nil {
			s.changes = map[string]panelChange{}
		}
		if _, exists := s.changes[id]; len(s.changes) < 128 || exists {
			s.changes[id] = data
		}
		select {
		case s.events <- struct{}{}:
		default:
		}
	}
	s.mu.Unlock()
}
