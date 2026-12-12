package library

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/object"
)

func TestVerifiedBlockRejectsChangedBytes(t *testing.T) {
	data := []byte("first")
	id := object.ID(data)
	path := filepath.Join(t.TempDir(), id)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	var cache blockVerificationCache
	verify := func() error {
		t.Helper()
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		return cache.verify(t.Context(), f, id, int64(len(data)))
	}
	if err := verify(); err != nil {
		t.Fatal(err)
	}
	if err := verify(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond * 2)
	if err := os.WriteFile(path, []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := verify(); !errors.Is(err, errCorruptObject) {
		t.Fatalf("changed same-sized block with original mtime: %v", err)
	}
}

func TestVerifiedBlocksWithSamePrefixStayWarm(t *testing.T) {
	var cache blockVerificationCache
	dir := t.TempDir()
	for pass := range 2 {
		for _, text := range []string{"test7", "test34"} { // Both SHA-256 digests start with bd7.
			id := object.ID([]byte(text))
			path := filepath.Join(dir, id)
			if pass == 0 {
				if err := os.WriteFile(path, []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
			}
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := cache.verify(t.Context(), f, id, int64(len(text))); err != nil {
				t.Fatal(err)
			}
			pos, err := f.Seek(0, io.SeekCurrent)
			if err := errors.Join(err, f.Close()); err != nil || pass == 1 && pos != 0 {
				t.Fatalf("pass %d: read %d bytes, %v", pass, pos, err)
			}
		}
	}
}

func TestBlockVerificationWorkingSetAndEviction(t *testing.T) {
	var cache blockVerificationCache
	for i := range maxVerifiedBlocks {
		cache.remember(strconv.Itoa(i), verifiedBlock{id: "old"})
	}
	cache.remember("1", verifiedBlock{id: "new"})
	if len(cache.entries) != maxVerifiedBlocks || cache.entries["0"].id != "old" || cache.entries["1"].id != "new" {
		t.Fatal("updating an existing stamp discarded an unrelated block")
	}
	cache.remember("another", verifiedBlock{id: "next"})
	if _, ok := cache.entries["0"]; ok || len(cache.entries) != maxVerifiedBlocks || cache.entries["another"].id != "next" {
		t.Fatal("expected bounded eviction of the oldest entry")
	}
}

func BenchmarkBlockVerification(b *testing.B) {
	data := make([]byte, object.MaxBlockSize)
	id := object.ID(data)
	path := filepath.Join(b.TempDir(), id)
	if err := os.WriteFile(path, data, 0600); err != nil {
		b.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		b.Fatal(err)
	}
	defer f.Close()
	for _, mode := range []string{"cold", "warm"} {
		b.Run(mode, func(b *testing.B) {
			var cache blockVerificationCache
			for b.Loop() {
				if mode == "cold" {
					clear(cache.entries)
					cache.order = cache.order[:0]
				}
				if _, err := f.Seek(0, io.SeekStart); err != nil {
					b.Fatal(err)
				}
				if err := cache.verify(b.Context(), f, id, int64(len(data))); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
