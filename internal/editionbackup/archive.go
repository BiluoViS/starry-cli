package editionbackup

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash/crc32"
	"io"
	"sort"
)

// MaxArchiveBytes includes space for the manifest and fixed ZIP headers.
const MaxArchiveBytes = MaxDistinctBlobBytes + (2 << 20)

// Summary contains no source IDs, content, connection data or credentials.
type Summary struct {
	Edition       string `json:"edition_id"`
	Nodes         int    `json:"node_count"`
	Blobs         int    `json:"blob_count"`
	Bytes         int64  `json:"blob_bytes"`
	ManifestBytes int64  `json:"manifest_bytes"`
}

// ContentBytes counts the manifest and distinct blobs, excluding ZIP headers.
func (s Summary) ContentBytes() int64 { return s.Bytes + s.ManifestBytes }

type Read func(ctx context.Context, hash string) ([]byte, error) // empty hash requests the manifest
type Open func(ctx context.Context, hash string) (io.ReadCloser, error)

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(b)
}

// Write constructs an uncompressed deterministic ZIP. The caller publishes the
// private staging file only after Write (including final headers) succeeds.
func Write(ctx context.Context, w io.Writer, edition string, read Read) (Summary, error) {
	return WriteStream(ctx, w, edition, func(ctx context.Context, h string) (io.ReadCloser, error) {
		b, err := read(ctx, h)
		return io.NopCloser(bytes.NewReader(b)), err
	})
}

