package main

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type poolTestResult struct {
	info   *HostInfo
	at     int64
	cached bool
	err    error
}

func poolRead(p *inspectionPool, ctx context.Context, key string, load func(context.Context) (*HostInfo, error)) <-chan poolTestResult {
	out := make(chan poolTestResult, 1)
	go func() {
		info, at, cached, err := p.get(ctx, key, load)
		out <- poolTestResult{info, at, cached, err}
	}()
	return out
}

func TestInspectionPoolSharedRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p inspectionPool
		var calls atomic.Int32
		release := make(chan struct{})
		resume := sync.OnceFunc(func() { close(release) })
		defer resume()
		snapshot := func() *HostInfo {
			return &HostInfo{
				OS: "Linux", UptimeSeconds: new(int64(9)), CPUPercent: new(12.5),
				MemoryAvailable: new(int64(4)), LatencyMS: new(int64(2)),
				Disks: []DiskInfo{{Mount: "/"}}, Load: []float64{1, 2, 3},
			}
		}
		src := snapshot()
		load := func(ctx context.Context) (*HostInfo, error) {
			calls.Add(1)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-release:
				return src, nil
			}
		}
		first, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		leader := poolRead(&p, first, "host/v1", load)
		synctest.Wait()
		a := poolRead(&p, t.Context(), "host/v1", load)
		b := poolRead(&p, t.Context(), "host/v1", load)
		synctest.Wait()
		time.Sleep(time.Second)
		if r := <-leader; r.err != context.DeadlineExceeded || r.info != nil {
			t.Fatal("first caller did not respect its own deadline")
		}
		resume()
		x, y := <-a, <-b
		if x.err != nil || y.err != nil || x.cached || y.cached || x.at != time.Now().UnixMilli() || x.at != y.at || calls.Load() != 1 {
			t.Fatal("concurrent readers did not share one fresh collection")
		}
		// Mutating the collector's storage or a caller's result must not
		// alter another caller's data or the cached snapshot.
		for _, v := range []*HostInfo{src, x.info} {
			v.OS = "changed"
			*v.UptimeSeconds, *v.CPUPercent, *v.MemoryAvailable, *v.LatencyMS = 0, 0, 0, 0
			v.Disks[0].Mount, v.Load[0] = "changed", 0
		}
		time.Sleep(15*time.Second - time.Nanosecond)
		info, at, hit, err := p.get(t.Context(), "host/v1", load)
		if err != nil || !hit || at != x.at || !reflect.DeepEqual(info, snapshot()) || !reflect.DeepEqual(y.info, snapshot()) {
			t.Fatal("cached or concurrent snapshot changed before expiry")
		}
		if v, _, _, err := p.get(first, "host/v1", load); v != nil || err != context.DeadlineExceeded {
			t.Fatal("expired caller received cached data")
		}
		time.Sleep(time.Nanosecond)
		info, at, hit, err = p.get(t.Context(), "host/v1", load)
		if err != nil || hit || at != x.at+15000 || info.OS != "changed" || calls.Load() != 2 {
			t.Fatal("cache hit extended the 15-second lifetime")
		}
		if _, _, hit, err := p.get(t.Context(), "host/v2", load); err != nil || hit || calls.Load() != 3 {
			t.Fatal("new host revision reused the old sample")
		}
	})
}

func TestInspectionPoolQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p inspectionPool
		var started atomic.Int32
		load := func(ctx context.Context) (*HostInfo, error) {
			started.Add(1)
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) != 5*time.Second {
				t.Error("queue time reduced the collection budget")
			}
			time.Sleep(4 * time.Second)
			return &HostInfo{}, ctx.Err()
		}
		var results []<-chan poolTestResult
		for i := range 10 {
			results = append(results, poolRead(&p, t.Context(), strconv.Itoa(i), load))
		}
		synctest.Wait()
		if started.Load() != 5 {
			t.Fatalf("started %d initial loads, want 5", started.Load())
		}
		ctx, cancel := context.WithCancel(t.Context())
		queued := poolRead(&p, ctx, "canceled", load)
		synctest.Wait()
		cancel()
		if r := <-queued; r.err != context.Canceled {
			t.Fatal("queued caller did not cancel")
		}
		time.Sleep(8 * time.Second)
		for _, result := range results {
			if r := <-result; r.err != nil || r.info == nil || r.cached {
				t.Fatalf("unexpected queued result: %+v", r)
			}
		}
		synctest.Wait()
		if started.Load() != 10 || len(p.running) != 0 || len(p.slots) != 0 {
			t.Fatal("canceled work started or completed work retained a slot")
		}
	})
}

