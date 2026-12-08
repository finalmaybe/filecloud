package library

import (
	"context"
	"errors"
	"math/big"
	"testing"
	"testing/synctest"
)

func TestDirectoryTotalsCoalesceWithoutBlockingLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cache directoryTotalsCache
		key := directoryKey{"owner", "library", "shared"}
		finish := make(chan struct{})
		runs := 0
		walk := func() (entryTotals, error) {
			runs++
			<-finish
			return entryTotals{big.NewInt(0), big.NewInt(1)}, nil
		}
		read := func() {
			total, err := cache.measure(t.Context(), key, walk)
			if err != nil || total.bytes.Sign() != 0 {
				t.Errorf("empty directory: %+v, %v", total, err)
			}
		}
		go read()
		synctest.Wait()
		go read()
		synctest.Wait()
		if _, ok := cache.lookup(key); ok {
			t.Fatal("unfinished walk visible to list")
		}
		close(finish)
		synctest.Wait()
		read()
		if runs != 1 {
			t.Fatalf("two overlapping requests and one repeat ran %d walks", runs)
		}
		t.Log("two overlapping reads + one repeat: 1 subtree walk; cold lookup returned while traversal was blocked")
	})
}

func TestDirectoryTotalsRetryAfterCanceledLeader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cache directoryTotalsCache
		key := directoryKey{"owner", "library", "shared"}
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			_, err := cache.measure(ctx, key, func() (entryTotals, error) {
				<-ctx.Done()
				return entryTotals{}, ctx.Err()
			})
			if !errors.Is(err, context.Canceled) {
				t.Errorf("leader: %v", err)
			}
		}()
		synctest.Wait()
		go func() {
			got, err := cache.measure(t.Context(), key, func() (entryTotals, error) {
				return entryTotals{big.NewInt(12), big.NewInt(2)}, nil
			})
			if err != nil || got.bytes.String() != "12" {
				t.Errorf("surviving reader: %+v, %v", got, err)
			}
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		if _, ok := cache.lookup(key); !ok {
			t.Fatal("surviving reader did not publish result")
		}
	})
}
