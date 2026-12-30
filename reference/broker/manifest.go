package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const version = "0.4"
const reviewProvider = "ab-av1.sample/1"
const quality = "video.quality.value"
const changed = "parameters.changed"

var allowedFields = []string{"video.quality.mode", "video.quality.rate", quality}
var features = []string{"fields.enum/1", "ui.parameters/1", "ui.settings/1", "jobs.review/1", "events/1", "parameters.read/1", "parameters.write/1", "ui.update/1", "lifecycle/1"}

type Object = map[string]any
type Entry struct {
	Type      string            `json:"type"`
	Transport string            `json:"transport"`
	Programs  map[string]string `json:"programs,omitempty"`
	Runtime   string            `json:"runtime,omitempty"`
	Module    string            `json:"module,omitempty"`
	Class     string            `json:"class,omitempty"`
}
type Policy struct {
	Mode  string `json:"mode"`
	Group string `json:"group,omitempty"`
}
type Activation struct {
	Mode      string   `json:"mode"`
	OnActions []string `json:"onActions,omitempty"`
	OnEvents  []string `json:"onEvents,omitempty"`
	Idle      int      `json:"idleTimeoutMs,omitempty"`
}
type Grants struct {
	Read   []string `json:"readFields"`
	Write  []string `json:"writeFields,omitempty"`
	Review []string `json:"reviewJobs"`
	Events []string `json:"events,omitempty"`
	UI     []string `json:"updateActions,omitempty"`
}
type Field struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Label   string `json:"label"`
	Default string `json:"default"`
	Choices []struct {
		ID    string `json:"id"`
		Label string `json:"label"`
	} `json:"choices"`
}
type Command struct {
	ID       string                       `json:"id"`
	Label    string                       `json:"label"`
	Needs    []string                     `json:"needs"`
	Provider string                       `json:"provider"`
	Inputs   map[string]map[string]string `json:"inputs"`
}
type Placement struct {
	ID       string              `json:"id"`
	Target   string              `json:"target"`
	Position string              `json:"position"`
	Fallback []string            `json:"fallback,omitempty"`
	Order    *int32              `json:"order,omitempty"`
	Content  []map[string]string `json:"content"`
	Visible  *struct {
		All []struct {
			Field string `json:"field"`
			Eq    string `json:"eq"`
		} `json:"all"`
	} `json:"visibleWhen,omitempty"`
}
type Manifest struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Version     string      `json:"version"`
	Protocols   []string    `json:"protocols"`
	Entry       Entry       `json:"entry"`
	Requires    []string    `json:"requires"`
	Permissions Grants      `json:"permissions"`
	Activation  Activation  `json:"activation,omitempty"`
	Isolation   Policy      `json:"isolation,omitempty"`
	Fields      []Field     `json:"fields"`
	Actions     []Command   `json:"actions"`
	Placements  []Placement `json:"placements"`
}

