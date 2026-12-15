package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestHashRegularFreshBoundedDescriptor(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "tool")
	original := make([]byte, 150000)
	for i := range original {
		original[i] = byte(i)
	}
	if err := os.WriteFile(path, original, 0700); err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256(original)
	digest, size, err := HashRegular(context.Background(), path, 200000, func(reader io.ReaderAt) error {
		header := make([]byte, 4)
		_, err := reader.ReadAt(header, 0)
		if string(header) != string(original[:4]) {
			t.Fatal(header)
		}
		return err
	})
	if err != nil || digest != hex.EncodeToString(want[:]) || size != int64(len(original)) {
		t.Fatal(digest, size, err)
	}
	if _, _, err = HashRegular(context.Background(), path, 100, nil); err == nil {
		t.Fatal("oversize tool admitted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err = HashRegular(ctx, path, 200000, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	original[0]++
	if err = os.WriteFile(path, original, 0700); err != nil {
		t.Fatal(err)
	}
	changed, _, err := HashRegular(context.Background(), path, 200000, nil)
	if err != nil || changed == digest {
		t.Fatal("hash reused stale bytes", changed, err)
	}
	if _, _, err = HashRegular(context.Background(), path, 200000, func(io.ReaderAt) error { return os.WriteFile(path, []byte("changed during native inspection"), 0700) }); err == nil {
		t.Fatal("native header and digest may describe different bytes")
	}
	link := filepath.Join(t.TempDir(), "link")
	if err = os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, _, err = HashRegular(context.Background(), link, 200000, nil); err == nil {
		t.Fatal("symlink admitted")
	}
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err = syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err = HashRegular(context.Background(), fifo, 200000, nil); err == nil {
		t.Fatal("FIFO admitted")
	}
}
