package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

const referenceManifest = `{"id":"org.example.ab-sample","name":"样本编码","version":"0.4.0","protocols":["0.4"],"entry":{"type":"process","transport":"stdio","programs":{"win-x64":"win-x64/sample.exe","linux-x64":"linux-x64/sample"}},"requires":["fields.enum/1","jobs.review/1","parameters.read/1","events/1","ui.update/1","lifecycle/1"],"permissions":{"readFields":["video.quality.mode","video.quality.rate","video.quality.value"],"reviewJobs":["ab-av1.sample/1"],"events":["parameters.changed"],"updateActions":["openSample"],"writeFields":[]},"fields":[{"id":"metric","type":"enum","label":"评测指标","default":"vmaf","choices":[{"id":"vmaf","label":"VMAF"},{"id":"xpsnr","label":"XPSNR"}]}],"actions":[{"id":"openSample","label":"样本编码","needs":["jobs.review/1"],"provider":"ab-av1.sample/1","inputs":{"metric":{"field":"metric"},"crf":{"host":"video.quality.value"}}}],"placements":[{"id":"qualityTools","target":"params.video.quality.value","position":"right","fallback":["below"],"order":100,"visibleWhen":{"all":[{"field":"video.quality.mode","eq":"crf"},{"field":"video.quality.rate","eq":"crf"}]},"content":[{"field":"metric"},{"action":"openSample"}]},{"id":"settings","target":"settings.plugin","position":"body","content":[{"field":"metric"}]}],"activation":{"mode":"persistent","onActions":["openSample"]},"isolation":{"mode":"auto"}}`

func testManifest(t *testing.T) Manifest {
	t.Helper()
	m, e := decodeManifest([]byte(referenceManifest))
	if e != nil {
		t.Fatal(e)
	}
	return m
}
func testFields(crf string) Object {
	return Object{allowedFields[0]: "crf", allowedFields[1]: "crf", quality: crf}
}
func TestContract(t *testing.T) {
	for name, modify := range map[string]func(*Manifest){
		"unknown host capability":  func(m *Manifest) { m.Requires = []string{"shell/1"} },
		"unknown event":            func(m *Manifest) { m.Permissions.Events = []string{"system.*"} },
		"foreign UI key":           func(m *Manifest) { m.Permissions.UI = []string{"notDeclared"} },
		"unauthorized condition":   func(m *Manifest) { m.Placements[0].Visible.All[0].Field = "private" },
		"unknown write":            func(m *Manifest) { m.Permissions.Write = []string{"cmd"} },
		"undeclared action":        func(m *Manifest) { m.Activation.OnActions = []string{"notDeclared"} },
		"process cannot be shared": func(m *Manifest) { m.Isolation.Mode = "shared" },
		"invalid group":            func(m *Manifest) { m.Isolation = Policy{Mode: "grouped", Group: "../bad"} },
		"absolute program":         func(m *Manifest) { m.Entry.Programs["linux-x64"] = "/bin/sample" },
		"unsafe id":                func(m *Manifest) { m.ID = ".." },
		"unknown module": func(m *Manifest) {
			m.Entry = Entry{Type: "managed", Runtime: "xyz", Transport: "stdio", Module: "a.dll", Class: "Demo.Plugin"}
		},
		"legacy write":        func(m *Manifest) { m.Protocols = []string{"0.3"}; m.Permissions.Write = []string{quality} },
		"oneshot event":       func(m *Manifest) { m.Activation = Activation{Mode: "oneshot", OnEvents: []string{changed}} },
		"invalid idle":        func(m *Manifest) { m.Activation = Activation{Mode: "lazy", Idle: 1} },
		"missing field":       func(m *Manifest) { m.Fields = nil },
		"duplicate placement": func(m *Manifest) { m.Placements[1].ID = m.Placements[0].ID },
		"too many placements": func(m *Manifest) { m.Placements = make([]Placement, 33) },
		"unknown provider":    func(m *Manifest) { m.Actions[0].Provider = "exec" },
	} {
		t.Run(name, func(t *testing.T) {
			m := testManifest(t)
			modify(&m)
			b, _ := json.Marshal(m)
			if _, e := decodeManifest(b); e == nil {
				t.Fatal("accepted invalid contract")
			}
		})
	}
	if _, e := decodeManifest([]byte(strings.Replace(referenceManifest, "{", "{\"surprise\":1,", 1))); e == nil {
		t.Fatal("unknown field accepted")
	}
	m := testManifest(t)
	m.Entry.Programs = map[string]string{"other-arm64": "app"}
	if _, e := m.SelectEntry(); e == nil {
		t.Fatal("wrong architecture")
	}
}

