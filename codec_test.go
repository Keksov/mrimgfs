package main

import (
	"encoding/binary"
	"testing"
)

// block builds a long-header block: flags, u32 stored size, u32 decompressed size, body.
func block(flags byte, dsize int, body []byte) []byte {
	b := make([]byte, 9, 9+len(body)+16)
	b[0] = flags
	binary.LittleEndian.PutUint32(b[1:], uint32(9+len(body)))
	binary.LittleEndian.PutUint32(b[5:], uint32(dsize))
	b = append(b, body...)
	return append(b, make([]byte, 16)...) // padding the decoder may read past the end
}

func le32(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }

func TestDecodeAllTokenForms(t *testing.T) {
	var s []byte
	// 4 literals, then 10 tokens; the bit after the last item is the sentinel.
	s = append(s, le32(0b1111111111_0000|1<<14)...)
	s = append(s, "abcd"...)
	s = append(s, 4<<2)                   // 1 byte, off 4 len 3: "abc"
	s = append(s, 7<<2|1, 0)              // 2 bytes, off 7 len 3: "abc"
	s = append(s, 0x8a, 0x02)             // 2 bytes, off 10 len 5: "abcda"
	s = append(s, 1<<3|3, 15, 0)          // 3 bytes, off 15 len 4: "abcd"
	s = append(s, 5<<4|15, 0, 'z')        // run of 5 'z'
	s = append(s, 15, 0, 'y')             // run with u32 length: 3 'y'
	s = append(s, le32(3)...)             //
	s = append(s, le32(27<<15|1<<4|7)...) // 4 bytes, off 27 len 4: "abcd"
	s = append(s, le32(7)...)             // extended match: u32 len 6, u32 off 31
	s = append(s, le32(6)...)
	s = append(s, le32(31)...)
	s = append(s, 1<<2) // 1 byte, off 1 len 3: overlapping copy "bbb"

	want := "abcd" + "abc" + "abc" + "abcda" + "abcd" + "zzzzz" + "yyy" + "abcd" + "abcdab" + "bbb"
	src := block(3, len(want), s)
	dst := make([]byte, BlockSize)
	n, err := decodeBlock(src, len(src)-16, dst)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(dst[:n]); got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestDecodeStoredBlock(t *testing.T) {
	src := block(2, 5, []byte("hello"))
	dst := make([]byte, BlockSize)
	n, err := decodeBlock(src, len(src)-16, dst)
	if err != nil || string(dst[:n]) != "hello" {
		t.Fatalf("got %q, %v", dst[:n], err)
	}
}

func TestDecodeRejectsBadInput(t *testing.T) {
	dst := make([]byte, BlockSize)
	// Match before any output.
	bad := block(3, 3, append(le32(1|1<<1), 1<<2))
	if _, err := decodeBlock(bad, len(bad)-16, dst); err == nil {
		t.Error("match with offset past the output was accepted")
	}
	// Table size disagrees with the block header.
	ok := block(2, 1, []byte("x"))
	if _, err := decodeBlock(ok, len(ok)-15, dst); err == nil {
		t.Error("size mismatch was accepted")
	}
}
