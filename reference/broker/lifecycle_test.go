package main

// These fixtures run only inside a test binary. A real child process emulates
// a helper such as an encoder. No external tools or files are needed.
import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

const marker = "THREEFUI_OWNED_CHILD_TEST"

func TestMain(m *testing.M) {
	switch os.Getenv(marker) {
	case "cooperate", "hung", "crash", "abandon", "stall-action", "crash-loop", "reject", "malformed":
		if len(os.Args) == 2 && os.Args[1] == "fixture-child" {
			b := make([]byte, 1)
			if _, e := io.ReadFull(os.Stdin, b); e == nil && b[0] == 'Q' {
				os.Exit(0)
			}
			time.Sleep(time.Minute)
			os.Exit(2)
		}
		os.Exit(fixtureWorker(os.Getenv(marker)))
	}
	os.Exit(m.Run())
}
func fixtureWorker(mode string) int {
	file, _ := os.Executable()
	dir := os.Getenv("THREEFUI_OWNED_MARKERS")
	enc := json.NewEncoder(os.Stdout)
	scan := bufio.NewScanner(os.Stdin)
	var child *exec.Cmd
	var stop io.WriteCloser
	for scan.Scan() {
		var f Object
		if json.Unmarshal(scan.Bytes(), &f) != nil {
			return 15
		}
		response := Object{"jsonrpc": "2.0", "id": f["id"]}
		switch f["method"] {
		case "initialize":
			if mode == "reject" {
				response["result"] = Object{"protocol": "0.2"}
				break
			}
			if mode == "malformed" {
				fmt.Fprintln(os.Stdout, "bad-json")
				return 17
			}
			child = exec.Command(file, "fixture-child")
			hideChild(child)
			var err error
			stop, err = child.StdinPipe()
			if err != nil || child.Start() != nil {
				return 16
			}
			if os.WriteFile(filepath.Join(dir, "child.pid"), []byte(strconv.Itoa(child.Process.Pid)), 0600) != nil {
				return 17
			}
			response["result"] = Object{"protocol": version, "actions": []string{"openSample"}, "implementation": Object{"name": "fixture"}}
		case "action/invoke":
			if mode == "crash" || mode == "crash-loop" {
				return 23
			}
			if mode == "stall-action" {
				time.Sleep(60 * time.Second)
				return 18
			}
			response["error"] = Object{"code": -32602, "message": "fixture"}
		case "shutdown":
			if mode == "hung" {
				time.Sleep(60 * time.Second)
				return 19
			}
			if mode != "abandon" && child != nil {
				_, _ = stop.Write([]byte{'Q'})
				_ = stop.Close()
				if child.Wait() != nil {
					return 20
				}
				p := dict(f["params"])
				if n, ok := p["graceMs"].(float64); !ok || n < 100 {
					return 21
				}
				_ = os.WriteFile(filepath.Join(dir, "cooperated"), []byte(str(p["reason"])), 0600)
			}
			response["result"] = nil
		case "exit":
			return 0
		default:
			continue
		}
		if enc.Encode(response) != nil {
			return 22
		}
	}
	return 0
}