func TestArchiveBoundaries(t *testing.T) {
	for i, names := range [][]string{
		{"../escape"}, {"/escape"}, {"a\\b"}, {"./app"}, {"a/../../b"}, {"C:/app"}, {"NUL.txt"}, {"a./file"}, {"a:"}, {"foo", "FOO"}, {"x", "x"}, {"src/link"}, {"sub//file"},
	} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			d := t.TempDir()
			path := filepath.Join(d, "f.3fuipkg")
			out, _ := os.Create(path)
			zipOut := zip.NewWriter(out)
			for _, name := range names {
				head := &zip.FileHeader{Name: name}
				if name == "src/link" {
					head.SetMode(os.ModeSymlink | 0777)
				}
				data, e := zipOut.CreateHeader(head)
				if e != nil {
					t.Fatal(e)
				}
				_, _ = io.WriteString(data, "content")
			}
			if zipOut.Close() != nil || out.Close() != nil {
				t.Fatal("zip fixture")
			}
			incoming := filepath.Join(d, "staging")
			if err := os.Mkdir(incoming, 0700); err != nil {
				t.Fatal(err)
			}
			if extract(path, incoming) == nil {
				t.Fatal("unsafe archive accepted", names)
			}
			if _, err := os.Stat(filepath.Join(d, "escape")); !os.IsNotExist(err) {
				t.Fatal("escaped archive")
			}
		})
	}
}

