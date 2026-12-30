package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

type hub struct {
	root, tools    string
	ctx            context.Context
	cancel         context.CancelFunc
	host           *peer
	byID           map[string]*slot
	list           []*slot
	rejected       []Object
	groupsMu       sync.Mutex
	groups         map[string]*process
	mu             sync.Mutex
	surfaces       map[string]snapshot
	nextSurface    uint64 // internal lifetime only, never sent over 0.4
	timeout, grace time.Duration
	capabilities   []string
	logMu          sync.Mutex
	stopping       atomic.Bool
	ready          atomic.Bool
	finished       chan struct{}
}

func (h *hub) trace(kind string, data Object) {
	h.logMu.Lock()
	defer h.logMu.Unlock()
	path := filepath.Join(h.root, "sessions.jsonl")
	if st, e := os.Stat(path); e == nil && st.Size() >= 2<<20 {
		_ = os.Rename(path, path+".1")
	}
	f, e := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		return
	}
	defer f.Close()
	_ = json.NewEncoder(f).Encode(Object{"time": time.Now().UTC(), "kind": kind, "data": data})
}
func newHub(root, tools string, timeout, grace time.Duration) (*hub, error) {
	idx, err := registry(root)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &hub{ctx: ctx, cancel: cancel, root: root, tools: tools, timeout: timeout, grace: grace,
		groups: map[string]*process{}, byID: map[string]*slot{}, surfaces: map[string]snapshot{}, capabilities: features, finished: make(chan struct{})}
	for id, record := range idx {
		if !record.Enabled {
			continue
		}
		p, e := installed(root, record)
		if e != nil {
			h.rejected = append(h.rejected, Object{"pluginId": id, "reason": e.Error()})
			continue
		}
		s := &slot{h: h, id: id, pkg: p, state: "idle", events: make(chan struct{}, 1)}
		h.byID[id] = s
		h.list = append(h.list, s)
	}
	sort.Slice(h.list, func(i, j int) bool { return h.list[i].id < h.list[j].id })
	return h, nil
}
func (h *hub) close() {
	if !h.stopping.CompareAndSwap(false, true) {
		<-h.finished
		return
	}
	defer close(h.finished)
	h.cancel()
	var wg sync.WaitGroup
	for _, s := range h.list {
		wg.Add(1)
		go func(s *slot) { defer wg.Done(); s.op.Lock(); defer s.op.Unlock(); _ = s.stop("host-exit") }(s)
	}
	wg.Wait()
	h.groupsMu.Lock()
	var left []*process
	for _, g := range h.groups {
		left = append(left, g)
	}
	h.groupsMu.Unlock()
	for _, g := range left {
		g.abort()
		g.wait(h.grace)
	}
	h.trace("closed", Object{"plugins": len(h.list)})
}
func (h *hub) restartGroup(ctx context.Context, s *slot, p Object) (any, error) {
	if !s.isShared() {
		return nil, errors.New("not shared")
	}
	group := groupKey(s.pkg)
	var targets []*slot
	var ids []string
	for _, i := range h.list {
		if groupKey(i.pkg) == group {
			targets = append(targets, i)
			ids = append(ids, i.id)
		}
	}
	confirmed := stringList(p["confirmMembers"])
	slices.Sort(confirmed)
	if !slices.Equal(ids, confirmed) {
		return nil, reject(fmt.Sprintf("confirmMembers must include exactly %v", ids))
	}
	for _, t := range targets {
		t.op.Lock()
		defer t.op.Unlock()
	}
	active := map[string]bool{}
	for _, t := range targets {
		t.mu.Lock()
		active[t.id] = t.live != nil || t == s
		t.mu.Unlock()
		_ = t.stop("group-restart")
	}
	h.groupsMu.Lock()
	g := h.groups[group]
	h.groupsMu.Unlock()
	if g != nil {
		g.abort()
		if !g.wait(h.grace) {
			return nil, errors.New("runtime still active")
		}
	}
	result := []Object{}
	for _, t := range targets {
		if !active[t.id] {
			continue
		}
		t.mu.Lock()
		old := t.live
		t.mu.Unlock()
		if old != nil {
			t.lose(old, "group-restart", false)
		}
		t.mu.Lock()
		t.paused = false
		t.faults = nil
		t.state = "idle"
		t.mu.Unlock()
		// As with plugin/restart, an explicit restart only unpauses a
		// oneshot. No user action exists for a new instance to process.
		if t.pkg.Manifest.Activation.Mode != "oneshot" {
			if _, e := t.begin(); e != nil {
				return nil, e
			}
		}
		result = append(result, t.status())
	}
	return result, nil
}
func (h *hub) activeSlot(p Object) (*slot, error) {
	if !h.ready.Load() || h.stopping.Load() {
		return nil, errors.New("host not active")
	}
	s := h.byID[str(p["pluginId"])]
	if s == nil {
		return nil, protocolError("unknown plugin")
	}
	return s, nil
}

