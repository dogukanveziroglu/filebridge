package nfs3test

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/nfs3"
)

// Null asks whether the server is there.
func (c *Client) Null(ctx context.Context) error {
	_, err := c.Call(ctx, NFS, 3, 0, nil, nil)
	return err
}

// Mount gets the handle for a path, as mount_nfs does.
func (c *Client) Mount(ctx context.Context, by *nfs3.Caller, path string) (nfs3.Handle, error) {
	var args values
	args.add(path)
	if by == nil {
		by = c.By
	}
	b, err := c.Call(ctx, Mount, 3, 1, by, args)
	if err != nil {
		return "", err
	}
	in := &source{left: b}
	status := nfs3.Status(in.number())
	if status != nfs3.OK {
		if err := in.end(); err != nil {
			return "", err
		}
		return "", status
	}
	h := in.handle()
	flavors := make([]uint32, min(in.number(), 16))
	for i := range flavors {
		flavors[i] = in.number()
	}
	if err := in.end(); err != nil {
		return "", err
	}
	if !slices.Contains(flavors, 0) && !slices.Contains(flavors, 1) {
		return "", fmt.Errorf("the server takes neither AUTH_NONE nor AUTH_SYS, but %v", flavors)
	}
	return h, nil
}

// Unmounted gives a path back as macOS does it: with version 1 of MOUNT.
func (c *Client) Unmounted(path string) {
	var args values
	args.add(path)
	_, _ = c.Call(context.Background(), Mount, 1, 3, c.By, args)
}

func (c *Client) GetAttr(ctx context.Context, h nfs3.Handle) (attr *nfs3.Attr, err error) {
	var args values
	args.add(h)
	err = c.ask(ctx, 1, nil, args, func(in *source, isDone bool) {
		if isDone {
			attr = in.attr()
		}
	})
	return attr, err
}

func (c *Client) SetAttr(ctx context.Context, by *nfs3.Caller, h nfs3.Handle, to nfs3.SetAttr, guard *time.Time) (change nfs3.Change, err error) {
	var args values
	if args.add(h, to, guard != nil); guard != nil {
		args.add(*guard)
	}
	return c.changes(ctx, 2, by, args)
}

// changes makes a call that answers only with one change.
func (c *Client) changes(ctx context.Context, procedure uint32, by *nfs3.Caller, args values) (change nfs3.Change, err error) {
	err = c.ask(ctx, procedure, by, args, func(in *source, _ bool) { change = in.change() })
	return change, err
}

func (c *Client) Lookup(ctx context.Context, dir nfs3.Handle, name string) (found nfs3.Lookup, err error) {
	var args values
	args.add(dir, name)
	err = c.ask(ctx, 3, nil, args, func(in *source, isDone bool) {
		if isDone {
			found.Handle, found.Attr = in.handle(), in.maybeAttr()
		}
		found.Directory = in.maybeAttr()
	})
	return found, err
}

func (c *Client) Access(ctx context.Context, by *nfs3.Caller, h nfs3.Handle, wants nfs3.Access) (may nfs3.Access, attr *nfs3.Attr, err error) {
	var args values
	args.add(h, uint32(wants))
	err = c.ask(ctx, 4, by, args, func(in *source, isDone bool) {
		if attr = in.maybeAttr(); isDone {
			may = nfs3.Access(in.number())
		}
	})
	return may, attr, err
}

func (c *Client) ReadLink(ctx context.Context, h nfs3.Handle) (target string, attr *nfs3.Attr, err error) {
	var args values
	args.add(h)
	err = c.ask(ctx, 5, nil, args, func(in *source, isDone bool) {
		if attr = in.maybeAttr(); isDone {
			target = in.text()
		}
	})
	return target, attr, err
}

func (c *Client) Read(ctx context.Context, h nfs3.Handle, offset uint64, count uint32) (r nfs3.Read, err error) {
	var args values
	args.add(h, offset, count)
	err = c.ask(ctx, 6, nil, args, func(in *source, isDone bool) {
		if r.Attr = in.maybeAttr(); isDone {
			n := in.number()
			r.IsEnd = in.yes()
			r.Data = []byte(in.text())
			if uint32(len(r.Data)) != n || n > count {
				in.err = fmt.Errorf("%d bytes, but it says %d, and %d were wanted", len(r.Data), n, count)
			}
		}
	})
	return r, err
}