func TestInstallReviewUpdateRollback(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "host")
	dir := filepath.Join(base, "plugin")
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	m := testManifest(t)
	target := "sample" + suffix()
	m.Entry.Programs = map[string]string{platform(): target}
	content := []byte("MZfixture")
	if runtime.GOOS == "linux" {
		content = []byte("\x7fELFfixture")
	}
	if err := os.WriteFile(filepath.Join(dir, target), content, 0700); err != nil {
		t.Fatal(err)
	}
	install := func(v string) string {
		m.Version = v
		if e := writeJSON(filepath.Join(dir, "plugin.json"), m); e != nil {
			t.Fatal(e)
		}
		p := filepath.Join(base, v+".3fuipkg")
		if e := packPackage(dir, p); e != nil {
			t.Fatal(e)
		}
		before, _ := registry(root)
		a, e := scanArchive(root, p, false)
		if e != nil {
			t.Fatal(e)
		}
		after, _ := registry(root)
		if !sameJSON(before, after) {
			t.Fatal("inspect mutates registry")
		}
		r, e := scanArchive(root, p, true)
		if e != nil {
			t.Fatal(e)
		}
		if r["enabled"] != false || r["digest"] != a["digest"] {
			t.Fatal("install must be disabled")
		}
		return str(r["digest"])
	}
	runOp := func(args ...string) error { return run(root, base, time.Second, time.Second, args) }
	d1 := install("0.4.0")
	if runOp("enable", m.ID, "unknown") == nil {
		t.Fatal("wrong approval")
	}
	if err := runOp("enable", m.ID, d1); err != nil {
		t.Fatal(err)
	}
	if runOp("remove", m.ID) == nil {
		t.Fatal("removed enabled")
	}
	lock, err := lockIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	if runOp("disable", m.ID) == nil {
		t.Fatal("exclusive lock not observed")
	}
	_ = lock.Close()
	d2 := install("0.4.1")
	d3 := install("0.4.2")
	if _, e := os.Stat(installDir(root, d1)); !os.IsNotExist(e) {
		t.Fatal("unreferenced package not pruned")
	}
	if err = runOp("enable", m.ID, d3); err != nil {
		t.Fatal(err)
	}
	if err = runOp("rollback", m.ID); err != nil {
		t.Fatal(err)
	}
	reg, err := registry(root)
	if err != nil || reg[m.ID].Enabled || reg[m.ID].Digest != d2 || reg[m.ID].Previous.Digest != d3 {
		t.Fatal("unsafe rollback")
	}
	data := filepath.Join(root, "data", m.ID, "options.json")
	if err = writeJSON(data, Object{"metric": "xpsnr"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(installDir(root, d2), target)
	if e := os.WriteFile(path, append(content, 0), 0700); e != nil {
		t.Fatal(e)
	}
	if runOp("enable", m.ID, d2) == nil {
		t.Fatal("tamper not noticed")
	}
	if e := os.WriteFile(path, content, 0700); e != nil {
		t.Fatal(e)
	}
	if err = runOp("remove", m.ID); err != nil {
		t.Fatal(err)
	}
	if _, e := os.Stat(data); e != nil {
		t.Fatal("user data removed")
	}
	if _, e := os.Stat(path); !os.IsNotExist(e) {
		t.Fatal("binary retained")
	}
}

func TestGrantsAndFreshness(t *testing.T) {
	h, _ := newHub(t.TempDir(), "", time.Second, time.Second)
	m := testManifest(t)
	s := &slot{h: h, id: m.ID, pkg: &Package{Manifest: m}, events: make(chan struct{}, 1)}
	x := &session{owner: s, gen: 1, ready: true, peer: newPeer(nil, nil)}
	s.live = x
	h.list = []*slot{s}
	forwards := 0
	h.host = newPeer(func(f Object) error { forwards++; return nil }, nil)
	defer h.host.close()
	defer x.peer.close()
	publish := func(id string, n int, key string) {
		err := h.update(Object{"surfaceId": id, "revision": float64(n), "fields": testFields(key)})
		if err != nil {
			t.Fatal(err)
		}
	}
	publish("A", 1, "28")
	publish("B", 1, "42")
	publish("A", 2, "32")
	if len(s.changes) != 2 || s.changes["A"].rev != 2 || s.changes["B"].rev != 1 {
		t.Fatal("lost change across surfaces")
	}
	if _, e := h.handle(h.ctx, "host/closed", Object{"surfaceId": "B"}); e != nil || len(s.changes) != 1 {
		t.Fatal("closed surface retained")
	}
	if h.update(Object{"surfaceId": "A", "revision": float64(1), "fields": testFields("20")}) == nil {
		t.Fatal("older snapshot accepted")
	}
	ctx := context.Background()
	deny := func(method string, p Object) {
		if _, e := x.reverse(ctx, method, p); e == nil {
			t.Fatalf("%s was accepted", method)
		}
	}
	deny("parameters/get", Object{"surfaceId": "A", "fields": []string{"secret"}})
	deny("parameters/get", Object{"surfaceId": "B", "fields": []string{quality}})
	deny("parameters/get", Object{"surfaceId": "A", "pluginId": "foreign", "fields": []string{quality}})
	deny("events/subscribe", Object{"events": []string{"all"}})
	deny("parameters/set", Object{"surfaceId": "A", "expectedRevision": float64(2), "values": Object{quality: "24.5"}})
	s.pkg.Manifest.Permissions.Write = []string{quality}
	deny("parameters/set", Object{"surfaceId": "A", "expectedRevision": float64(1), "values": Object{quality: "24.5"}})
	for _, text := range []string{"64", "NaN", "1e3", "-2", "1.2345678", "cmd"} {
		deny("parameters/set", Object{"surfaceId": "A", "expectedRevision": float64(2), "values": Object{quality: text}})
	}
	deny("ui/update", Object{"surfaceId": "A", "id": "notGranted", "properties": Object{"text": "x"}})
	deny("ui/update", Object{"surfaceId": "A", "id": "openSample", "properties": Object{"script": "x"}})
	deny("ui/update", Object{"surfaceId": "A", "id": "openSample", "properties": Object{"text": "x\n"}})
	deny("ui/update", Object{"surfaceId": "A", "id": "openSample", "expectedRevision": float64(1), "properties": Object{"text": "x"}})
	if forwards != 0 {
		t.Fatal("denied message forwarded")
	}
	if _, e := x.reverse(ctx, "events/subscribe", Object{"events": []string{changed}}); e != nil || !x.subscribed {
		t.Fatal("subscribe")
	}
	if _, e := x.reverse(ctx, "events/unsubscribe", Object{"events": []string{changed}}); e != nil || x.subscribed {
		t.Fatal("unsubscribe")
	}
	if _, e := x.reverse(ctx, "ui/update", Object{"surfaceId": "A", "id": "openSample", "properties": Object{"enabled": true}}); e != nil || forwards != 1 {
		t.Fatal("permitted UI update rejected")
	}
	s.live = nil
	deny("ui/update", Object{"surfaceId": "A", "id": "openSample", "properties": Object{"enabled": false}})
	if forwards != 1 {
		t.Fatal("stale message forwarded")
	}
}

func TestRpcFramingAndCancel(t *testing.T) {
	for _, raw := range []string{"not-json\n", "null\n", strings.Repeat("x", maxFrame+1)} {
		if e := readLines(bytes.NewBufferString(raw), func(o Object) error { return nil }); e == nil || e == io.EOF {
			t.Fatal("accepted broken frame")
		}
	}
	p := newPeer(func(v Object) error { return nil }, nil)
	defer p.close()
	if p.receive(Object{"jsonrpc": "2.0", "id": "x", "error": Object{}, "result": nil}) == nil {
		t.Fatal("ambiguous response")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e := p.call(ctx, "test", Object{}); e == nil || len(p.pending) != 0 {
		t.Fatal("request state leaked")
	}
	if !slices.Contains(features, "lifecycle/1") {
		t.Fatal("invalid capability catalog")
	}
}
func TestWireAndManifestAmbiguity(t *testing.T) {
	for _, raw := range []string{
		strings.Replace(referenceManifest, `"id":`, `"id":"extra","id":`, 1),
		strings.Replace(referenceManifest, `"permissions":`, `"Permissions":{},"permissions":`, 1),
		strings.Replace(referenceManifest, `"readFields":`, `"ReadFields":`, 1),
		strings.Replace(referenceManifest, `"version":"0.4.0",`, "", 1),
		strings.Replace(referenceManifest, "0.4.0", string([]byte{0xff}), 1),
	} {
		if _, err := decodeManifest([]byte(raw)); err == nil {
			t.Fatal("ambiguous manifest accepted", raw[:60])
		}
	}
	p := newPeer(func(v Object) error { return nil }, func(context.Context, string, Object) (any, error) { return nil, nil })
	defer p.close()
	for _, frame := range []Object{
		{"jsonrpc": "2.0", "id": 1.5, "method": "method"},
		{"jsonrpc": "2.0", "id": "", "method": "method"},
		{"jsonrpc": "2.0", "id": "x", "method": "method", "params": []any{}},
		{"jsonrpc": "2.0", "id": "x", "method": "method", "result": nil},
		{"jsonrpc": "2.0", "id": "x", "method": "method", "error": Object{}},
	} {
		if p.receive(frame) == nil {
			t.Fatal("ambiguous frame accepted", frame)
		}
	}
}