func TestInspectionPoolAbandonedLoad(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p inspectionPool
		stopped, release := make(chan struct{}), make(chan struct{})
		resume := sync.OnceFunc(func() { close(release) })
		defer resume()
		load := func(ctx context.Context) (*HostInfo, error) {
			<-ctx.Done()
			close(stopped)
			<-release // Simulate slow cleanup after the last reader leaves.
			return &HostInfo{OS: "obsolete"}, nil
		}
		first, cancel := context.WithCancel(t.Context())
		last, leave := context.WithCancel(t.Context())
		defer leave()
		a := poolRead(&p, first, "host", load)
		b := poolRead(&p, last, "host", load)
		synctest.Wait()
		cancel()
		if r := <-a; r.err != context.Canceled {
			t.Fatal("first reader did not cancel")
		}
		synctest.Wait()
		select {
		case <-stopped:
			t.Fatal("one reader canceled a shared collection")
		default:
		}
		leave()
		if r := <-b; r.err != context.Canceled {
			t.Fatal("last reader did not cancel")
		}
		<-stopped
		fresh := func(context.Context) (*HostInfo, error) { return &HostInfo{OS: "new"}, nil }
		if info, _, hit, err := p.get(t.Context(), "host", fresh); err != nil || hit || info.OS != "new" {
			t.Fatal("retry joined an abandoned collection")
		}
		resume()
		synctest.Wait()
		if info, _, hit, err := p.get(t.Context(), "host", fresh); err != nil || !hit || info.OS != "new" {
			t.Fatal("late result replaced the retry")
		}
	})
}

func TestInspectionPoolTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p inspectionPool
		release := make(chan struct{})
		resume := sync.OnceFunc(func() { close(release) })
		defer resume()
		var results []<-chan poolTestResult
		for i := range 5 {
			results = append(results, poolRead(&p, t.Context(), strconv.Itoa(i), func(ctx context.Context) (*HostInfo, error) {
				<-ctx.Done()
				<-release
				return &HostInfo{}, nil
			}))
		}
		synctest.Wait()
		time.Sleep(5 * time.Second)
		synctest.Wait()
		for _, result := range results {
			select {
			case r := <-result:
				if r.err != context.DeadlineExceeded || r.info != nil || r.cached || r.at != 0 {
					t.Fatal("timeout returned a sample")
				}
			default:
				t.Fatal("waiting for a collector past its deadline")
			}
		}
		retry := poolRead(&p, t.Context(), "0", func(context.Context) (*HostInfo, error) {
			return &HostInfo{OS: "retry"}, nil
		})
		synctest.Wait()
		if len(retry) != 0 {
			t.Fatal("more than five collectors active during timeout cleanup")
		}
		resume()
		r := <-retry
		synctest.Wait()
		if r.err != nil || r.cached || r.info.OS != "retry" || len(p.cache) != 1 || len(p.running) != 0 || len(p.slots) != 0 {
			t.Fatal("late completions interfered with a queued retry")
		}
	})
}

func TestInspectionPoolCacheBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p inspectionPool
		failure := errors.New("unavailable")
		for _, err := range []error{failure, nil} {
			info, at, hit, got := p.get(t.Context(), "0", func(context.Context) (*HostInfo, error) {
				if err != nil {
					return &HostInfo{}, err
				}
				return nil, nil
			})
			if info != nil || at != 0 || hit || got == nil || err != nil && got != err || len(p.cache) != 0 {
				t.Fatal("incomplete sample was returned or cached")
			}
		}
		load := func(context.Context) (*HostInfo, error) { return &HostInfo{}, nil }
		for i := 0; i <= inspectionCacheLimit; i++ {
			time.Sleep(time.Millisecond)
			if _, _, hit, err := p.get(t.Context(), strconv.Itoa(i), load); err != nil || hit {
				t.Fatal("unexpected cache fill failure")
			}
		}
		if len(p.cache) != inspectionCacheLimit || p.cache["0"].info != nil || p.cache["1"].info == nil {
			t.Fatal("cache did not evict the oldest sample")
		}
	})
}