func (c *Client) Write(ctx context.Context, h nfs3.Handle, offset uint64, data []byte, stable nfs3.Stable) (w nfs3.Write, err error) {
	var args values
	args.add(h, offset, uint32(len(data)), uint32(stable), string(data))
	err = c.ask(ctx, 7, nil, args, func(in *source, isDone bool) {
		if w.Change = in.change(); isDone {
			w.Count, w.Committed, w.Verifier = in.number(), nfs3.Stable(in.number()), in.verifier()
		}
	})
	return w, err
}

func (c *Client) Commit(ctx context.Context, h nfs3.Handle, offset uint64, count uint32) (v nfs3.Verifier, change nfs3.Change, err error) {
	var args values
	args.add(h, offset, count)
	err = c.ask(ctx, 21, nil, args, func(in *source, isDone bool) {
		if change = in.change(); isDone {
			v = in.verifier()
		}
	})
	return v, change, err
}

// makes makes a call that makes something new.
func (c *Client) makes(ctx context.Context, procedure uint32, by *nfs3.Caller, args values) (m nfs3.Made, err error) {
	err = c.ask(ctx, procedure, by, args, func(in *source, isDone bool) {
		if isDone {
			m.Handle, m.Attr = in.maybeHandle(), in.maybeAttr()
		}
		m.Directory = in.change()
	})
	return m, err
}

func (c *Client) Create(ctx context.Context, by *nfs3.Caller, dir nfs3.Handle, name string, how nfs3.Create) (nfs3.Made, error) {
	var args values
	args.add(dir, name)
	switch {
	case how.Verifier != nil:
		args.add(uint32(2), *how.Verifier)
	case how.IsGuarded:
		args.add(uint32(1), how.Attr)
	default:
		args.add(uint32(0), how.Attr)
	}
	return c.makes(ctx, 8, by, args)
}

func (c *Client) MkDir(ctx context.Context, by *nfs3.Caller, dir nfs3.Handle, name string, attr nfs3.SetAttr) (nfs3.Made, error) {
	var args values
	args.add(dir, name, attr)
	return c.makes(ctx, 9, by, args)
}

func (c *Client) SymLink(ctx context.Context, by *nfs3.Caller, dir nfs3.Handle, name, target string, attr nfs3.SetAttr) (nfs3.Made, error) {
	var args values
	args.add(dir, name, attr, target)
	return c.makes(ctx, 10, by, args)
}

// MkPipe asks for a pipe (MKNOD), which nfs3.Handler does not have.
func (c *Client) MkPipe(ctx context.Context, dir nfs3.Handle, name string) (nfs3.Made, error) {
	var args values
	args.add(dir, name, uint32(7), nfs3.SetAttr{})
	return c.makes(ctx, 11, nil, args)
}

func (c *Client) Remove(ctx context.Context, dir nfs3.Handle, name string) (nfs3.Change, error) {
	var args values
	args.add(dir, name)
	return c.changes(ctx, 12, nil, args)
}

func (c *Client) RmDir(ctx context.Context, dir nfs3.Handle, name string) (nfs3.Change, error) {
	var args values
	args.add(dir, name)
	return c.changes(ctx, 13, nil, args)
}

func (c *Client) Rename(ctx context.Context, from nfs3.Handle, name string, to nfs3.Handle, newName string) (out, into nfs3.Change, err error) {
	var args values
	args.add(from, name, to, newName)
	err = c.ask(ctx, 14, nil, args, func(in *source, _ bool) { out, into = in.change(), in.change() })
	return out, into, err
}

func (c *Client) Link(ctx context.Context, h, dir nfs3.Handle, name string) (attr *nfs3.Attr, directory nfs3.Change, err error) {
	var args values
	args.add(h, dir, name)
	err = c.ask(ctx, 15, nil, args, func(in *source, _ bool) { attr, directory = in.maybeAttr(), in.change() })
	return attr, directory, err
}

