package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

func publishPanel(t *testing.T, h *hub, rev float64, value string) {
	t.Helper()
	if err := h.update(Object{"surfaceId": "A", "revision": rev, "fields": testFields(value)}); err != nil {
		t.Fatal(err)
	}
}

func closePanel(t *testing.T, h *hub) {
	t.Helper()
	if _, err := h.handle(h.ctx, "host/closed", Object{"surfaceId": "A"}); err != nil {
		t.Fatal(err)
	}
}

// The desktop can publish or close a panel while the reverse call is pending.
// Deliver replies through the ordinary peer without sleeps or a GUI.
func withCallback(t *testing.T, reply func(*hub) Object) (*hub, *session) {
	t.Helper()
	h, err := newHub(t.TempDir(), "", time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	m := testManifest(t)
	m.Permissions.Write = []string{quality}
	s := &slot{h: h, id: m.ID, pkg: &Package{Manifest: m}, events: make(chan struct{}, 1)}
	x := &session{owner: s, gen: 1, ready: true, peer: newPeer(nil, nil)}
	s.live = x
	h.host = newPeer(func(frame Object) error {
		return h.host.receive(Object{"jsonrpc": "2.0", "id": frame["id"], "result": reply(h)})
	}, h.handle)
	t.Cleanup(func() { x.peer.close(); h.host.close(); h.cancel() })
	return h, x
}

func wantStale(t *testing.T, err error) {
	t.Helper()
	var remote *rpcError
	if !errors.As(err, &remote) || remote.Code != -32009 {
		t.Fatalf("expected -32009, got %v", err)
	}
}

func TestWriteUsesPublishedPanel(t *testing.T) {
	for _, tc := range []struct {
		name, initial, requested, actual string
		ack                              float64
		close, reopen, accepted          bool
	}{
		{"normal", "28", "24.5", "24.5", 2, false, false, true},
		{"formatted", "28", "24.50", "24.5", 2, false, false, true},
		{"same", "24.5", "24.5", "", 1, false, false, true},
		{"changed-without-revision", "28", "24.5", "", 1, false, false, false},
		{"no-snapshot", "28", "24.5", "", 2, false, false, false},
		{"wrong-value", "28", "24.5", "25", 2, false, false, false},
		{"invalid-text", "28", "24.5", "+24.5", 2, false, false, false},
		{"wrong-revision", "28", "24.5", "24.5", 99, false, false, false},
		{"closed", "28", "24.5", "24.5", 2, true, false, false},
		{"reopened", "28", "24.5", "24.5", 2, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, x := withCallback(t, func(h *hub) Object {
				if tc.actual != "" {
					publishPanel(t, h, 2, tc.actual)
				}
				if tc.close {
					closePanel(t, h)
				}
				if tc.reopen {
					publishPanel(t, h, 2, tc.actual)
				}
				return Object{"revision": tc.ack}
			})
			publishPanel(t, h, 1, tc.initial)
			result, err := x.reverse(context.Background(), "parameters/set", Object{
				"surfaceId": "A", "expectedRevision": float64(1), "values": Object{quality: tc.requested},
			})
			if tc.accepted {
				if err != nil || dict(result)["revision"] != int64(tc.ack) || x.wroteLifetime == 0 {
					t.Fatalf("did not confirm %v: %v", result, err)
				}
			} else {
				wantStale(t, err)
				if x.wroteLifetime != 0 {
					t.Fatal("recorded a write for an unmatched confirmation")
				}
			}
			panel, exists := h.snapshot("A")
			if tc.close && !tc.reopen {
				if exists {
					t.Fatal("late response recreated the closed panel")
				}
			} else if tc.actual != "" {
				if !exists || panel.rev != 2 || panel.fields[quality] != tc.actual {
					t.Fatal("confirmation replaced the desktop snapshot")
				}
			} else if !exists || panel.rev != 1 || panel.fields[quality] != tc.initial {
				t.Fatal("confirmation changed the panel without a snapshot")
			}
		})
	}
}

func TestWriteDoesNotClaimOtherEdits(t *testing.T) {
	for _, tc := range []struct{ origin, mode string }{
		{"another.plugin", "crf"},
		{"org.example.ab-sample", "vbr"},
	} {
		t.Run(tc.origin+"-"+tc.mode, func(t *testing.T) {
			h, x := withCallback(t, func(h *hub) Object {
				fields := testFields("24.5")
				fields[allowedFields[0]] = tc.mode
				if err := h.update(Object{"surfaceId": "A", "revision": float64(2), "fields": fields, "origin": tc.origin}); err != nil {
					t.Fatal(err)
				}
				return Object{"revision": float64(2)}
			})
			publishPanel(t, h, 1, "28")
			_, err := x.reverse(h.ctx, "parameters/set", Object{"surfaceId": "A", "expectedRevision": float64(1), "values": Object{quality: "24.5"}})
			wantStale(t, err)
			if x.wroteLifetime != 0 {
				t.Fatal("claimed another edit")
			}
		})
	}
}

