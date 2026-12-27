package main

import (
	"bytes"
	"sync"
	"unicode/utf8"
)

const (
	outputHalf   = 512 << 10
	outputWindow = outputHalf + 4096
	outputGap    = "\n[中间输出已省略，保留开头和结尾各 512 KiB]\n"
)

// Keep the prefix unchanged and rotate only the suffix. Each end keeps a little
// context so redact can recognize fields crossing the visible cuts.
type limitedOutput struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	start   int
	written int64
}

func (o *limitedOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := len(p)
	o.written += int64(n)
	const capacity = 2 * outputWindow
	keep := min(n, capacity-o.buf.Len())
	o.buf.Write(p[:keep])
	p = p[keep:]
	if len(p) != 0 {
		tail := o.buf.Bytes()[outputWindow:]
		if len(p) >= len(tail) {
			p = p[len(p)-len(tail):]
			o.start = 0
		}
		k := copy(tail[o.start:], p)
		copy(tail, p[k:])
		o.start = (o.start + len(p)) % len(tail)
	}
	return n, nil
}

// Snapshot by bytes received, not buffer size: new progress still matters
// after the ring fills. Do not hold up the SSH readers during redaction.
func (o *limitedOutput) snapshot(since int64) ([]byte, int64) {
	o.mu.Lock()
	n := o.written
	if n == since {
		o.mu.Unlock()
		return nil, n
	}
	b := o.buf.Bytes()
	var head, tail string
	if n <= 2*outputWindow {
		s := string(b)
		o.mu.Unlock()
		// Both masking and UTF-8 replacement can expand short raw output.
		// Size the saved result in the same bytes used by paging cursors.
		s = savedOutput(redact(s))
		if len(s) <= 2*outputHalf {
			return []byte(s), n
		}
		head, tail = s, s
	} else {
		head = string(b[:outputWindow])
		ring := b[outputWindow:]
		tail = string(ring[o.start:]) + string(ring[:o.start])
		o.mu.Unlock()
		head, tail = savedOutput(redact(head)), savedOutput(redact(tail))
	}

	// Cut only after redaction and at UTF-8 boundaries.
	if len(head) > outputHalf {
		end := outputHalf
		for end > 0 && !utf8.RuneStart(head[end]) {
			end--
		}
		head = head[:end]
	}
	if len(tail) > outputHalf {
		start := len(tail) - outputHalf
		for start < len(tail) && !utf8.RuneStart(tail[start]) {
			start++
		}
		tail = tail[start:]
	}
	return []byte(head + outputGap + tail), n
}
