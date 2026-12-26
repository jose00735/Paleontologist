//go:build linux

// Package fusefs shows a vfs.FS as a normal, read-only folder on Linux. It needs no root: fusermount3 does the mounting.
package fusefs

import (
	"context"
	"errors"
	"io"
	"strings"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"paleontologist/vfs"
)

type tree struct {
	f        vfs.FS
	uid, gid uint32
	size     int64
}

type node struct {
	fs.Inode
	t  *tree
	n  vfs.Node
	up *node // the folder it is in; nil for the root
}

// Mount shows root at dir until the server is unmounted.
func Mount(dir string, f vfs.FS, root vfs.Node, size int64, uid, gid int) (*fuse.Server, error) {
	// Nothing in there ever changes, so the kernel may remember everything it was told
	long := 24 * time.Hour
	return fs.Mount(dir, &node{t: &tree{f: f, uid: uint32(uid), gid: uint32(gid), size: size}, n: root}, &fs.Options{
		EntryTimeout: &long, AttrTimeout: &long,
		MountOptions: fuse.MountOptions{Name: "paleontologist", FsName: "paleontologist", Options: []string{"ro", "nosuid", "nodev"}, MaxReadAhead: 1 << 20, DisableXAttrs: true},
	})
}

// guard turns errors, and crashes on damaged data, into an input/output error.
func guard(do func() error) (e syscall.Errno) {
	defer func() {
		if recover() != nil {
			e = syscall.EIO
		}
	}()
	switch err := do(); {
	case err == nil:
		return 0
	case errors.Is(err, vfs.ErrNotExist):
		return syscall.ENOENT
	default:
		return syscall.EIO
	}
}

func kind(s vfs.Stat) uint32 {
	switch {
	case s.IsDir():
		return syscall.S_IFDIR
	case s.IsSymlink():
		return syscall.S_IFLNK
	case s.IsRegular():
		return syscall.S_IFREG
	}
	return 0 // devices, sockets: not shown
}

func (n *node) fill(a *fuse.Attr, s vfs.Stat) {
	a.Mode = kind(s) | 0o444
	switch {
	case s.IsDir():
		a.Mode |= 0o111
	case s.IsSymlink():
		a.Mode |= 0o777
	case s.Mode&0o111 != 0:
		a.Mode |= 0o111
	}
	a.Size, a.Blocks, a.Blksize = uint64(max(s.Size, 0)), uint64(max(s.Size, 0)+511)/512, 65536
	a.Nlink, a.Uid, a.Gid = 1, n.t.uid, n.t.gid
	if u := s.Mtime.Unix(); u > 0 {
		a.Mtime, a.Mtimensec = uint64(u), uint32(s.Mtime.Nanosecond())
		a.Ctime, a.Atime = a.Mtime, a.Mtime
	}
}

func (n *node) Getattr(_ context.Context, _ fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	return guard(func() error {
		s, err := n.t.f.Stat(n.n)
		if err == nil {
			n.fill(&out.Attr, s)
			if s.IsSymlink() { // programs expect the length of the target
				if to, e := n.Readlink(context.Background()); e == 0 {
					out.Size = uint64(len(to))
				}
			}
		}
		return err
	})
}

func (n *node) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (child *fs.Inode, e syscall.Errno) {
	e = guard(func() error {
		entry, err := vfs.Lookup(n.t.f, n.n, name)
		if err != nil {
			return err
		}
		s, err := n.t.f.Stat(entry.Node)
		if err != nil {
			return err
		}
		if kind(s) == 0 {
			return vfs.ErrNotExist
		}
		n.fill(&out.Attr, s)
		x := &node{t: n.t, n: entry.Node, up: n}
		if s.IsSymlink() {
			if to, e := x.Readlink(ctx); e == 0 {
				out.Attr.Size = uint64(len(to))
			}
		}
		child = n.NewInode(ctx, x, fs.StableAttr{Mode: kind(s)})
		return nil
	})
	return child, e
}

func (n *node) Readdir(context.Context) (list fs.DirStream, e syscall.Errno) {
	e = guard(func() error {
		entries, err := n.t.f.ReadDir(n.n)
		if err != nil {
			return err
		}
		out := make([]fuse.DirEntry, 0, len(entries))
		for _, x := range entries {
			var mode uint32
			switch x.Kind {
			case vfs.KindFile:
				mode = syscall.S_IFREG
			case vfs.KindDir:
				mode = syscall.S_IFDIR
			case vfs.KindSymlink:
				mode = syscall.S_IFLNK
			case vfs.KindOther:
				continue
			default:
				s, err := n.t.f.Stat(x.Node)
				if err != nil {
					continue
				}
				if mode = kind(s); mode == 0 {
					continue
				}
			}
			out = append(out, fuse.DirEntry{Name: x.Name, Mode: mode})
		}
		list = fs.NewListDirStream(out)
		return nil
	})
	return list, e
}

// Readlink keeps links inside the disk: /etc/x becomes ../../etc/x, seen from where the link is.
func (n *node) Readlink(context.Context) (target []byte, e syscall.Errno) {
	e = guard(func() error {
		to, err := n.t.f.Readlink(n.n)
		if err != nil {
			return err
		}
		if strings.HasPrefix(to, "/") {
			var top vfs.Node
			if r, ok := n.t.f.(vfs.SymlinkRooter); ok && n.up != nil {
				top = r.SymlinkRoot(n.up.n) // the subvolume, on btrfs
			}
			up := 0
			for d := n.up; d != nil && d.up != nil && d.n != top; d = d.up {
				up++
			}
			to = strings.Repeat("../", up) + strings.Trim(to, "/")
			if to == "" {
				to = "."
			}
		}
		target = []byte(to)
		return nil
	})
	return target, e
}

func (n *node) Statfs(_ context.Context, out *fuse.StatfsOut) syscall.Errno {
	out.Bsize, out.Frsize, out.NameLen = 4096, 4096, 255
	out.Blocks = uint64(n.t.size) / 4096
	return 0
}

type handle struct{ f vfs.File }

func (n *node) Open(_ context.Context, flags uint32) (h fs.FileHandle, _ uint32, e syscall.Errno) {
	if flags&(syscall.O_WRONLY|syscall.O_RDWR) != 0 {
		return nil, 0, syscall.EROFS
	}
	e = guard(func() error {
		f, err := n.t.f.Open(n.n)
		h = &handle{f}
		return err
	})
	return h, fuse.FOPEN_KEEP_CACHE, e
}

func (h *handle) Read(_ context.Context, dest []byte, off int64) (r fuse.ReadResult, e syscall.Errno) {
	e = guard(func() error {
		got, err := h.f.ReadAt(dest, off)
		if err == io.EOF {
			err = nil
		}
		r = fuse.ReadResultData(dest[:got])
		return err
	})
	return r, e
}

var (
	_ fs.NodeGetattrer  = (*node)(nil)
	_ fs.NodeLookuper   = (*node)(nil)
	_ fs.NodeReaddirer  = (*node)(nil)
	_ fs.NodeReadlinker = (*node)(nil)
	_ fs.NodeOpener     = (*node)(nil)
	_ fs.NodeStatfser   = (*node)(nil)
	_ fs.FileReader     = (*handle)(nil)
)
