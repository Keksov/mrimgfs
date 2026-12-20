package main

import (
	"encoding/binary"
	"fmt"
)

// decodeBlock decodes one stored block. src holds the block from its flags byte,
// csize bytes long, with at least 16 zero bytes of padding after it.
//
// Compressed stream: 32-bit LE control words read LSB first, bit 31 is the
// sentinel (reload when the word is 1). Bit 0 = literal byte, 1 = token:
//
//	b0&3==0    1 byte : off=b0>>2, len 3
//	b0&3==1    2 bytes: off=u16>>2, len 3
//	b0&3==2    2 bytes: off=u16>>6, len ((u16>>2)&15)+3
//	b0&7==3    3 bytes: off=b1|b2<<8, len ((b0>>3)&31)+3
//	b0&15==15  3 bytes: run of byte b2, len=u16>>4; if 0, a u32 length follows
//	b0&15==7   4 bytes: off=u32>>15, len ((u32>>4)&0x7ff)+3;
//	           off 0: u32 length and u32 offset follow (12 bytes)
func decodeBlock(src []byte, csize int, dst []byte) (int, error) {
	if csize < 3 || len(src) < csize+16 {
		return 0, fmt.Errorf("short block")
	}
	flags := src[0]
	var bsize, dsize, p int
	if flags&2 != 0 {
		bsize = int(binary.LittleEndian.Uint32(src[1:]))
		dsize = int(binary.LittleEndian.Uint32(src[5:]))
		p = 9
	} else {
		bsize, dsize, p = int(src[1]), int(src[2]), 3
	}
	if bsize != csize {
		return 0, fmt.Errorf("block header size %d != table size %d", bsize, csize)
	}
	if dsize > len(dst) {
		return 0, fmt.Errorf("decompressed size %d too large", dsize)
	}
	if flags&1 == 0 {
		if p+dsize > csize {
			return 0, fmt.Errorf("stored block too short")
		}
		copy(dst, src[p:p+dsize])
		return dsize, nil
	}
	limit := csize + 4
	out := 0
	cw := uint32(1)
	for out < dsize {
		if p > limit {
			return out, fmt.Errorf("overran block at output %d", out)
		}
		if cw == 1 {
			cw = binary.LittleEndian.Uint32(src[p:])
			p += 4
		}
		if cw&1 == 0 {
			cw >>= 1
			dst[out] = src[p]
			out++
			p++
			continue
		}
		cw >>= 1
		f := binary.LittleEndian.Uint32(src[p:])
		b0 := f & 0xff
		var off, ml, tl int
		switch {
		case b0&3 == 0:
			off, ml, tl = int(b0>>2), 3, 1
		case b0&3 == 1:
			off, ml, tl = int((f&0xffff)>>2), 3, 2
		case b0&3 == 2:
			off, ml, tl = int((f&0xffff)>>6), int((f>>2)&15)+3, 2
		case b0&7 == 3:
			off, ml, tl = int((f>>8)&0xffff), int((b0>>3)&31)+3, 3
		case b0&15 == 15:
			n := int((f & 0xffff) >> 4)
			fill := byte(f >> 16)
			p += 3
			if n == 0 {
				n = int(binary.LittleEndian.Uint32(src[p:]))
				p += 4
			}
			if n > dsize-out {
				return out, fmt.Errorf("run of %d past end at output %d", n, out)
			}
			for k := 0; k < n; k++ {
				dst[out+k] = fill
			}
			out += n
			continue
		default:
			off, ml, tl = int(f>>15), int((f>>4)&0x7ff)+3, 4
			if off == 0 {
				ml = int(binary.LittleEndian.Uint32(src[p+4:]))
				off = int(binary.LittleEndian.Uint32(src[p+8:]))
				tl = 12
			}
		}
		if off == 0 || off > out || ml > dsize-out {
			return out, fmt.Errorf("bad match off %d len %d at output %d", off, ml, out)
		}
		st := out - off
		if off >= ml {
			copy(dst[out:out+ml], dst[st:st+ml])
		} else {
			for k := 0; k < ml; k++ {
				dst[out+k] = dst[st+k]
			}
		}
		out += ml
		p += tl
	}
	return out, nil
}
