package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

func main() {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	dir := filepath.Dir(exe)
	root := flag.String("root", filepath.Join(dir, "portable"), "host-owned plugin store")
	timeout := flag.Duration("timeout", 12*time.Second, "maximum RPC time")
	grace := flag.Duration("grace", 4*time.Second, "cooperative stop deadline")
	flag.Parse()
	path, e := filepath.Abs(*root)
	if e == nil {
		e = run(path, dir, *timeout, *grace, flag.Args())
	}
	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
func run(root, tools string, timeout, grace time.Duration, args []string) error {
	fail := errors.New("usage: hub [-root DIR] pack DIR FILE.3fuipkg | inspect FILE | install FILE | enable ID DIGEST | disable ID | policy ID auto|dedicated|shared|grouped [GROUP] | rollback ID | remove ID | list | serve")
	if len(args) == 0 {
		return fail
	}
	cmd := args[0]
	args = args[1:]
	print := func(x any) error { return json.NewEncoder(os.Stdout).Encode(x) }
	if cmd == "pack" && len(args) == 2 {
		return packPackage(args[0], args[1])
	}
	if e := os.MkdirAll(root, 0700); e != nil {
		return e
	}
	if e := pathDir(root); e != nil {
		return e
	}
	if cmd != "list" && cmd != "inspect" {
		lock, err := lockIndex(root)
		if err != nil {
			return fmt.Errorf("registry busy: %w", err)
		}
		defer lock.Close()
	}
	switch cmd {
	case "inspect", "install":
		if len(args) != 1 {
			return fail
		}
		got, e := scanArchive(root, args[0], cmd == "install")
		if e != nil {
			return e
		}
		return print(got)
	case "serve":
		if timeout < 100*time.Millisecond || grace < 100*time.Millisecond {
			return fail
		}
		h, e := newHub(root, tools, timeout, grace)
		if e != nil {
			return e
		}
		return h.serve(os.Stdin, os.Stdout)
	}
	idx, e := registry(root)
	if e != nil {
		return e
	}
	if cmd == "list" {
		all := []Object{}
		ids := []string{}
		for id := range idx {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			it := idx[id]
			p, e := installed(root, it)
			obj := Object{"id": id, "version": it.Version, "enabled": it.Enabled, "digest": it.Digest}
			if e != nil {
				obj["invalid"] = e.Error()
			} else {
				obj["manifest"] = p.Manifest
				obj["policy"] = p.Policy
				obj["group"] = groupKey(p)
			}
			all = append(all, obj)
		}
		return print(all)
	}
	if len(args) == 0 {
		return fail
	}
	it := idx[args[0]]
	if it == nil {
		return errors.New("not installed")
	}
	switch cmd {
	case "enable":
		if len(args) != 2 || args[1] != it.Digest {
			return errors.New("approval must match the inspected digest")
		}
		if _, e = installed(root, it); e != nil {
			return e
		}
		it.Enabled = true
	case "disable":
		it.Enabled = false
	case "policy":
		if len(args) < 2 || len(args) > 3 {
			return fail
		}
		p := Policy{Mode: args[1]}
		if len(args) == 3 {
			p.Group = args[2]
		}
		it.Policy = &p
		if _, e = installed(root, it); e != nil {
			return e
		}
	case "rollback":
		old := it.Previous
		if old == nil || old.ID != it.ID {
			return errors.New("no previous version")
		}
		if _, e = installed(root, old); e != nil {
			return e
		}
		it.Previous = nil
		it.Enabled = false
		old.Enabled = false
		old.Previous = it
		idx[old.ID] = old
		it = old
	case "remove":
		if it.Enabled {
			return errors.New("disable the package and close the host first")
		}
		if _, e = installed(root, it); e != nil {
			return e
		}
		if it.Previous != nil {
			if it.Previous.ID != it.ID {
				return fail
			}
			if _, e = installed(root, it.Previous); e != nil {
				return e
			}
		}
		delete(idx, it.ID)
		if e = saveIndex(root, idx); e != nil {
			return e
		}
		for _, v := range []*Install{it, it.Previous} {
			if v != nil {
				if e = os.RemoveAll(installDir(root, v.Digest)); e != nil {
					return e
				}
			}
		}
		return print(Object{"removed": it.ID, "dataRetained": true})
	default:
		return fail
	}
	if e = saveIndex(root, idx); e != nil {
		return e
	}
	return print(it)
}
