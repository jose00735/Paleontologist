package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"paleontologist/part"
	"paleontologist/vfs"
	"paleontologist/vmdk"
)

// What the commands say with -json. The window uses the same.

type diskInfo struct {
	Path        string     `json:"path"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Size        int64      `json:"size"`
	Best        int        `json:"best"` // the partition that is used when none is named; -1: none can be read
	Partitions  []partInfo `json:"partitions"`
}

type partInfo struct {
	Number   int      `json:"number"`
	Start    int64    `json:"start"`
	Size     int64    `json:"size"`
	Type     string   `json:"type"`
	Name     string   `json:"name"`
	FS       string   `json:"fs"`
	Label    string   `json:"label"`
	Readable bool     `json:"readable"`
	Problem  string   `json:"problem,omitempty"`
	Details  []string `json:"details,omitempty"`
}

type fileInfo struct {
	Name   string `json:"name,omitempty"`
	Path   string `json:"path,omitempty"`
	Kind   string `json:"kind"` // dir, file, link, other
	Size   int64  `json:"size"`
	Time   string `json:"time,omitempty"`
	Target string `json:"target,omitempty"`
	Note   string `json:"note,omitempty"`
}

func printJSON(v any) error {
	e := json.NewEncoder(os.Stdout)
	e.SetEscapeHTML(false)
	return e.Encode(v)
}

func describe(file string) (*diskInfo, error) {
	d, err := vmdk.Open(file)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	full, _ := filepath.Abs(file)
	info := &diskInfo{Path: full, Name: filepath.Base(file), Description: d.Describe(), Size: d.Size(), Best: -1, Partitions: []partInfo{}}
	parts, err := part.List(d, d.Size())
	if err != nil {
		return nil, err
	}
	var biggest int64
	for _, p := range parts {
		x := partInfo{Number: p.Index, Start: p.Start, Size: p.Size, Type: p.Type, Name: p.Name, FS: p.FS}
		func() {
			defer func() {
				if recover() != nil {
					x.Problem = "the filesystem is damaged"
				}
			}()
			f, err := openFS(d, p)
			if err != nil {
				x.Problem = err.Error()
				return
			}
			x.Readable, x.FS, x.Label = true, f.Type(), strings.TrimSpace(f.Label())
			if in, ok := f.(vfs.Infoer); ok {
				x.Details = in.Info()
			}
		}()
		if x.Readable && p.Size > biggest {
			biggest, info.Best = p.Size, p.Index
		}
		info.Partitions = append(info.Partitions, x)
	}
	return info, nil
}

// about describes one entry of a folder, looking through links to say what is behind them.
func about(f vfs.FS, e vfs.Entry) fileInfo {
	x := fileInfo{Name: e.Name, Kind: "other", Note: e.Note}
	s, err := f.Stat(e.Node)
	if err != nil {
		x.Note = "damaged"
		return x
	}
	if y := s.Mtime; y.Unix() > 0 {
		x.Time = y.Local().Format("2006-01-02 15:04")
	}
	switch {
	case s.IsDir():
		x.Kind = "dir"
	case s.IsSymlink():
		x.Kind = "link"
		x.Target, _ = f.Readlink(e.Node)
	case s.IsRegular():
		x.Kind, x.Size = "file", s.Size
	}
	return x
}

func list(op *opened, folder string) ([]fileInfo, error) {
	n, err := vfs.Resolve(op.fs, op.root, strings.Trim(filepath.ToSlash(folder), "/"), true)
	if err != nil {
		return nil, fmt.Errorf("%s: not found", "/"+strings.Trim(folder, "/"))
	}
	entries, err := op.fs.ReadDir(n)
	if err != nil {
		return nil, err
	}
	out := make([]fileInfo, 0, len(entries))
	for _, e := range entries {
		out = append(out, about(op.fs, e))
	}
	return out, nil
}

var errEnough = errors.New("enough")

// find calls hit for everything below folder whose name matches; links are not followed.
func find(op *opened, folder, pattern string, hit func(fileInfo) error) error {
	pattern = strings.ToLower(pattern)
	if !strings.ContainsAny(pattern, "*?[") {
		pattern = "*" + pattern + "*"
	}
	if _, err := path.Match(pattern, ""); err != nil {
		return fmt.Errorf("%q is not a valid pattern", pattern)
	}
	folder = strings.Trim(filepath.ToSlash(folder), "/")
	start, err := vfs.Resolve(op.fs, op.root, folder, true)
	if err != nil {
		return fmt.Errorf("/%s: not found", folder)
	}
	var walk func(n vfs.Node, at string, depth int) error
	walk = func(n vfs.Node, at string, depth int) error {
		var entries []vfs.Entry
		func() { // damaged folders are left out
			defer func() { recover() }()
			entries, _ = op.fs.ReadDir(n)
		}()
		for _, e := range entries {
			x := about(op.fs, e)
			full := at + "/" + e.Name
			if ok, _ := path.Match(pattern, strings.ToLower(e.Name)); ok {
				x.Name, x.Path = "", full
				if err := hit(x); err != nil {
					return err
				}
			}
			if x.Kind == "dir" && depth < 128 {
				if err := walk(e.Node, full, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	top := ""
	if folder != "" {
		top = "/" + folder
	}
	return walk(start, top, 0)
}

func cmdFind(args []string) error {
	_, pos, o := parse(args)
	if len(pos) < 2 {
		return errors.New("usage: paleontologist find <disk.vmdk> <pattern> [folder]")
	}
	op, err := openAll(pos[0], o)
	if err != nil {
		return err
	}
	defer op.disk.Close()
	folder := ""
	if len(pos) > 2 {
		folder = pos[2]
	}
	return find(op, folder, pos[1], func(x fileInfo) error {
		if o.json {
			return printJSON(x)
		}
		fmt.Println(x.Path)
		return nil
	})
}

func cmdCat(args []string) error {
	_, pos, o := parse(args)
	if len(pos) < 2 {
		return errors.New("usage: paleontologist cat <disk.vmdk> <file>")
	}
	op, err := openAll(pos[0], o)
	if err != nil {
		return err
	}
	defer op.disk.Close()
	n, err := vfs.Resolve(op.fs, op.root, strings.Trim(filepath.ToSlash(pos[1]), "/"), true)
	if err != nil {
		return fmt.Errorf("%s: not found", pos[1])
	}
	s, err := op.fs.Stat(n)
	if err != nil {
		return err
	}
	if !s.IsRegular() {
		return fmt.Errorf("%s is not a file", pos[1])
	}
	f, err := op.fs.Open(n)
	if err != nil {
		return err
	}
	_, err = io.Copy(os.Stdout, io.NewSectionReader(f, 0, f.Size()))
	return err
}