func (h *hub) receive(frame Object) error {
	if frame["method"] != "action/invoke" {
		return h.host.receive(frame)
	}
	// Bind the click in reader order, before scheduling the handler or
	// waiting for an earlier operation on the same plugin.
	click, _ := h.snapshot(str(dict(frame["params"])["surfaceId"]))
	return h.host.receiveWith(frame, func(_ context.Context, _ string, p Object) (any, error) {
		s, err := h.activeSlot(p)
		if err != nil {
			return nil, err
		}
		return s.invoke(p, click)
	})
}

func (h *hub) handle(ctx context.Context, method string, p Object) (any, error) {
	switch method {
	case "initialize":
		if p["protocol"] != version {
			return nil, protocolError("host requires protocol 0.4")
		}
		pkgs := []*Package{}
		for _, s := range h.list {
			pkgs = append(pkgs, s.pkg)
		}
		return Object{"protocol": version, "platform": platform(), "packages": pkgs, "rejected": h.rejected, "capabilities": h.capabilities}, nil
	case "host/ready":
		if h.ready.CompareAndSwap(false, true) {
			var loaded sync.WaitGroup
			for _, s := range h.list {
				loaded.Add(1)
				go func(s *slot) {
					defer loaded.Done()
					if s.pkg.Manifest.Activation.Mode == "persistent" {
						s.op.Lock()
						if _, err := s.begin(); err != nil {
							h.trace("load-error", Object{"pluginId": s.id, "reason": err.Error()})
						}
						s.op.Unlock()
					}
					go s.runEvents()
				}(s)
			}
			loaded.Wait()
		}
		return h.status(), nil
	case "host/snapshot":
		return nil, h.update(p)
	case "host/closed":
		h.mu.Lock()
		id := str(p["surfaceId"])
		delete(h.surfaces, id)
		h.mu.Unlock()
		for _, s := range h.list {
			s.mu.Lock()
			delete(s.changes, id)
			s.mu.Unlock()
		}
		return nil, nil
	case "host/status":
		return h.status(), nil
	case "shutdown":
		h.close()
		return nil, nil
	case "exit":
		h.close()
		return nil, nil
	}
	s, err := h.activeSlot(p)
	if err != nil {
		return nil, err
	}
	switch method {
	case "plugin/start":
		return s.control("start")
	case "plugin/restart":
		return s.control("restart")
	case "plugin/stop":
		return s.control("stop")
	case "group/restart":
		return h.restartGroup(ctx, s, p)
	default:
		return nil, &rpcError{-32601, "unknown method"}
	}
}
func (h *hub) status() []Object {
	result := []Object{}
	for _, s := range h.list {
		result = append(result, s.status())
	}
	return result
}
func (h *hub) serve(in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := make(chan struct{}, 1)
	stream := writer(ctx, out, func() {
		select {
		case stop <- struct{}{}:
		default:
		}
	})
	h.host = newPeer(stream.line, h.handle)
	defer h.host.close()
	defer h.close()
	end := make(chan error, 1)
	go func() {
		end <- readLines(in, func(frame Object) error {
			if frame["method"] == "exit" {
				return io.EOF
			}
			return h.receive(frame)
		})
	}()
	select {
	case err := <-end:
		if err != io.EOF {
			return err
		}
	case <-stop:
		return errors.New("host disconnected")
	}
	return nil
}
