package workspacehost

import (
	"bytes"
	"context"
	"io"
	"os"
	"runtime"
	"testing"
)

func TestRepairSnapshotPrivateAndSizeBound(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	if runtime.GOOS == "windows" {
		t.Setenv("TMP", dir)
	}
	source := bytes.Repeat([]byte("abcd"), (8<<20)/4+1)
	snapshot, release, err := privateSnapshot(context.Background(), bytes.NewReader(source), int64(len(source)))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	f, ok := snapshot.(*os.File)
	if !ok {
		t.Fatal("large snapshot should not duplicate the entire archive in memory")
	}
	if other, err := os.Open(f.Name()); err == nil {
		other.Close()
		t.Fatal("another handle can open the private snapshot")
	}
	source[0] = 'z'
	b := make([]byte, 4)
	if _, err = snapshot.ReadAt(b, 0); err != nil || string(b) != "abcd" {
		t.Fatal("snapshot followed source mutation")
	}
	release()
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("closing the snapshot left a file behind")
	}
	for _, size := range []int64{int64(len(source) - 1), int64(len(source) + 1), 7} {
		if _, close, err := privateSnapshot(context.Background(), bytes.NewReader(source), size); err == nil {
			close()
			t.Fatal("wrong source length accepted")
		}
	}
	cancelled, stop := context.WithCancel(context.Background())
	stop()
	if _, close, err := privateSnapshot(cancelled, io.LimitReader(bytes.NewReader(source), 128), 128); err == nil {
		close()
		t.Fatal("cancelled snapshot succeeded")
	}
}
