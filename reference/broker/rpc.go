package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"unicode/utf8"
)

const maxFrame = 1 << 20

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string  { return e.Message }
func reject(s string) error        { return &rpcError{-32003, s} }
func stale() error                 { return &rpcError{-32009, "stale session or revision"} }
func protocolError(s string) error { return &rpcError{-32602, s} }

var closed = errors.New("connection closed")

type answer struct {
	value any
	err   error
}
type handler func(context.Context, string, Object) (any, error)

// A single reader routes replies immediately. Handler goroutines can issue nested
// RPCs, including requests in the opposite direction while the caller is waiting.
type peer struct {
	ctx     context.Context
	cancel  context.CancelFunc
	mu      sync.Mutex
	pending map[string]chan answer
	next    atomic.Uint64
	slots   chan struct{}
	send    func(Object) error
	handle  handler
}

func newPeer(send func(Object) error, fn handler) *peer {
	ctx, cancel := context.WithCancel(context.Background())
	return &peer{ctx: ctx, cancel: cancel, send: send, handle: fn, pending: map[string]chan answer{}, slots: make(chan struct{}, 32)}
}
func (p *peer) close() { p.cancel() }
func (p *peer) call(ctx context.Context, method string, params any) (any, error) {
	id := fmt.Sprintf("h%d", p.next.Add(1))
	ch := make(chan answer, 1)
	p.mu.Lock()
	if len(p.pending) >= 64 {
		p.mu.Unlock()
		return nil, errors.New("request limit")
	}
	p.pending[id] = ch
	p.mu.Unlock()
	defer func() { p.mu.Lock(); delete(p.pending, id); p.mu.Unlock() }()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if p.ctx.Err() != nil {
		return nil, closed
	}
	if err := p.send(Object{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	select {
	case a := <-ch:
		return a.value, a.err
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-p.ctx.Done():
		return nil, closed
	}
}
func (p *peer) notify(method string, params any) error {
	if p.ctx.Err() != nil {
		return closed
	}
	return p.send(Object{"jsonrpc": "2.0", "method": method, "params": params})
}
func (p *peer) reply(id any, value any, err error) {
	if p.ctx.Err() != nil {
		return
	}
	frame := Object{"jsonrpc": "2.0", "id": id}
	if err != nil {
		var typed *rpcError
		if !errors.As(err, &typed) {
			typed = &rpcError{-32000, err.Error()}
		}
		frame["error"] = typed
	} else {
		frame["result"] = value
	}
	if e := p.send(frame); e != nil {
		p.cancel()
	}
}
func (p *peer) receive(frame Object) error {
	return p.receiveWith(frame, p.handle)
}

func (p *peer) receiveWith(frame Object, handle handler) error {
	if p.ctx.Err() != nil {
		return closed
	}
	if frame["jsonrpc"] != "2.0" {
		return errors.New("invalid JSON-RPC version")
	}
	id, hasID := frame["id"]
	method, hasMethod := frame["method"].(string)
	if hasID {
		if name, ok := id.(string); ok {
			if name == "" || len(name) > 512 {
				return protocolError("invalid id")
			}
		} else if _, ok := revision(id); !ok {
			return protocolError("invalid id")
		}
	}
	if !hasMethod {
		if _, unexpected := frame["method"]; unexpected {
			return protocolError("invalid method")
		}
		_, hasResult := frame["result"]
		_, hasError := frame["error"]
		if !hasID || hasResult == hasError {
			return protocolError("invalid response")
		}
		p.mu.Lock()
		ch := p.pending[str(id)]
		delete(p.pending, str(id))
		p.mu.Unlock()
		if ch != nil {
			if hasError {
				e := dict(frame["error"])
				code, _ := e["code"].(float64)
				ch <- answer{nil, &rpcError{int(code), str(e["message"])}}
			} else {
				ch <- answer{frame["result"], nil}
			}
		}
		return nil
	}
	if method == "" {
		return protocolError("empty method")
	}
	if _, ok := frame["error"]; ok {
		return protocolError("request cannot include error")
	}
	if _, ok := frame["result"]; ok {
		return protocolError("request cannot include result")
	}
	params := dict(frame["params"])
	if _, ok := frame["params"]; ok && params == nil {
		return protocolError("expected named parameters")
	}
	if params == nil {
		params = Object{}
	}
	// Desktop snapshots and closes are ordered state changes, not work
	// items. They do not wait for the peer. In particular, a notification
	// cannot report -32006, so it must not compete for the last work slot.
	if method == "host/snapshot" || method == "host/closed" {
		data, err := handle(p.ctx, method, params)
		if hasID {
			p.reply(id, data, err)
		}
		return nil
	}
	select {
	case p.slots <- struct{}{}:
	default:
		if hasID {
			p.reply(id, nil, &rpcError{-32006, "too many pending calls"})
		}
		return nil
	}
	run := func() {
		defer func() { <-p.slots }()
		data, e := handle(p.ctx, method, params)
		if hasID {
			p.reply(id, data, e)
		}
	}
	// Subscription changes are local and ordered before the next frame.
	// A handler that can block on either peer must run away from this reader.
	if !hasID && method == "ui/update" || method == "events/subscribe" || method == "events/unsubscribe" {
		run()
	} else {
		go run()
	}
	return nil
}

type output struct {
	ch  chan []byte
	ctx context.Context
}

func writer(ctx context.Context, out io.Writer, fail func()) *output {
	o := &output{make(chan []byte, 128), ctx}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case data := <-o.ch:
				n, err := out.Write(data)
				if err != nil || n != len(data) {
					fail()
					return
				}
			}
		}
	}()
	return o
}
func (o *output) line(frame Object) error {
	bytes, e := json.Marshal(frame)
	if e != nil {
		return e
	}
	if len(bytes) >= maxFrame {
		return errors.New("outbound frame too large")
	}
	select {
	case <-o.ctx.Done():
		return closed
	case o.ch <- append(bytes, '\n'):
		return nil
	default:
		return errors.New("writer backlog")
	}
}
func readLines(r io.Reader, f func(Object) error) error {
	scan := bufio.NewScanner(r)
	scan.Buffer(make([]byte, 4096), maxFrame)
	for scan.Scan() {
		var v Object
		if err := json.Unmarshal(scan.Bytes(), &v); !utf8.Valid(scan.Bytes()) || err != nil || v == nil {
			return errors.New("bad protocol frame")
		}
		if err := f(v); err != nil {
			return err
		}
	}
	if err := scan.Err(); err != nil {
		return err
	}
	return io.EOF
}
