// Reader for legacy Macrium Reflect v5 image files (.mrimg).
//
// Layout (reverse-engineered from Reflect 5.3 images):
//
//   - The file starts with a chain of stored blocks. Each block has a header:
//     u8 flags (bit0 compressed, bit1 long header), then u32 stored size and
//     u32 decompressed size (long header) or u8/u8 (short header).
//   - Near the end lies the metadata: image ID (8 bytes), u16 file number,
//     u8-length file name, the backup definition XML, disk and partition info,
//     and per partition a header that repeats the file name, followed by 38
//     bytes, a u32 block count and one 30-byte record per 64 KiB block:
//     u64 file offset, MD5 of the decompressed block, u24 stored size,
//     u8 flag (1), u8 number of the file of the set that holds the block, u8 0.
//     A record with stored size 0 is an unused (not saved) block.
//   - The file ends with a u64 metadata offset followed by the marker
//     "__79241006_2651_11D4_" and 19 more bytes.
package main

import (
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	BlockSize = 65536
	recSize   = 30
)

var (
	footerMarker = []byte("__79241006_2651_11D4_")
	zeroMD5, _   = hex.DecodeString("fcd6bcb56c1689fcef28b57c22475bad") // MD5 of 64 KiB of zeros
)

type Record struct {
	Off  uint64
	MD5  [16]byte
	Size uint32
	Flag byte
	File byte
}

func (r Record) Hole() bool  { return r.Size == 0 }
func (r Record) Zeros() bool { return r.Size != 0 && bytes.Equal(r.MD5[:], zeroMD5) }

type Partition struct {
	Index  int
	Volume string // volume path and label as stored in the image
	Blocks int
	table  []byte
}

func (p *Partition) Rec(i int) Record {
	b := p.table[i*recSize:]
	var r Record
	r.Off = binary.LittleEndian.Uint64(b)
	copy(r.MD5[:], b[8:24])
	r.Size = uint32(b[24]) | uint32(b[25])<<8 | uint32(b[26])<<16
	r.Flag, r.File = b[27], b[28]
	return r
}

func (p *Partition) Bytes() int64 { return int64(p.Blocks) * BlockSize }

type Image struct {
	Path    string
	ID      [8]byte
	FileNum uint16
	Name    string
	MetaOff int64
	Parts   []*Partition
	Set     map[int]string // file number -> path, for every file of the set found
	mu      sync.Mutex
	open    map[int]*os.File
}

// readFooter returns the metadata offset of an image file.
func readFooter(f *os.File) (int64, int64, error) {
	st, err := f.Stat()
	if err != nil {
		return 0, 0, err
	}
	size := st.Size()
	n := int64(4096)
	if n > size {
		n = size
	}
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, size-n); err != nil && err != io.EOF {
		return 0, 0, err
	}
	i := bytes.LastIndex(buf, footerMarker)
	if i < 8 {
		return 0, 0, fmt.Errorf("footer marker not found: not a Macrium Reflect v5 image?")
	}
	off := int64(binary.LittleEndian.Uint64(buf[i-8:]))
	if off <= 0 || off >= size {
		return 0, 0, fmt.Errorf("bad metadata offset %d", off)
	}
	return off, size, nil
}

// readHead reads image ID, file number and name of an image file.
func readHead(path string) (id [8]byte, num uint16, name string, metaOff int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	metaOff, _, err = readFooter(f)
	if err != nil {
		return
	}
	h := make([]byte, 300)
	if _, err = f.ReadAt(h, metaOff); err != nil && err != io.EOF {
		return
	}
	err = nil
	copy(id[:], h)
	num = binary.LittleEndian.Uint16(h[8:])
	name = string(h[13 : 13+int(h[12])])
	return
}

