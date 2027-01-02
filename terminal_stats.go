package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// This non-PTY channel belongs to the existing, authenticated terminal.
// Only a newline is ever written to it. The shell blocks on read between
// samples, with no polling loop or process per refresh on the remote host.
const terminalStatsCommand = `exec /bin/sh -c '
[ -r /proc/stat ] || [ -r /proc/meminfo ] || exit 1
while IFS= read -r request; do
    cpu= total=- available=-
    if [ -r /proc/stat ]; then IFS= read -r cpu < /proc/stat || cpu=; fi
    if [ -r /proc/meminfo ]; then
        while read -r key value unit; do
            [ "$unit" = kB ] || continue
            case "$key" in
                MemTotal:) total=$value ;;
                MemAvailable:) available=$value ;;
            esac
            if [ "$total" != - ] && [ "$available" != - ]; then break; fi
        done < /proc/meminfo
    fi
    printf "aissh-stats %s %s %s\n" "$total" "$available" "$cpu"
done'`

type cpuTicks struct{ busy, idle uint64 }

type terminalStats struct {
	probe                  uint64
	cpu                    *int
	totalKiB, availableKiB uint64
}

// The first eight /proc/stat fields already account for guest time.
// Keep I/O wait with idle, and never turn a counter reset into high usage.
func (t cpuTicks) percentSince(prev cpuTicks) *int {
	if t.busy < prev.busy || t.idle < prev.idle {
		return nil
	}
	busy, idle := t.busy-prev.busy, t.idle-prev.idle
	if busy+idle == 0 {
		return nil
	}
	return new(int(math.Round(100 * float64(busy) / float64(busy+idle))))
}

func parseTerminalStats(line string) (terminalStats, *cpuTicks, error) {
	fields := strings.Fields(line)
	if len(fields) < 3 || fields[0] != "aissh-stats" {
		return terminalStats{}, nil, errors.New("unexpected SSH statistics")
	}
	var out terminalStats
	// Limit KiB counts to integers that JSON consumers can represent exactly.
	total, err := strconv.ParseUint(fields[1], 10, 53)
	available, availErr := strconv.ParseUint(fields[2], 10, 53)
	if err == nil && availErr == nil && total > 0 && available <= total {
		out.totalKiB, out.availableKiB = total, available
	}
	ticks := parseCPUTicks(fields[3:])
	if out.totalKiB == 0 && ticks == nil {
		return out, nil, errors.New("no SSH statistics")
	}
	return out, ticks, nil
}

func parseCPUTicks(fields []string) *cpuTicks {
	if len(fields) < 9 || fields[0] != "cpu" {
		return nil
	}
	var ticks cpuTicks
	for i, field := range fields[1:9] {
		n, err := strconv.ParseUint(field, 10, 60) // room to add all eight counters
		if err != nil {
			return nil
		}
		if i == 3 || i == 4 {
			ticks.idle += n
		} else {
			ticks.busy += n
		}
	}
	return &ticks
}

type statsReader struct {
	session *ssh.Session
	in      io.Writer
	out     *bufio.Reader
	prev    *cpuTicks
}

func (r *statsReader) close() {
	if r.session != nil {
		r.session.Close()
		*r = statsReader{}
	}
}

func (r *statsReader) snapshot() (terminalStats, *cpuTicks, error) {
	if _, err := io.WriteString(r.in, "\n"); err != nil {
		return terminalStats{}, nil, err
	}
	line, err := r.out.ReadSlice('\n')
	if err != nil {
		return terminalStats{}, nil, err
	}
	return parseTerminalStats(string(line))
}

func (r *statsReader) sample(ctx context.Context, c *ssh.Client) (terminalStats, error) {
	s := r.session
	if s == nil {
		var err error
		s, err = c.NewSession()
		if err != nil {
			return terminalStats{}, err
		}
	}
	// A slow or restricted host must not close the user's interactive PTY.
	stop := context.AfterFunc(ctx, func() { s.Close() })
	defer stop()
	if ctx.Err() != nil {
		s.Close()
		return terminalStats{}, ctx.Err()
	}
	if r.session == nil {
		r.session = s
		in, err := s.StdinPipe()
		if err != nil {
			return terminalStats{}, err
		}
		out, err := s.StdoutPipe()
		if err != nil {
			return terminalStats{}, err
		}
		r.in, r.out = in, bufio.NewReaderSize(out, 1024)
		if err := s.Start(terminalStatsCommand); err != nil {
			return terminalStats{}, err
		}
	}
	sample, ticks, err := r.snapshot()
	if err == nil && ticks != nil && r.prev == nil {
		// Establish a short initial interval instead of showing the average
		// since boot or waiting a full refresh interval for the first value.
		r.prev = ticks
		select {
		case <-ctx.Done():
			return terminalStats{}, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
		sample, ticks, err = r.snapshot()
	}
	if ticks != nil && r.prev != nil {
		sample.cpu = ticks.percentSince(*r.prev)
	}
	r.prev = ticks
	return sample, err
}

type statsRequest struct {
	probe uint64
	at    time.Time
}

// One worker per terminal bounds even a channel-open request that the SSH
// peer never answers. Only the main terminal loop writes WebSocket frames.
func watchTerminalStats(ctx context.Context, c *ssh.Client, requests <-chan statsRequest, results chan<- terminalStats) {
	send := func(v terminalStats) {
		select {
		case results <- v:
		case <-ctx.Done():
		}
	}
	var reader statsReader
	defer reader.close()
	var idle <-chan time.Time
	var last, retry time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-idle:
			reader.close()
			idle = nil
		case req := <-requests:
			if req.at.Sub(last) < 4*time.Second || time.Since(req.at) >= 3*time.Second || ctx.Err() != nil {
				continue
			}
			if req.at.Sub(last) > 8*time.Second {
				reader.prev = nil
			}
			last = req.at
			unavailable := terminalStats{probe: req.probe}
			if last.Before(retry) {
				send(unavailable)
				continue
			}

			// NewSession and channel reads may wait for a peer even after
			// Close. Publish one timeout independently, never start a second
			// worker or close the user's transport to unblock this one.
			readCtx, stop := context.WithDeadline(ctx, req.at.Add(3*time.Second))
			onTimeout := context.AfterFunc(readCtx, func() { send(unavailable) })
			v, err := reader.sample(readCtx, c)
			completed := onTimeout()
			stop()
			if err != nil || !completed {
				reader.close()
				retry = last.Add(time.Minute)
				if completed {
					send(unavailable)
				}
				continue
			}
			idle = time.After(12 * time.Second)
			v.probe = req.probe
			send(v)
		}
	}
}
