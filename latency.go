package main

import (
	"context"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

type latencySample struct {
	probe uint64
	ms    *int64
}

// SendRequest has no per-request cancellation. Keep the gate locked even
// after a timeout until the peer replies or the terminal closes its client.
type sshLatencyProbe struct {
	mu   sync.Mutex
	last time.Time
}

func (p *sshLatencyProbe) start(ctx context.Context, c *ssh.Client, id uint64, samples chan<- latencySample) {
	if ctx.Err() != nil || !p.mu.TryLock() {
		return
	}
	if time.Since(p.last) < 4*time.Second {
		p.mu.Unlock()
		return
	}
	p.last = time.Now()
	go func() {
		defer p.mu.Unlock()
		send := func(ms *int64) {
			if ctx.Err() == nil {
				select {
				case samples <- latencySample{probe: id, ms: ms}:
				default:
				}
			}
		}
		const timeout = 2 * time.Second
		timedOut := make(chan struct{})
		start := time.Now()
		timer := time.AfterFunc(timeout, func() {
			send(nil)
			close(timedOut)
		})
		// A rejection is also a complete round trip on this SSH connection.
		_, _, err := c.SendRequest("keepalive@openssh.com", true, nil)
		elapsed := time.Since(start)
		if !timer.Stop() {
			// Stop does not wait for the callback. Finish publishing the
			// timeout before letting another probe publish a newer result.
			<-timedOut
			return
		}
		if err != nil || elapsed >= timeout {
			send(nil)
			return
		}
		send(new(elapsed.Milliseconds()))
	}()
}
