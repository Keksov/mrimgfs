// mrimgfs: read legacy Macrium Reflect v5 images without Windows.
//
//	mrimgfs info    <file.mrimg>
//	mrimgfs extract [-j N] [-noverify] <file.mrimg> <partition> <out.raw>
//	mrimgfs mount   <file.mrimg> <dir>            (Linux, FUSE)
//
// For an incremental image give its own file; the older files of the set
// must be in the same folder. The output of extract is a sparse raw image of
// one partition, which ntfs-3g (Linux) or hdiutil (macOS) can mount read-only.
package main

import (
	"flag"
	"fmt"
	"os"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  mrimgfs info    <file.mrimg>
  mrimgfs extract [-j N] [-noverify] <file.mrimg> <partition> <out.raw>
  mrimgfs mount   <file.mrimg> <dir>     (Linux only, needs FUSE)`)
	os.Exit(2)
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "info":
		err = cmdInfo(os.Args[2:])
	case "extract":
		err = cmdExtract(os.Args[2:])
	case "mount":
		err = cmdMount(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "mrimgfs:", err)
		os.Exit(1)
	}
}

func gib(n int64) string { return fmt.Sprintf("%.2f GiB", float64(n)/(1<<30)) }

func cmdInfo(args []string) error {
	if len(args) != 1 {
		usage()
	}
	im, err := Open(args[0])
	if err != nil {
		return err
	}
	fmt.Printf("image %X, file number %d, name %q, metadata at %d\n", im.ID, im.FileNum, im.Name, im.MetaOff)
	nums := make([]int, 0, len(im.Set))
	for n := range im.Set {
		nums = append(nums, n)
	}
	sort.Ints(nums)
	for _, n := range nums {
		fmt.Printf("  set file %d: %s\n", n, im.Set[n])
	}
	for _, p := range im.Parts {
		perFile := map[int]int{}
		var holes, zeros int
		for i := 0; i < p.Blocks; i++ {
			r := p.Rec(i)
			switch {
			case r.Hole():
				holes++
			case r.Zeros():
				zeros++
			default:
				perFile[int(r.File)]++
			}
		}
		fmt.Printf("partition %d: %s, %d blocks (%s), unused %d, zero %d, data blocks by file %v\n",
			p.Index, p.Volume, p.Blocks, gib(p.Bytes()), holes, zeros, perFile)
		for f := range perFile {
			if _, ok := im.Set[f]; !ok {
				fmt.Printf("  WARNING: file number %d of the set is missing\n", f)
			}
		}
	}
	return nil
}

func cmdExtract(args []string) error {
	fs := flag.NewFlagSet("extract", flag.ExitOnError)
	jobs := fs.Int("j", 4, "parallel decoders")
	noverify := fs.Bool("noverify", false, "skip MD5 checks")
	fs.Parse(args)
	if fs.NArg() != 3 {
		usage()
	}
	im, err := Open(fs.Arg(0))
	if err != nil {
		return err
	}
	pi, err := strconv.Atoi(fs.Arg(1))
	if err != nil || pi < 0 || pi >= len(im.Parts) {
		return fmt.Errorf("partition must be 0..%d", len(im.Parts)-1)
	}
	p := im.Parts[pi]
	out, err := os.OpenFile(fs.Arg(2), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	defer out.Close()

	var next, done, bad atomic.Int64
	var wbytes atomic.Int64
	var badMu sync.Mutex
	var badList []string
	var wg sync.WaitGroup
	var writeErr atomic.Value
	start := time.Now()
	for w := 0; w < *jobs; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, BlockSize)
			var scratch []byte
			for {
				i := int(next.Add(1) - 1)
				if i >= p.Blocks || writeErr.Load() != nil {
					return
				}
				r := p.Rec(i)
				if r.Hole() || r.Zeros() {
					done.Add(1)
					continue
				}
				if err := im.ReadBlock(p, i, buf, &scratch, !*noverify); err != nil {
					bad.Add(1)
					badMu.Lock()
					badList = append(badList, err.Error())
					badMu.Unlock()
					done.Add(1)
					continue
				}
				if _, err := out.WriteAt(buf, int64(i)*BlockSize); err != nil {
					writeErr.Store(err)
					return
				}
				wbytes.Add(BlockSize)
				done.Add(1)
			}
		}()
	}
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				el := time.Since(start).Seconds()
				fmt.Fprintf(os.Stderr, "%d/%d blocks (%.1f%%), written %s, %.0f MB/s, errors %d\n",
					done.Load(), p.Blocks, 100*float64(done.Load())/float64(p.Blocks),
					gib(wbytes.Load()), float64(wbytes.Load())/1e6/el, bad.Load())
			}
		}
	}()
	wg.Wait()
	close(stop)
	if e := writeErr.Load(); e != nil {
		return fmt.Errorf("write: %v", e)
	}
	if err := out.Truncate(p.Bytes()); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	sort.Strings(badList)
	for _, b := range badList {
		fmt.Fprintln(os.Stderr, "bad", b)
	}
	fmt.Fprintf(os.Stderr, "done: %s partition, %s data written in %s, %d bad blocks (left as zeros)\n",
		gib(p.Bytes()), gib(wbytes.Load()), time.Since(start).Round(time.Second), bad.Load())
	if bad.Load() > 0 {
		return fmt.Errorf("%d bad blocks", bad.Load())
	}
	return nil
}