func TestQueuedEventAndPreviewCannotFollowReopenedPanel(t *testing.T) {
	h, x := withCallback(t, func(*hub) Object { t.Fatal("unexpected callback"); return nil })
	s := x.owner
	h.list = []*slot{s}
	x.subscribed = true
	x.proc = &process{pid: 1}
	x.peer.send = func(frame Object) error {
		if frame["method"] != "action/invoke" {
			t.Fatalf("stale event delivered: %v", frame)
		}
		p := dict(frame["params"])
		closePanel(t, h)
		publishPanel(t, h, 1, "28")
		result := Object{"intent": Object{"kind": "job.review", "provider": reviewProvider,
			"snapshotId": p["snapshotId"], "args": Object{"metric": "xpsnr", "crf": float64(28)}}}
		return x.peer.receive(Object{"jsonrpc": "2.0", "id": frame["id"], "result": result})
	}
	publishPanel(t, h, 1, "28")
	change := s.changes["A"]
	_, err := invokeTestAction(s)
	wantStale(t, err)
	s.deliver(change)
}

func TestQueuedClickCannotFollowReopenedPanel(t *testing.T) {
	h, x := withCallback(t, func(*hub) Object { return nil })
	s := x.owner
	h.byID[s.id] = s
	h.ready.Store(true)
	publishPanel(t, h, 1, "28")
	replies := make(chan Object, 1)
	h.host.send = func(f Object) error { replies <- f; return nil }
	x.proc = &process{pid: 1}
	x.peer.send = func(f Object) error {
		return x.peer.receive(Object{"jsonrpc": "2.0", "id": f["id"], "error": Object{"code": float64(-32003), "message": "queued click reached plugin"}})
	}

	// Another operation keeps the slot busy while a close and reopen pass
	// through the reader. Both windows happen to use revision 1.
	s.op.Lock()
	err := h.receive(Object{"jsonrpc": "2.0", "id": "queued", "method": "action/invoke", "params": testAction()})
	closePanel(t, h)
	publishPanel(t, h, 1, "28")
	s.op.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	select {
	case reply := <-replies:
		rpc, ok := reply["error"].(*rpcError)
		if !ok || rpc.Code != -32009 || x.calls != 0 {
			t.Fatalf("old click transferred to replacement panel: %v (calls=%d)", reply, x.calls)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("queued click did not complete")
	}
}

func TestReadChecksPanelAndFields(t *testing.T) {
	for _, tc := range []struct {
		name            string
		fields          Object
		close, accepted bool
	}{
		{"valid", testFields("28"), false, true},
		{"closed", testFields("28"), true, false},
		{"missing", Object{}, false, false},
		{"not-text", Object{quality: 28}, false, false},
		{"different", testFields("27"), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, x := withCallback(t, func(h *hub) Object {
				if tc.close {
					closePanel(t, h)
				}
				return Object{"revision": float64(1), "fields": tc.fields}
			})
			publishPanel(t, h, 1, "28")
			out, err := x.reverse(h.ctx, "parameters/get", Object{"surfaceId": "A", "fields": []string{quality}})
			if !tc.accepted {
				wantStale(t, err)
			} else if err != nil || !sameJSON(dict(out)["fields"], Object{quality: "28"}) {
				t.Fatal(out, err)
			}
		})
	}
}

func TestPanelStateAtCapacity(t *testing.T) {
	h, err := newHub(t.TempDir(), "", time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer h.cancel()
	var replies []Object
	p := newPeer(func(f Object) error { replies = append(replies, f); return nil }, h.handle)
	defer p.close()
	publishPanel(t, h, 1, "28")
	for i := 0; i < cap(p.slots); i++ {
		p.slots <- struct{}{}
	}
	receive := func(method string, params Object, id string) {
		t.Helper()
		frame := Object{"jsonrpc": "2.0", "method": method, "params": params}
		if id != "" {
			frame["id"] = id
		}
		if err := p.receive(frame); err != nil {
			t.Fatal(err)
		}
	}
	receive("host/status", Object{}, "busy")
	if len(replies) != 1 || replies[0]["error"].(*rpcError).Code != -32006 {
		t.Fatal(replies)
	}
	receive("host/snapshot", Object{"surfaceId": "A", "revision": float64(2), "fields": testFields("27")}, "")
	if s, ok := h.snapshot("A"); !ok || s.rev != 2 {
		t.Error("snapshot dropped at capacity")
	}
	receive("host/closed", Object{"surfaceId": "A"}, "")
	if _, ok := h.snapshot("A"); ok {
		t.Error("close dropped at capacity")
	}
	if len(replies) != 1 {
		t.Fatal("answered notification")
	}
}

func TestRestartGroupLeavesOneshotIdle(t *testing.T) {
	h, err := newHub(t.TempDir(), "", time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer h.cancel()
	m := testManifest(t)
	m.Entry = Entry{Type: "managed", Transport: "stdio", Runtime: "dotnet", Module: "sample.dll", Class: "Demo.Worker"}
	m.Activation = Activation{Mode: "oneshot"}
	pkg := &Package{Manifest: m, Policy: Policy{Mode: "shared"}}
	s := &slot{h: h, id: m.ID, pkg: pkg, state: "paused", paused: true}
	h.list = []*slot{s}
	state, err := h.restartGroup(h.ctx, s, Object{"confirmMembers": []string{m.ID}})
	if err != nil {
		t.Fatal(err)
	}
	rows := state.([]Object)
	if len(rows) != 1 || rows[0]["state"] != "idle" || s.live != nil || s.gen != 0 || s.paused {
		t.Fatal(state)
	}
}