func launchFixture(t *testing.T, mode string) (*hub, *slot, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(marker, mode)
	t.Setenv("THREEFUI_OWNED_MARKERS", dir)
	file, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m := testManifest(t)
	m.Entry.Programs = map[string]string{platform(): filepath.Base(file)}
	p := &Package{Manifest: m, Policy: Policy{Mode: "dedicated"}, Root: filepath.Dir(file)}
	h, err := newHub(dir, filepath.Dir(file), 3*time.Second, 800*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	h.host = newPeer(func(f Object) error { return nil }, h.handle)
	s := &slot{h: h, id: m.ID, pkg: p, state: "idle", events: make(chan struct{}, 1)}
	h.list = []*slot{s}
	h.byID[s.id] = s
	h.ready.Store(true)
	if err = h.update(Object{"surfaceId": "A", "revision": float64(1), "fields": testFields("28")}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.close(); h.host.close() })
	return h, s, dir
}
func waitFor(t *testing.T, what string, test func() bool) {
	t.Helper()
	end := time.Now().Add(5 * time.Second)
	for !test() {
		if time.Now().After(end) {
			t.Fatal("deadline: " + what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
func invokeTestAction(s *slot) (any, error) {
	p := testAction()
	v, _ := s.h.snapshot(str(p["surfaceId"]))
	return s.invoke(p, v)
}

func testAction() Object {
	return Object{"pluginId": "org.example.ab-sample", "surfaceId": "A", "action": "openSample", "revision": float64(1), "values": Object{"metric": "xpsnr"}}
}
func fixturePID(t *testing.T, dir string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "child.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, e := strconv.Atoi(string(b))
	if e != nil || pid <= 0 {
		t.Fatal("invalid child PID")
	}
	return pid
}
func TestProcessTree(t *testing.T) {
	for _, mode := range []string{"cooperate", "hung", "crash", "abandon", "stall-action"} {
		t.Run(mode, func(t *testing.T) {
			h, s, dir := launchFixture(t, mode)
			status, err := s.control("start")
			if err != nil {
				t.Fatal(err)
			}
			child := fixturePID(t, dir)
			if !aliveChild(child) {
				t.Fatal("helper missing")
			}
			main := status["pid"].(int)
			switch mode {
			case "crash", "stall-action":
				if mode == "stall-action" {
					h.timeout = 350 * time.Millisecond
				}
				_, err = invokeTestAction(s)
				if err == nil {
					t.Fatal("failure not surfaced")
				}
			case "cooperate":
				result, e := s.control("restart")
				if e != nil || result["generation"] != uint64(2) {
					t.Fatalf("restart: %v %v", result, e)
				}
				why, _ := os.ReadFile(filepath.Join(dir, "cooperated"))
				if string(why) != "restart" {
					t.Fatalf("worker did not reap before restart: %s", why)
				}
				newChild := fixturePID(t, dir)
				if _, e = s.control("stop"); e != nil {
					t.Fatal(e)
				}
				waitFor(t, "restarted helper exit", func() bool { return !aliveChild(newChild) })
			default:
				if _, err = s.control("stop"); err != nil {
					t.Fatal(err)
				}
			}
			waitFor(t, "worker and helper exit", func() bool { return !aliveChild(main) && !aliveChild(child) })
			if mode != "cooperate" {
				if _, err := os.Stat(filepath.Join(dir, "cooperated")); err == nil {
					t.Fatal("fixture unexpectedly cooperated")
				}
			}
			t.Logf("verified main=%d child=%d no live residue", main, child)
		})
	}
}
func TestCrashLoopAndRecovery(t *testing.T) {
	_, s, dir := launchFixture(t, "crash-loop")
	for i := 0; i < 3; i++ {
		if _, err := invokeTestAction(s); err == nil {
			t.Fatal("expected worker exit")
		}
		pid := fixturePID(t, dir)
		waitFor(t, "failed child exit", func() bool { return !aliveChild(pid) })
	}
	if _, err := invokeTestAction(s); err == nil || s.status()["state"] != "blocked" {
		t.Fatal("failed to suppress crash loop")
	}
	t.Setenv(marker, "cooperate")
	status, err := s.control("restart")
	if err != nil || status["state"] != "running" {
		t.Fatal(status, err)
	}
	if _, err = s.control("stop"); err != nil {
		t.Fatal(err)
	}
}
func TestBadHandshake(t *testing.T) {
	for _, mode := range []string{"reject", "malformed"} {
		t.Run(mode, func(t *testing.T) {
			_, s, _ := launchFixture(t, mode)
			if _, err := s.control("start"); err == nil {
				t.Fatal("bad initialization accepted")
			}
			if s.status()["pid"] != nil {
				t.Fatal("rejected process still alive")
			}
		})
	}
}
