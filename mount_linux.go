//go:build linux

package main

import (
	"container/list"
	"context"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

// blockCache is a small LRU of decoded blocks.
type blockCache struct {
	mu    sync.Mutex
	max   int
	ll    *list.List
	items map[[2]int]*list.Element
}

type cacheEntry struct {
	key  [2]int
	data []byte
}

func (c *blockCache) get(k [2]int) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.items[k]; ok {
		c.ll.MoveToFront(e)
		return e.Value.(*cacheEntry).data
	}
	return nil
}

func (c *blockCache) put(k [2]int, d []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.items[k]; ok {
		return
	}
	c.items[k] = c.ll.PushFront(&cacheEntry{k, d})
	for c.ll.Len() > c.max {
		e := c.ll.Back()
		c.ll.Remove(e)
		delete(c.items, e.Value.(*cacheEntry).key)
	}
}

type mrRoot struct {
	fs.Inode
	im    *Image
	cache *blockCache
}

var _ = (fs.NodeOnAdder)((*mrRoot)(nil))

func (r *mrRoot) OnAdd(ctx context.Context) {
	for _, p := range r.im.Parts {
		n := &partNode{im: r.im, p: p, cache: r.cache}
		ch := r.NewPersistentInode(ctx, n, fs.StableAttr{Mode: syscall.S_IFREG})
		r.AddChild(fmt.Sprintf("part%d.raw", p.Index), ch, false)
	}
}

type partNode struct {
	fs.Inode
	im    *Image
	p     *Partition
	cache *blockCache
}

var _ = (fs.NodeGetattrer)((*partNode)(nil))
var _ = (fs.NodeOpener)((*partNode)(nil))
var _ = (fs.NodeReader)((*partNode)(nil))

func (n *partNode) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	out.Mode = syscall.S_IFREG | 0444
	out.Size = uint64(n.p.Bytes())
	out.Blksize = BlockSize
	return 0
}

func (n *partNode) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	if flags&(syscall.O_WRONLY|syscall.O_RDWR) != 0 {
		return nil, 0, syscall.EROFS
	}
	return nil, fuse.FOPEN_KEEP_CACHE, 0
}

func (n *partNode) block(i int) ([]byte, error) {
	k := [2]int{n.p.Index, i}
	if d := n.cache.get(k); d != nil {
		return d, nil
	}
	d := make([]byte, BlockSize)
	var scratch []byte
	if err := n.im.ReadBlock(n.p, i, d, &scratch, true); err != nil {
		return nil, err
	}
	n.cache.put(k, d)
	return d, nil
}

func (n *partNode) Read(ctx context.Context, fh fs.FileHandle, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	size := n.p.Bytes()
	if off >= size {
		return fuse.ReadResultData(nil), 0
	}
	if off+int64(len(dest)) > size {
		dest = dest[:size-off]
	}
	got := 0
	for got < len(dest) {
		pos := off + int64(got)
		i := int(pos / BlockSize)
		in := int(pos % BlockSize)
		var c int
		if r := n.p.Rec(i); r.Hole() || r.Zeros() {
			c = min(BlockSize-in, len(dest)-got)
			clear(dest[got : got+c])
		} else {
			d, err := n.block(i)
			if err != nil {
				fmt.Fprintln(os.Stderr, "read:", err)
				return nil, syscall.EIO
			}
			c = copy(dest[got:], d[in:])
		}
		got += c
	}
	return fuse.ReadResultData(dest), 0
}

func cmdMount(args []string) error {
	if len(args) != 2 {
		usage()
	}
	im, err := Open(args[0])
	if err != nil {
		return err
	}
	root := &mrRoot{im: im, cache: &blockCache{max: 1024, ll: list.New(), items: map[[2]int]*list.Element{}}}
	srv, err := fs.Mount(args[1], root, &fs.Options{
		MountOptions: fuse.MountOptions{
			FsName:       "mrimgfs",
			Name:         "mrimgfs",
			DirectMount:  true,
			MaxReadAhead: 1 << 20,
		},
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "mounted %s on %s: ", im.Name, args[1])
	for _, p := range im.Parts {
		fmt.Fprintf(os.Stderr, "part%d.raw (%s) ", p.Index, p.Volume)
	}
	fmt.Fprintln(os.Stderr, "\nunmount with: umount", args[1])
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sig
		srv.Unmount()
	}()
	srv.Wait()
	return nil
}