// WriteStream holds only bounded manifest/payload bytes. Media is read twice:
// once for ZIP32's required CRC, then again for the canonical raw entry. Both
// passes verify size and digest; a changed source can never be published.
func WriteStream(ctx context.Context, w io.Writer, edition string, open Open) (Summary, error) {
	if !digest.MatchString(edition) {
		return Summary{}, invalid
	}
	if err := ctx.Err(); err != nil {
		return Summary{}, err
	}
	read := func(h string, limit int64) ([]byte, error) {
		r, err := open(ctx, h)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		b, err := io.ReadAll(io.LimitReader(contextReader{ctx, r}, limit+1))
		if err != nil {
			return nil, err
		}
		if int64(len(b)) > limit {
			return nil, invalid
		}
		return b, nil
	}
	m, err := read("", manifestLimit)
	if err != nil {
		return Summary{}, err
	}
	g, err := parse(m, edition)
	if err != nil {
		return Summary{}, err
	}
	z := zip.NewWriter(w)
	header := func(name string, size uint64, crc uint32) (io.Writer, error) {
		h := &zip.FileHeader{Name: name, CreatorVersion: 20, ReaderVersion: 10, Method: zip.Store, CRC32: crc, CompressedSize64: size, UncompressedSize64: size}
		h.SetMode(0600)
		return z.CreateRaw(h)
	}
	entry := func(name string, b []byte) error {
		f, e := header(name, uint64(len(b)), crc32.ChecksumIEEE(b))
		if e != nil {
			return e
		}
		_, e = f.Write(b)
		return e
	}
	if err = entry("manifest.json", m); err != nil {
		return Summary{}, err
	}
	keys := make([]string, 0, len(g.sizes))
	for key := range g.sizes {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	buffer := make([]byte, 64<<10)
	transfer := func(h string, dst io.Writer) (uint32, error) {
		r, err := open(ctx, h)
		if err != nil {
			return 0, err
		}
		defer r.Close()
		d, crc := sha256.New(), crc32.NewIEEE()
		n, err := io.CopyBuffer(io.MultiWriter(dst, d, crc), io.LimitReader(contextReader{ctx, r}, g.sizes[h]+1), buffer)
		if err != nil {
			return 0, err
		}
		if n != g.sizes[h] || hex.EncodeToString(d.Sum(nil)) != h {
			return 0, invalid
		}
		return crc.Sum32(), nil
	}
	for _, h := range keys {
		if err = ctx.Err(); err != nil {
			return Summary{}, err
		}
		if len(g.payloads[h]) == 0 {
			crc, e := transfer(h, io.Discard)
			if e != nil {
				return Summary{}, e
			}
			f, e := header("blobs/"+h, uint64(g.sizes[h]), crc)
			if e != nil {
				return Summary{}, e
			}
			got, e := transfer(h, f)
			if e != nil {
				return Summary{}, e
			}
			if got != crc {
				return Summary{}, invalid
			}
			continue
		}
		b, e := read(h, payloadLimit)
		if e != nil {
			return Summary{}, e
		}
		if int64(len(b)) != g.sizes[h] || sum(b) != h {
			return Summary{}, invalid
		}
		for _, n := range g.payloads[h] {
			if e = n.checkPayload(b); e != nil {
				return Summary{}, e
			}
		}
		if e = entry("blobs/"+h, b); e != nil {
			return Summary{}, e
		}
	}
	if err = z.Close(); err != nil {
		return Summary{}, err
	}
	if err = ctx.Err(); err != nil {
		return Summary{}, err
	}
	return Summary{edition, g.nodes, len(keys), g.total, int64(len(m))}, nil
}

// Verify reads in place, never extracting entries or trusting archive filenames
// as local paths. The expected edition must come from outside this archive.
func Verify(ctx context.Context, input io.ReaderAt, size int64, edition string) (Summary, error) {
	if size > MaxArchiveBytes {
		return Summary{}, offlineSizeLimit
	}
	if !digest.MatchString(edition) || size < 22 {
		return Summary{}, invalid
	}
	var end [22]byte
	if _, e := input.ReadAt(end[:], size-22); e != nil {
		return Summary{}, invalid
	}
	u := binary.LittleEndian
	count := int(u.Uint16(end[10:]))
	central := int64(u.Uint32(end[12:]))
	offset := int64(u.Uint32(end[16:]))
	if u.Uint32(end[:]) != 0x06054b50 || u.Uint32(end[4:]) != 0 || int(u.Uint16(end[8:])) != count || count < 2 || count > countLimit+1 || central > 1<<20 || offset+central != size-22 || u.Uint16(end[20:]) != 0 {
		return Summary{}, invalid
	}
	z, err := zip.NewReader(input, size)
	if err != nil || len(z.File) != count {
		return Summary{}, invalid
	}
	entries := map[string]*zip.File{}
	for _, f := range z.File {
		if _, dup := entries[f.Name]; dup || !f.Mode().IsRegular() || f.Method != zip.Store || f.Flags != 0 || f.UncompressedSize64 != f.CompressedSize64 || f.UncompressedSize64 > blobLimit || len(f.Extra) != 0 || f.Comment != "" {
			return Summary{}, invalid
		}
		if f.Name != "manifest.json" && (len(f.Name) != 70 || f.Name[:6] != "blobs/" || !digest.MatchString(f.Name[6:])) {
			return Summary{}, invalid
		}
		entries[f.Name] = f
	}
	canonical := sha256.New()
	used := map[string]bool{}
	s, e := WriteStream(ctx, canonical, edition, func(_ context.Context, h string) (io.ReadCloser, error) {
		name := "blobs/" + h
		limit := int64(blobLimit)
		if h == "" {
			name = "manifest.json"
			limit = manifestLimit
		}
		f := entries[name]
		if f == nil || f.UncompressedSize64 > uint64(limit) {
			return nil, invalid
		}
		used[name] = true
		r, e := f.Open()
		if e != nil {
			return nil, invalid
		}
		return r, nil
	})
	if e != nil {
		if ctx.Err() != nil {
			return Summary{}, ctx.Err()
		}
		return Summary{}, e
	}
	if len(used) != len(entries) {
		return Summary{}, invalid
	}
	// Checking the generated representation also rejects hidden prefixes, trailing
	// data, alternative local filenames and overlapping regions in central headers.
	actual := sha256.New()
	n, e := io.Copy(actual, contextReader{ctx, io.NewSectionReader(input, 0, size)})
	if e != nil || n != size || hex.EncodeToString(actual.Sum(nil)) != hex.EncodeToString(canonical.Sum(nil)) {
		return Summary{}, invalid
	}
	if e = ctx.Err(); e != nil {
		return Summary{}, e
	}
	return s, nil
}
