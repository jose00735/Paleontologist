//go:build linux

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"paleontologist/fusefs"
)

// A disk that is mounted now. Each has a small file in the runtime folder, so other commands and the window know.
type mounted struct {
	Dir       string `json:"dir"`
	Disk      string `json:"disk"`
	Partition int    `json:"partition"`
	Type      string `json:"type"`
	Label     string `json:"label"`
	PID       int    `json:"pid"`
}

func runtimeDir() string {
	d := os.Getenv("XDG_RUNTIME_DIR")
	if d == "" {
		d = filepath.Join(os.TempDir(), "paleontologist-"+strconv.Itoa(os.Getuid()))
	}
	return filepath.Join(d, "paleontologist")
}

func listMounts() []mounted {
	list := []mounted{}
	files, _ := filepath.Glob(filepath.Join(runtimeDir(), "mount-*.json"))
	for _, f := range files {
		var m mounted
		b, err := os.ReadFile(f)
		if err != nil || json.Unmarshal(b, &m) != nil {
			continue
		}
		if syscall.Kill(m.PID, 0) != nil { // it was killed: tidy up behind it
			exec.Command("fusermount3", "-uz", m.Dir).Run()
			os.Remove(m.Dir)
			os.Remove(f)
			continue
		}
		list = append(list, m)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Dir < list[j].Dir })
	return list
}

func defaultMountDir(disk string, partition int) string {
	home, _ := os.UserHomeDir()
	name := strings.TrimSuffix(filepath.Base(disk), filepath.Ext(disk))
	return filepath.Join(home, "Paleontologist", fmt.Sprintf("%s (partition %d)", name, partition))
}