func dict(x any) Object { v, _ := x.(Object); return v }
func str(x any) string  { s, _ := x.(string); return s }
func message(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
func stringList(x any) []string {
	var list []string
	switch vals := x.(type) {
	case []string:
		return vals
	case []any:
		for _, v := range vals {
			if _, ok := v.(string); !ok {
				return nil
			}
			list = append(list, str(v))
		}
	}
	return list
}
func hasAll(have, need []string) bool {
	for _, k := range need {
		if !slices.Contains(have, k) {
			return false
		}
	}
	return true
}
func subset(items, allowed []string) bool {
	seen := map[string]bool{}
	for _, k := range items {
		if seen[k] || !slices.Contains(allowed, k) {
			return false
		}
		seen[k] = true
	}
	return true
}
func platform() string {
	osname := map[string]string{"windows": "win", "darwin": "osx"}[runtime.GOOS]
	if osname == "" {
		osname = runtime.GOOS
	}
	arch := map[string]string{"amd64": "x64", "386": "x86"}[runtime.GOARCH]
	if arch == "" {
		arch = runtime.GOARCH
	}
	return osname + "-" + arch
}

var simple = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,79}$`)
var pkgID = regexp.MustCompile(`^[a-z][a-z0-9_-]*(\.[a-z0-9][a-z0-9_-]*)*$`)
var semver = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+([-+][a-zA-Z0-9.-]+)?$`)
var rid = regexp.MustCompile(`^[a-z][a-z0-9]*-(x86|x64|arm|arm64|riscv64)$`)
var symbol = regexp.MustCompile(`^[A-Za-z_][A-Za-z_0-9]*(\.[A-Za-z_][A-Za-z_0-9]*)*$`)
var fieldDecimal = regexp.MustCompile(`^[0-9]{1,5}(\.[0-9]{1,6})?$`)
var filePart = regexp.MustCompile(`^[a-zA-Z0-9_+-][a-zA-Z0-9_.+-]*$`)
var windowsReserved = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9]|lpt[0-9])(\.|$)`)

func okPath(rel string) bool {
	if len(rel) < 1 || len(rel) > 240 {
		return false
	}
	for _, s := range strings.Split(rel, "/") {
		if !filePart.MatchString(s) || strings.HasSuffix(s, ".") || windowsReserved.MatchString(s) {
			return false
		}
	}
	return true
}
func regular(root, rel string, program bool) (string, error) {
	if !okPath(rel) {
		return "", errors.New("invalid relative path")
	}
	dest := root
	for _, part := range append([]string{""}, strings.Split(rel, "/")...) {
		dest = filepath.Join(dest, part)
		f, e := os.Lstat(dest)
		if e != nil {
			return "", e
		}
		if f.Mode()&os.ModeSymlink != 0 || (!f.IsDir() && !f.Mode().IsRegular()) {
			return "", errors.New("links and special files are not allowed")
		}
	}
	st, err := os.Stat(dest)
	if err != nil || !st.Mode().IsRegular() {
		return "", errors.New("entry must be a file")
	}
	if program && runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(rel), ".exe") {
		return "", errors.New("expected Windows EXE")
	}
	if program && runtime.GOOS != "windows" && st.Mode().Perm()&0111 == 0 {
		return "", errors.New("executable permission missing")
	}
	if program && runtime.GOOS == "linux" {
		f, e := os.Open(dest)
		if e != nil {
			return "", e
		}
		defer f.Close()
		var b [4]byte
		if _, e = f.Read(b[:]); e != nil || string(b[:]) != "\x7fELF" {
			return "", errors.New("expected Linux ELF")
		}
	}
	return dest, nil
}

func (m *Manifest) Protocol() string {
	if slices.Contains(m.Protocols, version) {
		return version
	}
	return "0.3"
}
func (m *Manifest) Action(id string) *Command {
	for i := range m.Actions {
		if m.Actions[i].ID == id {
			return &m.Actions[i]
		}
	}
	return nil
}
func (m *Manifest) SelectEntry() (string, error) {
	if m.Entry.Type == "managed" {
		return m.Entry.Module, nil
	}
	file := m.Entry.Programs[platform()]
	if file == "" {
		return "", fmt.Errorf("no program for %s", platform())
	}
	return file, nil
}
func (p Policy) Valid() bool {
	switch p.Mode {
	case "auto", "shared", "dedicated":
		return p.Group == ""
	case "grouped":
		return simple.MatchString(p.Group)
	}
	return false
}

// Unambiguous manifests matter because the inspector, a native host and a
// third-party loader may all use different JSON libraries. Reject duplicate
// property names (including case-only aliases) before a typed decode.
func checkObjectKeys(d *json.Decoder, depth int) error {
	if depth > 48 {
		return errors.New("JSON nesting limit")
	}
	t, e := d.Token()
	if e != nil {
		return e
	}
	delimiter, ok := t.(json.Delim)
	if !ok {
		return nil
	}
	seen := map[string]bool{}
	for d.More() {
		if delimiter == '{' {
			name, e := d.Token()
			if e != nil {
				return e
			}
			k := strings.ToLower(str(name))
			if seen[k] {
				return fmt.Errorf("duplicate JSON member %q", name)
			}
			seen[k] = true
		}
		if err := checkObjectKeys(d, depth+1); err != nil {
			return err
		}
	}
	_, e = d.Token()
	return e
}
func validateManifestShape(data []byte) error {
	d := json.NewDecoder(bytes.NewReader(data))
	if err := checkObjectKeys(d, 0); err != nil {
		return err
	}
	var raw Object
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	for _, k := range []string{"id", "name", "version", "protocols", "entry", "requires", "permissions", "fields", "actions", "placements"} {
		if raw[k] == nil {
			return fmt.Errorf("missing manifest field %s", k)
		}
	}
	perms := dict(raw["permissions"])
	if perms["readFields"] == nil || perms["reviewJobs"] == nil {
		return errors.New("explicit readFields and reviewJobs grants required")
	}
	for _, key := range []string{"activation", "isolation"} {
		if v, ok := raw[key]; ok && str(dict(v)["mode"]) == "" {
			return fmt.Errorf("missing %s mode", key)
		}
	}
	if !slices.Contains(stringList(raw["protocols"]), version) {
		if raw["activation"] != nil || raw["isolation"] != nil {
			return errors.New("legacy plugin cannot request a runtime policy")
		}
		for _, key := range []string{"writeFields", "events", "updateActions"} {
			if _, ok := perms[key]; ok {
				return errors.New("legacy plugin cannot request 0.4 grants")
			}
		}
	}
	return nil
}
func decodeManifest(data []byte) (Manifest, error) {
	var m Manifest
	if len(data) > 1<<20 || !utf8.Valid(data) || !json.Valid(data) {
		return m, errors.New("manifest is not valid JSON")
	}
	if err := validateManifestShape(data); err != nil {
		return m, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return m, err
	}
	if m.Protocol() == "0.3" {
		if !slices.Contains(m.Protocols, "0.3") || m.Entry.Type != "process" || m.Activation.Mode != "" || m.Isolation.Mode != "" || len(m.Permissions.Write)+len(m.Permissions.Events)+len(m.Permissions.UI) > 0 {
			return m, errors.New("unsupported protocol")
		}
		m.Activation.Mode = "oneshot"
	}
	if m.Isolation.Mode == "" {
		m.Isolation.Mode = "auto"
	}
	if m.Activation.Mode == "" {
		m.Activation.Mode = "lazy"
	}
	if m.Activation.Mode == "lazy" && m.Activation.Idle == 0 {
		m.Activation.Idle = 300000
	}
	return m, m.validate()
}
func (m Manifest) validate() error {
	e := m.Entry
	a := m.Activation
	g := m.Permissions
	if len(m.ID) > 80 || !pkgID.MatchString(m.ID) || !okPath(m.ID) || strings.TrimSpace(m.Name) == "" || !semver.MatchString(m.Version) || len(m.Version) > 64 || !okPath(m.Version) {
		return errors.New("invalid id, version or name")
	}
	if len(m.Protocols) < 1 || !subset(m.Protocols, m.Protocols) || e.Transport != "stdio" || !m.Isolation.Valid() || !subset(m.Requires, features) {
		return errors.New("invalid transport, isolation or required capability")
	}
	switch e.Type {
	case "process":
		if len(e.Programs) == 0 || e.Class != "" || e.Runtime != "" || e.Module != "" || !(m.Isolation.Mode == "auto" || m.Isolation.Mode == "dedicated") {
			return errors.New("standalone programs require dedicated execution")
		}
		for k, v := range e.Programs {
			if !rid.MatchString(k) || !okPath(v) || strings.HasPrefix(k, "win-") && !strings.HasSuffix(strings.ToLower(v), ".exe") {
				return errors.New("invalid process entry")
			}
		}
	case "managed":
		if len(e.Programs) > 0 || !symbol.MatchString(e.Class) || !okPath(e.Module) || !((e.Runtime == "dotnet" && strings.HasSuffix(e.Module, ".dll")) || (e.Runtime == "jvm" && strings.HasSuffix(e.Module, ".jar"))) {
			return errors.New("invalid managed entry")
		}
	default:
		return errors.New("unsupported entry type")
	}
	if a.Mode != "oneshot" && a.Mode != "lazy" && a.Mode != "persistent" || a.Mode == "lazy" && (a.Idle < 250 || a.Idle > 86400000) || a.Mode != "lazy" && a.Idle != 0 || a.Mode == "oneshot" && len(a.OnEvents) > 0 {
		return errors.New("invalid lifetime")
	}
	if !subset(g.Read, allowedFields) || !subset(g.Write, []string{quality}) || !subset(g.Write, g.Read) || !subset(g.Review, []string{reviewProvider}) || !subset(g.Events, []string{changed}) || !subset(a.OnEvents, g.Events) {
		return errors.New("unsupported permission")
	}
	fields := map[string]Field{}
	for _, field := range m.Fields {
		if !simple.MatchString(field.ID) || field.Label == "" || fields[field.ID].ID != "" || field.Type != "enum" || len(field.Choices) < 1 || len(field.Choices) > 24 {
			return errors.New("bad field " + field.ID)
		}
		ids, labels := map[string]bool{}, map[string]bool{}
		for _, c := range field.Choices {
			if !simple.MatchString(c.ID) || ids[c.ID] || labels[c.Label] || c.Label == "" {
				return errors.New("invalid choice")
			}
			ids[c.ID] = true
			labels[c.Label] = true
		}
		if !ids[field.Default] {
			return errors.New("invalid default")
		}
		fields[field.ID] = field
	}
	var actions []string
	for _, cmd := range m.Actions {
		f := fields[cmd.Inputs["metric"]["field"]]
		if !simple.MatchString(cmd.ID) || cmd.Label == "" || slices.Contains(actions, cmd.ID) || !subset(cmd.Needs, features) || !slices.Contains(cmd.Needs, "jobs.review/1") || !slices.Contains(g.Review, cmd.Provider) || !hasAll(g.Read, allowedFields) || len(cmd.Inputs) != 2 || len(cmd.Inputs["metric"]) != 1 || len(cmd.Inputs["crf"]) != 1 || cmd.Inputs["crf"]["host"] != quality || f.ID == "" {
			return errors.New("invalid action binding " + cmd.ID)
		}
		for _, c := range f.Choices {
			if c.ID != "vmaf" && c.ID != "xpsnr" {
				return errors.New("unsupported quality metric")
			}
		}
		actions = append(actions, cmd.ID)
	}
	if !subset(g.UI, actions) || !subset(a.OnActions, actions) || len(m.Placements) > 32 {
		return errors.New("invalid UI grant or activation target")
	}
	ids := map[string]bool{}
	for _, p := range m.Placements {
		if ids[p.ID] || !simple.MatchString(p.ID) || p.Target == "" || p.Position == "" || len(p.Content) == 0 || len(p.Content) > 4 {
			return errors.New("invalid placement")
		}
		ids[p.ID] = true
		if p.Visible != nil {
			for _, term := range p.Visible.All {
				if !slices.Contains(g.Read, term.Field) {
					return errors.New("undeclared condition")
				}
			}
		}
		used := map[string]bool{}
		for _, ref := range p.Content {
			f, c := ref["field"], ref["action"]
			k := f + "/" + c
			if len(ref) != 1 || used[k] || !(fields[f].ID != "" || slices.Contains(actions, c)) {
				return errors.New("invalid field/action reference")
			}
			used[k] = true
		}
	}
	return nil
}
func (m Manifest) idle() time.Duration { return time.Duration(m.Activation.Idle) * time.Millisecond }
