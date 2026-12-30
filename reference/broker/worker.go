package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

func suffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

type process struct {
	id       string
	cmd      *exec.Cmd
	tree     processTree
	in, out  *os.File
	pid      int
	mux      bool
	done     chan struct{}
	readDone chan struct{}
	stream   *output
	cancel   context.CancelFunc
	mu       sync.Mutex
	routes   map[string]*session
	dying    bool
	h        *hub
}
type session struct {
	owner            *slot
	gen              uint64
	tag              string
	peer             *peer
	proc             *process
	loaded, unloaded chan error
	subscribed       bool
	ready            bool
	stopping         bool
	stopReason       string
	calls            int
	implementation   string
	wroteLifetime    uint64
	wroteRevision    int64
}

func (h *hub) spawn(key string, p *Package) (*process, error) {
	file, e := p.Manifest.SelectEntry()
	if e != nil {
		return nil, e
	}
	standalone := p.Manifest.Entry.Type == "process"
	path, e := regular(p.Root, file, standalone)
	if e != nil {
		return nil, e
	}
	var cmd *exec.Cmd
	if standalone {
		cmd = exec.Command(path)
		cmd.Dir = p.Root
	} else {
		switch p.Manifest.Entry.Runtime {
		case "dotnet":
			cmd = exec.Command(filepath.Join(h.tools, "dotnet", "Portable.DotNet"+suffix()))
		case "jvm":
			java := filepath.Join(os.Getenv("JAVA_HOME"), "bin", "java"+suffix())
			if os.Getenv("JAVA_HOME") == "" || !filepath.IsAbs(java) {
				return nil, errors.New("JVM host needs JAVA_HOME pointing to Java 17+")
			}
			cmd = exec.Command(java, "-Djava.awt.headless=true", "-Dfile.encoding=UTF-8", "-cp", filepath.Join(h.tools, "jvm", "*"), "threefui.RuntimeHost")
		default:
			return nil, errors.New("unknown runtime")
		}
		cmd.Dir = h.tools
	}
	t, e := before(cmd)
	if e != nil {
		return nil, e
	}
	defer func() {
		if cmd.Process == nil {
			t.close()
		}
	}()
	stdin, writerEnd, e := os.Pipe()
	if e != nil {
		return nil, e
	}
	defer stdin.Close()
	readerEnd, stdout, e := os.Pipe()
	if e != nil {
		writerEnd.Close()
		return nil, e
	}
	defer stdout.Close()
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	if e = cmd.Start(); e != nil {
		readerEnd.Close()
		writerEnd.Close()
		return nil, e
	}
	if e = t.attach(cmd.Process.Pid); e != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		writerEnd.Close()
		readerEnd.Close()
		t.close()
		return nil, e
	}
	ctx, cancel := context.WithCancel(context.Background())
	g := &process{cmd: cmd, id: key, tree: t, pid: cmd.Process.Pid, mux: !standalone, in: writerEnd, out: readerEnd, h: h,
		cancel: cancel, done: make(chan struct{}), readDone: make(chan struct{}), routes: map[string]*session{}}
	g.stream = writer(ctx, g.in, g.abort)
	h.trace("spawn", Object{"group": key, "pid": g.pid})
	go func() {
		defer close(g.readDone)
		if err := readLines(g.out, g.dispatch); err != nil && ctx.Err() == nil {
			// Give a worker that has already closed stdout time to exit by itself.
			select {
			case <-ctx.Done():
			case <-time.After(h.grace):
				g.abort()
			}
		}
	}()
	go func() {
		err := cmd.Wait()
		g.mu.Lock()
		g.dying = true
		cancel()
		// cmd.Wait may finish just before OS job accounting retires the leader.
		// Count again only if the kernel still reports live members.
		left := g.tree.count()
		for n := 0; left > 0 && n < 5; n++ {
			time.Sleep(10 * time.Millisecond)
			left = g.tree.count()
		}
		if left > 0 {
			g.tree.kill()
		}
		g.tree.close()
		g.mu.Unlock()
		g.in.Close()
		select {
		case <-g.readDone:
		case <-time.After(150 * time.Millisecond):
		}
		g.out.Close()
		g.mu.Lock()
		sessions := make([]*session, 0, len(g.routes))
		for _, s := range g.routes {
			sessions = append(sessions, s)
		}
		g.routes = map[string]*session{}
		g.mu.Unlock()
		h.trace("reaped", Object{"pid": g.pid, "group": key, "exitCode": cmd.ProcessState.ExitCode(), "residual": left, "error": message(err)})
		close(g.done)
		for _, s := range sessions {
			s.peer.close()
			s.owner.lost(s)
		}
		h.groupsMu.Lock()
		if h.groups[key] == g {
			delete(h.groups, key)
		}
		h.groupsMu.Unlock()
	}()
	return g, nil
}
func (g *process) abort() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.dying {
		return
	}
	g.dying = true
	g.tree.kill()
	_ = g.cmd.Process.Kill()
}
func (g *process) wait(limit time.Duration) bool {
	select {
	case <-g.done:
		return true
	case <-time.After(limit):
		return false
	}
}
func (g *process) dispatch(frame Object) error {
	g.mu.Lock()
	var s *session
	if g.mux {
		s = g.routes[str(frame["route"])]
	} else {
		s = g.routes["standalone"]
	}
	g.mu.Unlock()
	if s == nil {
		return nil
	}
	if g.mux {
		switch frame["op"] {
		case "route-error":
			go s.owner.failed(s, errors.New("runtime rejected module input"))
			return nil
		case "loaded", "unloaded":
			var err error
			if why := str(frame["error"]); why != "" {
				err = errors.New(why)
			}
			ack := s.loaded
			if frame["op"] == "unloaded" {
				ack = s.unloaded
				owner := s.owner
				owner.mu.Lock()
				unexpected := owner.live == s && !s.stopping
				owner.mu.Unlock()
				if unexpected {
					// The runner has already disposed this module. Wake the
					// pending caller immediately, while keeping other routes.
					owner.h.trace("module-exit", Object{"pluginId": owner.id, "generation": s.gen, "reason": message(err)})
					owner.lose(s, "module-exit", true)
					go s.remove()
					return nil
				}
			}
			select {
			case ack <- err:
			default:
			}
			return nil
		case "frame":
			frame = dict(frame["frame"])
		default:
			return errors.New("unknown runtime envelope")
		}
	}
	err := s.peer.receive(frame)
	if err != nil && g.mux {
		s.peer.close()
		go s.owner.failed(s, err)
		return nil
	}
	return err
}
func (s *session) send(frame Object) error {
	if !s.proc.mux {
		return s.proc.stream.line(frame)
	}
	return s.proc.stream.line(Object{"op": "frame", "route": s.tag, "frame": frame})
}
func (s *session) command(ctx context.Context, op string, ack chan error) error {
	m := s.owner.pkg.Manifest
	rel, err := m.SelectEntry()
	if err != nil {
		return err
	}
	if err = s.proc.stream.line(Object{"op": op, "route": s.tag, "module": filepath.Join(s.owner.pkg.Root, rel), "class": m.Entry.Class, "pluginId": m.ID}); err != nil {
		return err
	}
	select {
	case err := <-ack:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-s.proc.done:
		return closed
	}
}
func (s *session) remove() {
	g := s.proc
	g.mu.Lock()
	if g.routes[s.tag] == s {
		delete(g.routes, s.tag)
	}
	empty := len(g.routes) == 0
	if empty && !g.dying && g.mux {
		_ = g.stream.line(Object{"op": "quit"})
		g.dying = true
	}
	g.mu.Unlock()
	s.peer.close()
	if empty && g.mux && !g.wait(g.h.grace) {
		g.mu.Lock()
		select {
		case <-g.done:
		default:
			g.tree.kill()
			_ = g.cmd.Process.Kill()
		}
		g.mu.Unlock()
		g.wait(g.h.grace)
	}
}
func groupKey(p *Package) string {
	m := p.Manifest
	policy := p.Policy
	if m.Entry.Type == "process" {
		return "exec:" + m.ID
	}
	switch policy.Mode {
	case "grouped":
		return m.Entry.Runtime + ":group:" + policy.Group
	case "shared":
		return m.Entry.Runtime + ":shared"
	default:
		return m.Entry.Runtime + ":private:" + m.ID
	}
}
func (h *hub) attach(s *session) error {
	h.groupsMu.Lock()
	defer h.groupsMu.Unlock()
	key := groupKey(s.owner.pkg)
	g := h.groups[key]
	if g != nil {
		g.mu.Lock()
		dying := g.dying
		g.mu.Unlock()
		if dying {
			if !g.wait(h.grace) {
				return fmt.Errorf("still stopping %s", key)
			}
			g = nil
		}
	}
	if g == nil {
		var err error
		g, err = h.spawn(key, s.owner.pkg)
		if err != nil {
			return err
		}
		h.groups[key] = g
	}
	s.proc = g
	if g.mux {
		s.tag = fmt.Sprintf("%s-%d", s.owner.id, s.gen)
	} else {
		s.tag = "standalone"
	}
	s.peer = newPeer(s.send, s.reverse)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.dying || g.routes[s.tag] != nil {
		s.peer.close()
		return errors.New("worker unavailable or already attached")
	}
	g.routes[s.tag] = s
	return nil
}
