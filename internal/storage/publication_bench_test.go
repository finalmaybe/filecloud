package storage

import (
	"fmt"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mingming-cn/filecloud/internal/testutil/pgtest"
)

// Measure the serialized metadata portion of Publication, not object verification or network upload.
func BenchmarkMetadataPublication(b *testing.B) {
	ctx, dir := b.Context(), b.TempDir()
	if err := InitWithBackend(ctx, dir, pgtest.Backend(b)); err != nil {
		b.Fatal(err)
	}
	s, err := OpenForServe(ctx, dir)
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	if err := s.CreateUser(ctx, User{ID: "owner", Username: "bench", PasswordHash: "unused"}, now); err != nil {
		b.Fatal(err)
	}
	const streams = 8
	libs := make([]Library, streams)
	for i := range libs {
		id := strconv.Itoa(i)
		libs[i], _, err = s.CreateLibrary(ctx, Library{ID: id, OwnerUserID: "owner", Name: id}, now)
		if err != nil {
			b.Fatal(err)
		}
	}
	var next atomic.Int64
	durations := make([]time.Duration, b.N)
	var wg sync.WaitGroup
	b.ResetTimer()
	for _, lib := range libs {
		wg.Go(func() {
			for {
				i := next.Add(1) - 1
				if i >= int64(len(durations)) {
					return
				}
				start := time.Now()
				published, err := s.UpdateLibraryHead(ctx, "owner", lib.ID, lib.HeadCommitID, lib.HeadVersion, fmt.Sprintf("%064x", i+1), nil, now)
				if err != nil {
					b.Error(err)
					return
				}
				durations[i] = time.Since(start)
				lib = published
			}
		})
	}
	wg.Wait()
	b.StopTimer()
	slices.Sort(durations)
	b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "publications/s")
	b.ReportMetric(float64(durations[(95*b.N-1)/100])/float64(time.Millisecond), "ms/p95")
}
