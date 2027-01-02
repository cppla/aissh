package main

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

const (
	inspectionConcurrency = 5
	inspectionTimeout     = 5 * time.Second
	inspectionCacheTTL    = 15 * time.Second
	inspectionCacheLimit  = 256
)

// One pool per App. The caller authorizes each read and includes the host
// revision in the key. Neither a request context nor its deadline owns a load.
type inspectionPool struct {
	mu      sync.Mutex
	slots   chan struct{}
	running map[string]*inspectionCall
	cache   map[string]inspectionSample
}

type inspectionSample struct {
	info *HostInfo
	at   time.Time
}

type inspectionCall struct {
	cancel  context.CancelFunc
	waiters int
	done    chan struct{}
	sample  inspectionSample
	err     error
}

// Only a previously completed sample is a cache hit. Concurrent waiters
// share the collection timestamp, but each owns its returned data.
func (p *inspectionPool) get(ctx context.Context, key string, load func(context.Context) (*HostInfo, error)) (info *HostInfo, at int64, cached bool, err error) {
	p.mu.Lock()
	if err := ctx.Err(); err != nil {
		p.mu.Unlock()
		return nil, 0, false, err
	}
	if sample, ok := p.cache[key]; ok {
		if time.Since(sample.at) < inspectionCacheTTL {
			p.mu.Unlock()
			return copyInspectionInfo(sample.info), sample.at.UnixMilli(), true, nil
		}
		delete(p.cache, key)
	}
	call := p.running[key]
	if call == nil {
		if p.slots == nil {
			p.slots = make(chan struct{}, inspectionConcurrency)
			p.running = make(map[string]*inspectionCall)
			p.cache = make(map[string]inspectionSample)
		}
		shared, cancel := context.WithCancel(context.Background())
		call = &inspectionCall{cancel: cancel, done: make(chan struct{})}
		p.running[key] = call
		go p.collect(shared, key, call, load)
	}
	call.waiters++
	p.mu.Unlock()

	select {
	case <-ctx.Done():
		p.mu.Lock()
		call.waiters--
		if call.waiters == 0 && p.running[key] == call {
			delete(p.running, key)
			call.cancel()
		}
		p.mu.Unlock()
		return nil, 0, false, ctx.Err()
	case <-call.done:
		if err := ctx.Err(); err != nil {
			return nil, 0, false, err
		}
		if call.err != nil {
			return nil, 0, false, call.err
		}
		return copyInspectionInfo(call.sample.info), call.sample.at.UnixMilli(), false, nil
	}
}

func (p *inspectionPool) collect(ctx context.Context, key string, call *inspectionCall, load func(context.Context) (*HostInfo, error)) {
	defer call.cancel()
	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	case <-ctx.Done():
		return
	}
	if ctx.Err() != nil {
		return
	}

	// Queueing consumes only the callers' budgets. Release waiters on timeout
	// but keep the slot until the actual collector has stopped.
	ctx, cancel := context.WithTimeout(ctx, inspectionTimeout)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { p.finish(key, call, nil, ctx.Err()) })
	defer stop()
	info, err := load(ctx)
	if deadline, _ := ctx.Deadline(); !time.Now().Before(deadline) {
		err = context.DeadlineExceeded
	}
	if info == nil && err == nil {
		err = errors.New("empty inspection result")
	}
	p.finish(key, call, info, err)
}

func (p *inspectionPool) finish(key string, call *inspectionCall, info *HostInfo, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// A canceled or timed-out load may return after a retry for the same key.
	if p.running[key] != call {
		return
	}
	delete(p.running, key)
	if err == nil {
		if len(p.cache) >= inspectionCacheLimit {
			var oldest string
			var at time.Time
			for id, sample := range p.cache {
				if at.IsZero() || sample.at.Before(at) {
					oldest, at = id, sample.at
				}
			}
			delete(p.cache, oldest)
		}
		call.sample = inspectionSample{info: copyInspectionInfo(info), at: time.Now()}
		p.cache[key] = call.sample
	}
	call.err = err
	close(call.done)
}

func copyInspectionInfo(src *HostInfo) *HostInfo {
	dst := *src
	dst.Disks = slices.Clone(src.Disks)
	dst.Load = slices.Clone(src.Load)
	if src.UptimeSeconds != nil {
		dst.UptimeSeconds = new(*src.UptimeSeconds)
	}
	if src.CPUPercent != nil {
		dst.CPUPercent = new(*src.CPUPercent)
	}
	if src.MemoryAvailable != nil {
		dst.MemoryAvailable = new(*src.MemoryAvailable)
	}
	if src.LatencyMS != nil {
		dst.LatencyMS = new(*src.LatencyMS)
	}
	return &dst
}
