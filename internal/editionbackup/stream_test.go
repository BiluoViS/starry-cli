package editionbackup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"runtime"
	"testing"
)

type zeroStream struct {
	remaining int64
	changed   bool
}

func (r *zeroStream) Read(b []byte) (int, error) {
	if len(b) > 64<<10 {
		return 0, errors.New("unbounded media read")
	}
	if r.remaining == 0 {
		return 0, io.EOF
	}
	n := min(int64(len(b)), r.remaining)
	clear(b[:n])
	if r.changed {
		b[0] = 1
		r.changed = false
	}
	r.remaining -= n
	return int(n), nil
}
func (r *zeroStream) Close() error { return nil }

func TestStream128MiBArchiveIsBoundedAndRejectsChangedSecondPass(t *testing.T) {
	const size = int64(128 << 20)
	m, blobs := fixture()
	d := sha256.New()
	if _, err := io.Copy(d, &zeroStream{remaining: size}); err != nil {
		t.Fatal(err)
	}
	hash := hex.EncodeToString(d.Sum(nil))
	for _, n := range m["nodes"].([]map[string]any) {
		n["media"] = []any{map[string]any{"logical_path": "media/large", "reference_role": "background", "sha256": hash, "byte_size": size}}
	}
	raw, _ := json.Marshal(m)
	id := sum(raw)
	for _, changed := range []bool{false, true} {
		calls := 0
		open := func(_ context.Context, h string) (io.ReadCloser, error) {
			if h == hash {
				calls++
				return &zeroStream{remaining: size, changed: changed && calls == 2}, nil
			}
			if h == "" {
				return io.NopCloser(bytes.NewReader(raw)), nil
			}
			return io.NopCloser(bytes.NewReader(blobs[h])), nil
		}
		file, err := os.CreateTemp(t.TempDir(), "archive")
		if err != nil {
			t.Fatal(err)
		}
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		summary, err := WriteStream(context.Background(), file, id, open)
		if changed {
			if err == nil {
				t.Fatal("changed media accepted")
			}
		} else {
			if err != nil || summary.Bytes < size {
				t.Fatal(summary, err)
			}
			st, err := file.Stat()
			if err != nil {
				t.Fatal(err)
			}
			verified, err := Verify(context.Background(), file, st.Size(), id)
			if err != nil || verified != summary {
				t.Fatal(verified, err)
			}
			runtime.ReadMemStats(&after)
			t.Logf("128MiB write+verify allocated %d bytes; maximum source read 64KiB", after.TotalAlloc-before.TotalAlloc)
			if after.TotalAlloc-before.TotalAlloc >= 16<<20 {
				t.Fatal("media-sized allocation detected")
			}
		}
		if calls != 2 {
			t.Fatal("expected CRC and write passes", calls)
		}
		file.Close()
	}
}

func TestStreamCancellationAndSinkFailureAreNotSuccessful(t *testing.T) {
	m, blobs := fixture()
	raw, _ := json.Marshal(m)
	id := sum(raw)
	ctx, cancel := context.WithCancel(context.Background())
	_, err := WriteStream(ctx, io.Discard, id, func(_ context.Context, h string) (io.ReadCloser, error) {
		if h == "" {
			return io.NopCloser(bytes.NewReader(raw)), nil
		}
		cancel()
		return io.NopCloser(bytes.NewReader(blobs[h])), nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	_, err = WriteStream(context.Background(), failedSink{}, id, func(_ context.Context, h string) (io.ReadCloser, error) {
		if h == "" {
			return io.NopCloser(bytes.NewReader(raw)), nil
		}
		return io.NopCloser(bytes.NewReader(blobs[h])), nil
	})
	if err == nil {
		t.Fatal("sink failure reported success")
	}
}

type failedSink struct{}

func (failedSink) Write(b []byte) (int, error) { return 0, errors.New("storage full") }
