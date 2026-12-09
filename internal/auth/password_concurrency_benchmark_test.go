//go:build darwin || linux

package auth

import (
	"fmt"
	"runtime"
	"runtime/metrics"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/alexedwards/argon2id"
)

func BenchmarkArgon2idConcurrency(b *testing.B) {
	const password = "hangpt-parallel-benchmark-fixture"
	hash, err := HashPassword(password)
	if err != nil {
		b.Fatal(err)
	}
	for _, workers := range []int{1, 2, 4, 5} {
		b.Run(fmt.Sprintf("workers-%d", workers), func(b *testing.B) {
			latencies := make([]time.Duration, b.N)
			var active, peak atomic.Int32
			var failed atomic.Bool
			start := make(chan struct{})
			var wg sync.WaitGroup
			for worker := range workers {
				wg.Go(func() {
					<-start
					for i := worker; i < b.N; i += workers {
						current := active.Add(1)
						for previous := peak.Load(); current > previous && !peak.CompareAndSwap(previous, current); previous = peak.Load() {
						}
						began := time.Now()
						match, err := argon2id.ComparePasswordAndHash(password, hash)
						latencies[i] = time.Since(began)
						active.Add(-1)
						if err != nil || !match {
							failed.Store(true)
						}
					}
				})
			}

			runtime.GC()
			samples := []metrics.Sample{
				{Name: "/memory/classes/heap/objects:bytes"},
				{Name: "/gc/cycles/total:gc-cycles"},
			}
			metrics.Read(samples)
			startHeap, startGC := samples[0].Value.Uint64(), samples[1].Value.Uint64()
			stopSampling := make(chan struct{})
			heapPeak := make(chan uint64, 1)
			go func() {
				sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
				peak := startHeap
				ticker := time.NewTicker(2 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-ticker.C:
						metrics.Read(sample)
						peak = max(peak, sample[0].Value.Uint64())
					case <-stopSampling:
						heapPeak <- peak
						return
					}
				}
			}()

			b.ReportAllocs()
			startCPU := processCPUTime(b)
			b.ResetTimer()
			close(start)
			wg.Wait()
			b.StopTimer()
			cpu := processCPUTime(b) - startCPU
			close(stopSampling)
			observedPeak := <-heapPeak
			metrics.Read(samples)
			endHeap, endGC := samples[0].Value.Uint64(), samples[1].Value.Uint64()
			if failed.Load() {
				b.Fatal("fixture password verification failed")
			}

			slices.Sort(latencies)
			const mib = 1024 * 1024
			b.ReportMetric(float64(peak.Load()), "max-hashes")
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "hash/s")
			b.ReportMetric(float64(latencies[(b.N+1)/2-1])/float64(time.Millisecond), "p50-ms")
			b.ReportMetric(float64(latencies[(95*b.N+99)/100-1])/float64(time.Millisecond), "p95-ms")
			b.ReportMetric(float64(startHeap)/mib, "heap-start-MiB")
			b.ReportMetric(float64(max(observedPeak, endHeap))/mib, "heap-peak-MiB")
			b.ReportMetric(float64(endHeap)/mib, "heap-end-MiB")
			b.ReportMetric(float64(endGC-startGC), "gc-cycles")
			b.ReportMetric(float64(cpu)/float64(time.Millisecond)/float64(b.N), "cpu-ms/op")
			b.ReportMetric(100*float64(cpu)/float64(b.Elapsed()), "cpu-pct")
		})
	}
}

func processCPUTime(b *testing.B) time.Duration {
	b.Helper()
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		b.Fatal(err)
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}