func Open(path string) (*Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	metaOff, size, err := readFooter(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	meta := make([]byte, size-metaOff)
	if _, err := f.ReadAt(meta, metaOff); err != nil && err != io.EOF {
		return nil, err
	}
	im := &Image{Path: path, MetaOff: metaOff, open: map[int]*os.File{}}
	copy(im.ID[:], meta)
	im.FileNum = binary.LittleEndian.Uint16(meta[8:])
	nameBytes := meta[13 : 13+int(meta[12])]
	im.Name = string(nameBytes)

	// Partition headers repeat the file name; the block table follows it.
	pos := 13 + len(nameBytes)
	for {
		i := bytes.Index(meta[pos:], nameBytes)
		if i < 0 {
			break
		}
		e := pos + i + len(nameBytes)
		pos = e
		if e+42 > len(meta) {
			break
		}
		count := int(binary.LittleEndian.Uint32(meta[e+38:]))
		tp := e + 42
		if count <= 0 || tp+count*recSize > len(meta) || meta[tp+27] != 1 || meta[tp+29] != 0 {
			continue
		}
		p := &Partition{Index: len(im.Parts), Blocks: count, table: meta[tp : tp+count*recSize]}
		p.Volume = volumeName(meta[:e-len(nameBytes)])
		im.Parts = append(im.Parts, p)
		pos = tp + count*recSize
	}
	if len(im.Parts) == 0 {
		return nil, fmt.Errorf("%s: no partition tables found", path)
	}
	im.findSet()
	return im, nil
}

// volumeName finds the last "\\?\Volume{...}" string before a partition header.
func volumeName(b []byte) string {
	i := bytes.LastIndex(b, []byte(`\\?\Volume{`))
	if i < 1 {
		return ""
	}
	n := int(b[i-1])
	if i+n > len(b) {
		n = len(b) - i
	}
	s := string(b[i : i+n])
	if j := strings.IndexByte(s, 0); j >= 0 {
		s = s[:j]
	}
	if i >= 2 && b[i-2] >= 'A' && b[i-2] <= 'Z' {
		s = string(b[i-2]) + ": " + s
	}
	return s
}

// findSet maps file numbers to the files of the same image in the same folder.
func (im *Image) findSet() {
	im.Set = map[int]string{int(im.FileNum): im.Path}
	dir := filepath.Dir(im.Path)
	prefix := strings.ToUpper(hex.EncodeToString(im.ID[:]))
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(n), ".mrimg") {
			continue
		}
		p := filepath.Join(dir, n)
		if p == im.Path {
			continue
		}
		// Reflect names set files <ID>-NN-NN.mrimg; the header decides.
		if !strings.HasPrefix(strings.ToUpper(n), prefix) {
			continue
		}
		id, num, _, _, err := readHead(p)
		if err == nil && id == im.ID {
			if _, dup := im.Set[int(num)]; !dup {
				im.Set[int(num)] = p
			}
		}
	}
}

func (im *Image) file(num int) (*os.File, error) {
	im.mu.Lock()
	defer im.mu.Unlock()
	if f := im.open[num]; f != nil {
		return f, nil
	}
	p, ok := im.Set[num]
	if !ok {
		return nil, fmt.Errorf("file number %d of image %X is missing (needed by an incremental)", num, im.ID)
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	im.open[num] = f
	return f, nil
}

// ReadBlock fills dst (BlockSize bytes) with block i of partition p.
// scratch is reused between calls. Verifies the MD5 when verify is set.
func (im *Image) ReadBlock(p *Partition, i int, dst []byte, scratch *[]byte, verify bool) error {
	r := p.Rec(i)
	if r.Hole() || r.Zeros() {
		clear(dst[:BlockSize])
		return nil
	}
	f, err := im.file(int(r.File))
	if err != nil {
		return err
	}
	need := int(r.Size) + 16
	if cap(*scratch) < need {
		*scratch = make([]byte, need)
	}
	src := (*scratch)[:need]
	clear(src[r.Size:])
	if _, err := f.ReadAt(src[:r.Size], int64(r.Off)); err != nil {
		return fmt.Errorf("block %d: read at %d: %w", i, r.Off, err)
	}
	n, err := decodeBlock(src, int(r.Size), dst)
	if err != nil {
		return fmt.Errorf("block %d at %d: %w", i, r.Off, err)
	}
	if n != BlockSize {
		return fmt.Errorf("block %d at %d: decoded %d bytes", i, r.Off, n)
	}
	if verify && md5.Sum(dst[:BlockSize]) != r.MD5 {
		return fmt.Errorf("block %d at %d: MD5 mismatch", i, r.Off)
	}
	return nil
}

func (im *Image) Close() {
	im.mu.Lock()
	defer im.mu.Unlock()
	for _, f := range im.open {
		f.Close()
	}
	im.open = map[int]*os.File{}
}
