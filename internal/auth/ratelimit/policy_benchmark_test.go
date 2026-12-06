package ratelimit

import (
	"fmt"
	"net/netip"
	"runtime"
	"sync"
	"testing"
	"time"
)

func BenchmarkPolicyFill(b *testing.B) {
	for _, count := range []int{1024, 8192} {
		b.Run(fmt.Sprintf("%d-pairs", count), func(b *testing.B) {
			start := time.Unix(100, 0)
			keys := loginBenchmarkKeys(count)
			b.ReportAllocs()
			for b.Loop() {
				fillLoginBenchmarkPolicy(b, keys, func() time.Time { return start })
			}
			b.ReportMetric(float64(count*2), "entries/op")
		})
	}
}

func BenchmarkPolicyCleanup(b *testing.B) {
	const workers = 16
	for _, count := range []int{1024, 8192} {
		for _, phase := range []struct {
			name    string
			elapsed time.Duration
		}{
			{"active", 0},
			{"expired", time.Minute},
		} {
			b.Run(fmt.Sprintf("%d-pairs/%s", count, phase.name), func(b *testing.B) {
				start := time.Unix(100, 0)
				keys := loginBenchmarkKeys(count)
				b.ReportAllocs()
				for b.Loop() {
					b.StopTimer()
					now := start
					policy := fillLoginBenchmarkPolicy(b, keys, func() time.Time { return now })
					now = start.Add(phase.elapsed)
					ready := make(chan struct{})
					var group sync.WaitGroup
					for range workers {
						group.Go(func() {
							<-ready
							decision, err := policy.TryTake(keys[0].ip, keys[0].username)
							if err != nil || !decision.Allowed {
								b.Errorf("benchmark request: (%+v, %v)", decision, err)
							}
						})
					}
					b.StartTimer()
					close(ready)
					group.Wait()
				}
				b.ReportMetric(workers, "requests/op")
			})
		}
	}
}

func BenchmarkPolicyRetainedHeap(b *testing.B) {
	for _, count := range []int{1024, 8192} {
		b.Run(fmt.Sprintf("%d-pairs", count), func(b *testing.B) {
			keys := loginBenchmarkKeys(count)
			var fullBytes, afterExpiryBytes float64
			for b.Loop() {
				now := time.Unix(100, 0)
				baseline := heapAfterGC()
				policy := fillLoginBenchmarkPolicy(b, keys, func() time.Time { return now })
				fullBytes += float64(heapAfterGC() - baseline)

				now = now.Add(time.Minute)
				decision, err := policy.TryTake(keys[0].ip, keys[0].username)
				if err != nil || !decision.Allowed {
					b.Fatalf("benchmark request after expiry: (%+v, %v)", decision, err)
				}
				afterExpiryBytes += float64(heapAfterGC() - baseline)
				runtime.KeepAlive(policy)
			}
			runtime.KeepAlive(keys)
			b.ReportMetric(fullBytes/float64(b.N), "full-heap-B/op")
			b.ReportMetric(afterExpiryBytes/float64(b.N), "post-expiry-heap-B/op")
		})
	}
}

func heapAfterGC() int64 {
	runtime.GC()
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	return int64(memory.HeapAlloc)
}

type loginBenchmarkKey struct {
	ip       netip.Addr
	username string
}

func loginBenchmarkKeys(count int) []loginBenchmarkKey {
	keys := make([]loginBenchmarkKey, count)
	for i := range keys {
		keys[i] = loginBenchmarkKey{
			ip:       netip.AddrFrom4([4]byte{10, 0, byte(i >> 8), byte(i)}),
			username: fmt.Sprintf("user%d", i),
		}
	}
	return keys
}

func fillLoginBenchmarkPolicy(b *testing.B, keys []loginBenchmarkKey, clock func() time.Time) *Policy {
	b.Helper()
	tracked := trackedBucketConfig{bucketConfig{32, time.Nanosecond}, len(keys), time.Minute}
	policy, err := New(policyConfigForTest(
		tracked, tracked, bucketConfig{len(keys) + 32, time.Nanosecond},
		2,
	), clock, keepAccountKey)
	if err != nil {
		b.Fatal(err)
	}
	for _, key := range keys {
		decision, err := policy.TryTake(key.ip, key.username)
		if err != nil || !decision.Allowed {
			b.Fatalf("benchmark fixture request: (%+v, %v)", decision, err)
		}
	}
	return policy
}
