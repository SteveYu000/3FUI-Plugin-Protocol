package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

func revision(value any) (int64, bool) {
	n, ok := value.(float64)
	return int64(n), ok && n >= 0 && n <= 9007199254740991 && n == math.Trunc(n)
}

type snapshot struct {
	lifetime uint64
	rev      int64
	fields   Object
	origin   string
}

func project(src Object, names []string) Object {
	dst := Object{}
	for _, name := range names {
		if value, ok := src[name]; ok {
			dst[name] = value
		}
	}
	return dst
}
func (h *hub) snapshot(id string) (snapshot, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	v, ok := h.surfaces[id]
	return v, ok
}
func (h *hub) update(p Object) error {
	id := str(p["surfaceId"])
	v, ok := revision(p["revision"])
	fields := dict(p["fields"])
	if !ok || id == "" || len(id) > 128 || fields == nil {
		return protocolError("invalid snapshot")
	}
	fields = project(fields, allowedFields)
	for _, k := range allowedFields {
		if val, ok := fields[k].(string); !ok || len(val) > 256 {
			return protocolError("invalid quality fields")
		}
	}
	h.mu.Lock()
	old, exists := h.surfaces[id]
	if exists && old.rev >= v {
		h.mu.Unlock()
		if old.rev == v && sameJSON(fields, old.fields) {
			return nil
		}
		return stale()
	}
	if !exists && len(h.surfaces) >= 128 {
		h.mu.Unlock()
		return errors.New("too many open surfaces")
	}
	lifetime := old.lifetime
	if !exists {
		h.nextSurface++
		lifetime = h.nextSurface
	}
	h.surfaces[id] = snapshot{lifetime: lifetime, rev: v, fields: fields, origin: str(p["origin"])}
	h.mu.Unlock()
	if sameJSON(fields, old.fields) {
		return nil
	}
	for _, s := range h.list {
		m := s.pkg.Manifest
		if p["origin"] == s.id || !slices.Contains(m.Permissions.Events, changed) {
			continue
		}
		filtered := project(fields, m.Permissions.Read)
		if sameJSON(filtered, project(old.fields, m.Permissions.Read)) {
			continue
		}
		s.postEvent(panelChange{id: id, lifetime: lifetime, rev: v, fields: filtered})
	}
	return nil
}
func (x *session) alive() bool {
	s := x.owner
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.live == x && x.ready && !x.stopping && !s.paused && x.peer.ctx.Err() == nil
}
func (x *session) reverse(ctx context.Context, method string, p Object) (any, error) {
	s := x.owner
	h := s.h
	m := s.pkg.Manifest
	g := m.Permissions
	if m.Protocol() != version {
		return nil, reject("legacy plugins cannot call host APIs")
	}
	if _, ok := p["pluginId"]; ok {
		return nil, reject("identity is bound to the session")
	}
	if method == "events/subscribe" || method == "events/unsubscribe" {
		events := stringList(p["events"])
		if len(events) == 0 || !subset(events, g.Events) {
			return nil, reject("event not granted")
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.live != x || x.stopping {
			return nil, stale()
		}
		x.subscribed = method == "events/subscribe" && slices.Contains(events, changed)
		return Object{"events": events}, nil
	}
	if !x.alive() {
		return nil, stale()
	}
	surface := str(p["surfaceId"])
	v, ok := h.snapshot(surface)
	if !ok {
		return nil, stale()
	}
	args := Object{"pluginId": s.id, "generation": x.gen, "surfaceId": surface}
	h.trace("callback", Object{"pluginId": s.id, "generation": x.gen, "method": method, "revision": v.rev})
	switch method {
	case "parameters/get":
		keys := stringList(p["fields"])
		if len(keys) == 0 || !subset(keys, g.Read) {
			return nil, reject("field is not readable")
		}
		args["fields"] = keys
		c, cancel := context.WithTimeout(ctx, h.timeout)
		defer cancel()
		res, err := h.host.call(c, "host/parameters/get", args)
		if err != nil {
			return nil, err
		}
		reply := dict(res)
		rev, valid := revision(reply["revision"])
		current, open := h.snapshot(surface)
		if !valid || !open || current.lifetime != v.lifetime || rev < current.rev || !x.alive() {
			return nil, stale()
		}
		fields := project(dict(reply["fields"]), keys)
		for _, key := range keys {
			text, ok := fields[key].(string)
			if !ok || len(text) > 256 || rev == current.rev && text != current.fields[key] {
				return nil, stale()
			}
		}
		return Object{"revision": rev, "fields": fields}, nil
	case "parameters/set":
		values := dict(p["values"])
		raw := str(values[quality])
		expected, valid := revision(p["expectedRevision"])
		if !slices.Contains(g.Write, quality) || len(values) != 1 || !fieldDecimal.MatchString(raw) {
			return nil, reject("write not granted or value not a CRF")
		}
		number, _ := strconv.ParseFloat(raw, 64)
		if number > 63 || v.fields[allowedFields[0]] != "crf" || v.fields[allowedFields[1]] != "crf" {
			return nil, reject("sample write requires CRF mode and 0..63")
		}
		if !valid || expected != v.rev {
			return nil, stale()
		}
		args["expectedRevision"] = expected
		args["values"] = values
		c, cancel := context.WithTimeout(ctx, h.timeout)
		defer cancel()
		res, err := h.host.call(c, "host/parameters/set", args)
		if err != nil {
			return nil, err
		}
		next, ok := revision(dict(res)["revision"])
		// The desktop publishes the real control text before replying. An
		// acknowledgement is never a snapshot, even if it arrives after close.
		current, open := h.snapshot(surface)
		if !ok || !open || current.lifetime != v.lifetime || current.rev != next ||
			next < expected || next == expected && v.fields[quality] != raw || !x.alive() {
			return nil, stale()
		}
		if next != expected && current.origin != "" && current.origin != s.id {
			return nil, stale()
		}
		if current.fields[allowedFields[0]] != "crf" || current.fields[allowedFields[1]] != "crf" {
			return nil, stale()
		}
		actual := str(current.fields[quality])
		value, err := strconv.ParseFloat(actual, 64)
		if !fieldDecimal.MatchString(actual) || err != nil || value != number {
			return nil, stale()
		}
		s.mu.Lock()
		x.wroteLifetime = current.lifetime
		x.wroteRevision = next
		s.mu.Unlock()
		return Object{"revision": next}, nil
	case "ui/update":
		id := str(p["id"])
		props := dict(p["properties"])
		if !slices.Contains(g.UI, id) || len(props) == 0 {
			return nil, reject("action is not writable")
		}
		for k, val := range props {
			switch k {
			case "text":
				if t := str(val); t == "" || utf8.RuneCountInString(t) > 32 || strings.ContainsAny(t, "\r\n\x00") {
					return nil, protocolError("invalid label")
				}
			case "enabled":
				if _, ok := val.(bool); !ok {
					return nil, protocolError("expected enabled flag")
				}
			default:
				return nil, reject("unsupported property")
			}
		}
		args["id"] = id
		args["properties"] = props
		if q, exists := p["expectedRevision"]; exists {
			r, valid := revision(q)
			if !valid || v.rev != r {
				return nil, stale()
			}
			args["expectedRevision"] = q
		}
		if err := h.host.notify("host/ui", args); err != nil {
			return nil, err
		}
		return Object{"accepted": true}, nil
	default:
		return nil, &rpcError{-32601, "unknown host API"}
	}
}
func (s *slot) invoke(p Object, click snapshot) (any, error) {
	s.op.Lock()
	defer s.op.Unlock()
	m := s.pkg.Manifest
	name := str(p["action"])
	cmd := m.Action(name)
	if cmd == nil {
		return nil, reject("unknown action")
	}
	id := str(p["surfaceId"])
	rev, valid := revision(p["revision"])
	v, exists := s.h.snapshot(id)
	if !valid || !exists || click.lifetime != v.lifetime || click.rev != rev || v.rev != rev {
		return nil, stale()
	}
	if v.fields[allowedFields[0]] != "crf" || v.fields[allowedFields[1]] != "crf" {
		return nil, protocolError("not CRF")
	}
	raw := str(v.fields[quality])
	if n, err := strconv.ParseFloat(raw, 64); !fieldDecimal.MatchString(raw) || err != nil || math.IsInf(n, 0) {
		return nil, protocolError("invalid CRF")
	}
	metric := str(dict(p["values"])["metric"])
	if metric != "vmaf" && metric != "xpsnr" {
		return nil, protocolError("unknown sample metric")
	}
	allowed := false
	for _, f := range m.Fields {
		if f.ID == cmd.Inputs["metric"]["field"] {
			for _, o := range f.Choices {
				if o.ID == metric {
					allowed = true
				}
			}
		}
	}
	if !allowed {
		return nil, protocolError("metric not declared")
	}
	s.mu.Lock()
	inactive := s.live == nil
	s.mu.Unlock()
	if inactive && len(m.Activation.OnActions) > 0 && !slices.Contains(m.Activation.OnActions, name) {
		return nil, reject("action cannot activate this plugin")
	}
	x, err := s.begin()
	if err != nil {
		return nil, err
	}
	if m.Activation.Mode == "oneshot" {
		defer s.stop("completed")
	} else {
		defer s.arm(x)
	}
	before, ok := s.h.snapshot(id)
	if !ok || before.lifetime != v.lifetime || before.rev != rev {
		return nil, stale()
	}
	s.mu.Lock()
	x.calls++
	n := x.calls
	x.wroteLifetime = 0
	s.mu.Unlock()
	token := fmt.Sprintf("%s:%d:%d", s.id, x.gen, n)
	fields := project(v.fields, m.Permissions.Read)
	args := Object{"action": name, "surfaceId": id, "revision": v.rev, "invocationId": "a-" + token, "snapshotId": "s-" + token, "fields": fields, "values": Object{"metric": metric}}
	c, cancel := context.WithTimeout(s.h.ctx, s.h.timeout)
	defer cancel()
	res, err := x.peer.call(c, "action/invoke", args)
	if err != nil {
		var rpc *rpcError
		if !errors.As(err, &rpc) && s.h.ctx.Err() == nil {
			if errors.Is(err, context.DeadlineExceeded) {
				s.h.trace("action-timeout", Object{"pluginId": s.id, "generation": x.gen})
				s.mu.Lock()
				s.faults = append(s.faults, time.Now())
				s.mu.Unlock()
				_ = s.stop("timeout")
			} else {
				s.failed(x, err)
			}
		}
		return nil, err
	}
	if !x.alive() {
		return nil, stale()
	}
	result := dict(res)
	intent := dict(result["intent"])
	data := dict(intent["args"])
	crf, ok := data["crf"].(float64)
	expected, _ := strconv.ParseFloat(raw, 64)
	if !ok || crf != expected || data["metric"] != metric || intent["kind"] != "job.review" || intent["provider"] != cmd.Provider || intent["snapshotId"] != "s-"+token {
		return nil, reject("response does not match sample request")
	}
	final, current := s.h.snapshot(id)
	s.mu.Lock()
	written := x.wroteLifetime == v.lifetime && x.wroteRevision == final.rev
	s.mu.Unlock()
	if !current || final.lifetime != v.lifetime || (final.rev != rev && !written) {
		return nil, stale()
	}
	s.h.trace("invoke", Object{"pluginId": s.id, "action": name, "pid": x.proc.pid, "generation": x.gen, "number": n, "revision": rev})
	// Reconstruct the permitted result. No other plugin-supplied instructions cross the boundary.
	return Object{"pluginId": s.id, "generation": x.gen, "pid": x.proc.pid, "number": n, "revision": rev, "action": name,
		"implementation": x.implementation, "applied": written, "finalRevision": final.rev, "intent": Object{"kind": "job.review", "provider": cmd.Provider, "args": Object{"metric": metric, "crf": crf}, "snapshotId": "s-" + token}}, nil
}