// ReadDir asks for a part of a folder. How much fits is for ListSize, and most does not count. Unlike a Handler, the server also gives "."
// and "..".
func (c *Client) ReadDir(ctx context.Context, dir nfs3.Handle, cookie uint64, verifier nfs3.Verifier, isPlus bool, _ int) (l nfs3.List, err error) {
	size := c.ListSize
	if size == 0 {
		size = 32 << 10
	}
	names := c.NamesSize
	if names == 0 {
		names = size
	}
	var args values
	args.add(dir, cookie, verifier)
	procedure := uint32(16)
	if isPlus {
		procedure = 17
		args.add(names)
	}
	args.add(size)
	err = c.ask(ctx, procedure, nil, args, func(in *source, isDone bool) {
		length := len(in.left)
		if l.Directory = in.maybeAttr(); !isDone {
			return
		}
		l.Verifier = in.verifier()
		for in.yes() {
			e := nfs3.Entry{FileID: in.large(), Name: in.text(), Cookie: in.large()}
			if isPlus {
				e.Attr, e.Handle = in.maybeAttr(), in.maybeHandle()
			}
			l.Entries = append(l.Entries, e)
		}
		l.IsEnd = in.yes()
		if in.err == nil && length > int(size) {
			in.err = fmt.Errorf("the list has %d bytes, and only %d were allowed", length, size)
		}
	})
	return l, err
}

func (c *Client) FSStat(ctx context.Context, h nfs3.Handle) (s nfs3.FSStat, err error) {
	var args values
	args.add(h)
	err = c.ask(ctx, 18, nil, args, func(in *source, isDone bool) {
		if s.Attr = in.maybeAttr(); !isDone {
			return
		}
		s.TotalBytes, s.FreeBytes, s.AvailableBytes = in.large(), in.large(), in.large()
		s.TotalFiles, s.FreeFiles, s.AvailableFiles = in.large(), in.large(), in.large()
		s.Unchanged = time.Duration(in.number()) * time.Second
	})
	return s, err
}

func (c *Client) FSInfo(ctx context.Context, h nfs3.Handle) (i nfs3.FSInfo, err error) {
	var args values
	args.add(h)
	err = c.ask(ctx, 19, nil, args, func(in *source, isDone bool) {
		if i.Attr = in.maybeAttr(); !isDone {
			return
		}
		i.MostRead, i.BestRead = in.number(), in.number()
		in.number() // steps
		i.MostWrite, i.BestWrite = in.number(), in.number()
		in.number()
		i.BestList, i.MostSize = in.number(), in.large()
		i.TimeStep = time.Duration(in.number())*time.Second + time.Duration(in.number())
		properties := in.number()
		i.HasHardLinks, i.HasSymlinks, i.CanSetTime = properties&1 != 0, properties&2 != 0, properties&16 != 0
	})
	return i, err
}

func (c *Client) PathConf(ctx context.Context, h nfs3.Handle) (p nfs3.PathConf, err error) {
	var args values
	args.add(h)
	err = c.ask(ctx, 20, nil, args, func(in *source, isDone bool) {
		if p.Attr = in.maybeAttr(); !isDone {
			return
		}
		p.MostLinks, p.LongestName, p.RefusesLongName = in.number(), in.number(), in.yes()
		in.yes() // whether only root gives a file away
		p.IgnoresCase, p.KeepsCase = in.yes(), in.yes()
	})
	return p, err
}

// ReadAll reads a file to its end, in steps of so many bytes, as a client has to.
func (c *Client) ReadAll(ctx context.Context, h nfs3.Handle, step uint32) ([]byte, error) {
	var all []byte
	for {
		r, err := c.Read(ctx, h, uint64(len(all)), step)
		if err != nil {
			return all, err
		}
		all = append(all, r.Data...)
		if r.IsEnd {
			return all, nil
		}
		if len(r.Data) == 0 {
			return all, fmt.Errorf("nothing comes after %d bytes, but it is not the end", len(all))
		}
	}
}

// ListAll returns a whole folder, with "." and "..".
func (c *Client) ListAll(ctx context.Context, dir nfs3.Handle, isPlus bool) ([]nfs3.Entry, error) {
	var all []nfs3.Entry
	var cookie uint64
	var verifier nfs3.Verifier
	for {
		l, err := c.ReadDir(ctx, dir, cookie, verifier, isPlus, 0)
		if err != nil {
			return all, err
		}
		all = append(all, l.Entries...)
		if l.IsEnd {
			return all, nil
		}
		if len(l.Entries) == 0 {
			return all, fmt.Errorf("nothing comes after %d entries, but it is not the end", len(all))
		}
		cookie, verifier = l.Entries[len(l.Entries)-1].Cookie, l.Verifier
	}
}