func cmdMountLinux(args []string) error {
	_, pos, o := parse(args)
	if len(pos) < 1 {
		return errors.New("usage: paleontologist mount <disk.vmdk> [folder]")
	}
	if len(pos) > 1 {
		o.at = pos[1]
	}
	if o.background {
		m, err := mountInBackground(pos[0], o)
		if err != nil {
			return err
		}
		if o.json {
			return printJSON(m)
		}
		fmt.Println(m.Dir)
		return nil
	}
	op, err := openAll(pos[0], o)
	if err != nil {
		return err
	}
	defer op.disk.Close()
	disk, _ := filepath.Abs(pos[0])
	dir := o.at
	if dir == "" {
		dir = defaultMountDir(disk, op.p.Index)
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return err
	}
	for _, m := range listMounts() {
		if m.Dir == dir {
			return fmt.Errorf("%s is already in use by %s", dir, m.Disk)
		}
	}
	_, missing := os.Stat(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if in, err := os.ReadDir(dir); err != nil || len(in) > 0 {
		return fmt.Errorf("%s is not an empty folder", dir)
	}
	server, err := fusefs.Mount(dir, op.fs, op.root, op.p.Size, os.Getuid(), os.Getgid())
	if err != nil {
		if missing != nil {
			os.Remove(dir)
		}
		return fmt.Errorf("could not mount (is the package fuse3 installed?): %w", err)
	}
	m := mounted{dir, disk, op.p.Index, op.fs.Type(), strings.TrimSpace(op.fs.Label()), os.Getpid()}
	os.MkdirAll(runtimeDir(), 0o700)
	note := filepath.Join(runtimeDir(), fmt.Sprintf("mount-%d.json", os.Getpid()))
	b, _ := json.Marshal(m)
	os.WriteFile(note, b, 0o600)

	if o.child {
		ready := os.NewFile(3, "ready")
		ready.Write(append(b, '\n'))
		ready.Close()
	} else {
		fmt.Printf("%s, partition %s\nMounted read-only at: %s\n\nPress Enter (or Ctrl+C) to unmount.\n", op.disk.Describe(), op.p.String(), dir)
		go func() {
			if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err == nil {
				server.Unmount()
			}
		}()
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		for range sig {
			if err := server.Unmount(); err != nil {
				fmt.Fprintln(os.Stderr, "It is still in use. Close what uses it, then try again.")
			}
		}
	}()
	server.Wait()
	os.Remove(note)
	if missing != nil {
		os.Remove(dir)
		os.Remove(filepath.Dir(dir)) // only goes if it is empty
	}
	if !o.child {
		fmt.Println("Unmounted.")
	}
	return nil
}

// mountInBackground starts another paleontologist that keeps the disk mounted until "umount".
func mountInBackground(disk string, o *opts) (*mounted, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	args := []string{"mount", disk, "-child", "-partition", strconv.Itoa(o.partition)}
	if o.subvol != "" {
		args = append(args, "-subvol", o.subvol)
	}
	if o.at != "" {
		args = append(args, "-at", o.at)
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var said strings.Builder
	cmd := exec.Command(self, args...)
	cmd.ExtraFiles = []*os.File{w}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	er, ew, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer er.Close()
	cmd.Stderr = ew
	err = cmd.Start()
	w.Close()
	ew.Close()
	if err != nil {
		return nil, err
	}
	go cmd.Wait()
	line, err := bufio.NewReader(r).ReadBytes('\n')
	m := &mounted{}
	if err == nil && json.Unmarshal(line, m) == nil {
		return m, nil
	}
	b := make([]byte, 4096)
	for {
		n, err := er.Read(b)
		said.Write(b[:n])
		if err != nil {
			break
		}
	}
	return nil, errors.New(strings.TrimPrefix(strings.TrimSpace(said.String()), "ERROR: "))
}

// unmount takes a folder, a disk, or "all".
func unmount(what string) ([]string, error) {
	full, _ := filepath.Abs(what)
	done := []string{}
	for _, m := range listMounts() {
		if what != "all" && full != m.Dir && full != m.Disk {
			continue
		}
		if out, err := exec.Command("fusermount3", "-u", m.Dir).CombinedOutput(); err != nil {
			if strings.Contains(string(out), "busy") {
				return done, fmt.Errorf("%s is still in use. Close the windows and terminals that show it, then try again", m.Dir)
			}
			return done, fmt.Errorf("%s: %s", m.Dir, strings.TrimSpace(string(out)))
		}
		done = append(done, m.Dir)
	}
	if len(done) == 0 && what != "all" {
		return done, fmt.Errorf("%s is not mounted by Paleontologist", what)
	}
	return done, nil
}

func cmdUmount(args []string) error {
	_, pos, _ := parse(args)
	if len(pos) != 1 {
		return errors.New("usage: paleontologist umount <folder | disk | all>")
	}
	done, err := unmount(pos[0])
	for _, d := range done {
		fmt.Println("Unmounted", d)
	}
	return err
}

func cmdMounts(args []string) error {
	_, _, o := parse(args)
	list := listMounts()
	if o.json {
		return printJSON(list)
	}
	for _, m := range list {
		fmt.Printf("%s\n    %s, partition %d (%s)\n", m.Dir, m.Disk, m.Partition, m.Type)
	}
	if len(list) == 0 {
		fmt.Println("Nothing is mounted.")
	}
	return nil
}

// openWindow starts the graphical interface.
func openWindow(args []string) error {
	self, _ := os.Executable()
	self, _ = filepath.EvalSymlinks(self)
	for _, p := range []string{filepath.Join(filepath.Dir(self), "paleontologist-window"), "/usr/lib/paleontologist/paleontologist-window"} {
		if _, err := os.Stat(p); err == nil {
			if len(args) > 0 {
				if full, err := filepath.Abs(args[0]); err == nil {
					args = []string{full}
				}
			}
			return syscall.Exec(p, append([]string{p}, args...), append(os.Environ(), "PALEONTOLOGIST="+self))
		}
	}
	return errors.New("the window is not installed; see \"paleontologist help\" for the commands")
}
