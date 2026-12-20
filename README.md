# mrimgfs

Read legacy Macrium Reflect v5 disk images (`.mrimg`) without Windows and without Macrium software.

`mrimgfs` lists the partitions in an image, writes a partition out as a raw image, or (on Linux) mounts the image with FUSE so that a partition shows up as a read-only file you can mount with `ntfs-3g`. Incremental images work: the tool finds the older files of the set in the same folder and takes each block from the right file.

It was written to rescue files from old backups after the disk they came from had died. It is not affiliated with or endorsed by Macrium Software.

## What it supports

Tested on images made by Macrium Reflect 5.3 (Windows 7): full images and their incrementals, "High" compression, intelligent sector copy, no password.

Not supported, or not tested:

- Reflect X `.mrimgx` and `.mrbakx` files: a different format. Macrium documents it in [macrium/mrimgx_file_layout](https://github.com/macrium/mrimgx_file_layout), together with Windows code that reads such files and restores them to a VHDX.
- Password-protected or AES-encrypted images: not supported.
- Reflect 6/7/8 images: untested. They may or may not use the same layout.
- Images split into several files by size: untested.
- Differential images: untested (they should work like incrementals).

If an image does not open, `mrimgfs info` says what it could not find. Bug reports with the output are welcome; please do not attach images that hold private data.

## Usage

```
mrimgfs info    <file.mrimg>
mrimgfs extract [-j N] [-noverify] <file.mrimg> <partition> <out.raw>
mrimgfs mount   <file.mrimg> <dir>         # Linux only, needs FUSE
```

For an incremental image, pass the newest file of the set (for example `...-04-04.mrimg`); `info` lists the set files it found.

### Linux: mount without extracting

```sh
mrimgfs info backup/0123456789ABCDEF-04-04.mrimg
mkdir -p /mnt/mr /mnt/c
mrimgfs mount backup/0123456789ABCDEF-04-04.mrimg /mnt/mr &
ntfs-3g -o ro /mnt/mr/part1.raw /mnt/c
cp "/mnt/c/Users/me/Desktop/video.mov" /some/safe/place/
umount /mnt/c; umount /mnt/mr
```

Blocks are decoded on demand and checked against the MD5 stored in the image; a block that fails the check gives an I/O error instead of wrong data. Run it as root, or make sure `fusermount` is available.

### Any system: extract a partition

```sh
mrimgfs extract backup/0123456789ABCDEF-00-00.mrimg 1 c.raw
```

The output is a sparse raw image of the partition: unused blocks are not written. It needs as much free space as the used part of the partition. Blocks that fail to decode or fail the MD5 check are left as zeros and listed at the end, and the exit code is 1.

On macOS the raw image can be attached read-only with `hdiutil attach -readonly -imagekey diskimage-class=CRawDiskImage c.raw`; macOS reads NTFS natively (read-only). This path has not been tested yet.

## Build

Go 1.24 or newer:

```sh
go build -o mrimgfs .
GOOS=darwin GOARCH=arm64 go build -o mrimgfs-darwin-arm64 .
GOOS=linux  GOARCH=amd64 CGO_ENABLED=0 go build -o mrimgfs-linux-amd64 .
```

## File format

![Layout of a legacy .mrimg file: data blocks, metadata with per-partition block tables, footer, and how an incremental points into older files](docs/format.svg)

Reverse-engineered from Reflect 5.3 images; field names are guesses. All integers are little-endian.

**Data blocks.** The file starts with the stored blocks of all partitions, back to back. Each holds 64 KiB of a partition:

| bytes | field |
|---|---|
| 1 | flags: bit 0 compressed, bit 1 long header |
| 4 | stored size of the block, header included (1 byte with a short header) |
| 4 | decompressed size, 65536 (1 byte with a short header) |
| … | data |

Uncompressed blocks hold the data as is. Compressed blocks use a QuickLZ-like stream: 32-bit control words read from the lowest bit, the highest set bit is a sentinel (load the next word when the word equals 1). Bit 0 is a literal byte; bit 1 is a token, decoded by its first byte `b0`:

| condition | size | meaning |
|---|---|---|
| `b0&3 == 0` | 1 | copy 3 bytes from `b0>>2` back |
| `b0&3 == 1` | 2 | copy 3 bytes from `u16>>2` back |
| `b0&3 == 2` | 2 | copy `((u16>>2)&15)+3` bytes from `u16>>6` back |
| `b0&7 == 3` | 3 | copy `((b0>>3)&31)+3` bytes from `u16` (bytes 1–2) back |
| `b0&15 == 15` | 3 | repeat byte 2 `u16>>4` times; if that is 0, a u32 count follows (7 bytes) |
| `b0&15 == 7` | 4 | copy `((u32>>4)&0x7ff)+3` bytes from `u32>>15` back; if the offset is 0, a u32 length and a u32 offset follow (12 bytes) |

**Footer.** The file ends with a u64 offset of the metadata, the marker `__79241006_2651_11D4_`, and 19 more bytes.

**Metadata.** Image ID (8 bytes; the file name starts with it in hex), u16 file number within the set (0 for the full image, 1 for the first incremental, …), u8 length and the file name as it was written, the backup definition XML, the disk's MBR and partition details. Then, for each partition, a header that ends with the file name again, 38 more bytes, a u32 block count and one 30-byte record per 64 KiB block of the partition:

| bytes | field |
|---|---|
| 8 | offset of the stored block in its file |
| 16 | MD5 of the decompressed 64 KiB |
| 3 | stored size; 0 means the block was not saved (unused space, read as zeros) |
| 1 | flag, always 1 so far |
| 1 | file number of the set file that holds the block |
| 1 | 0 |

An incremental image carries a full table; unchanged blocks point into older files of the set.

## Acknowledgements

This tool started from [leafarhz/mrimg-reader](https://github.com/leafarhz/mrimg-reader), an earlier attempt to read `.mrimg` files without Windows; no code was taken from it, the format above was worked out anew. The compressed stream turned out to be close to [QuickLZ](http://www.quicklz.com/) level 3, with Macrium's own token forms.

## License

MIT, see [LICENSE](LICENSE).
