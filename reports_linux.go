package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// A shell must not be able to read the Web worker's or another workspace's
// /proc/<pid> files. Expose fixed read-only reports via private FIFOs.
// Neither argv nor environment comes from the reader. Only comm (executable
// name) is shown, never shell arguments or the contents of /proc/*/environ.
type shellReport struct {
	name string
	argv []string
}

func (s *localSpace) reports() []shellReport {
	user := strconv.Itoa(s.uid())
	ps := func(name, format string) shellReport {
		return shellReport{name, []string{"/usr/bin/ps", "-u", user, "-o", format}}
	}
	df := func(name, flags string) shellReport {
		return shellReport{name, []string{"/usr/bin/df", "-P", flags, "/", "/config", "/run", "/tmp"}}
	}
	views := []shellReport{
		ps("ps", "pid,tty,time,comm"),
		ps("aux", "user,pid,pcpu,pmem,vsz,rss,tty,stat,start,time,comm"),
		ps("full", "user:8=UID,pid,ppid,c,stime,tty,time,comm"),
		ps("summary", "pid,user,comm"),
		{"top", []string{"/usr/bin/top", "-b", "-n", "2", "-d", "0.15", "-w", "160", "-u", user}},
		{"lscpu", []string{"/usr/bin/lscpu"}},
		df("df", "-k"), df("human", "-h"), df("types", "-hT"), df("inodes", "-i"),
	}
	// Never grant netlink, bind or listen to get interface information.
	// Offline workspaces have no network report endpoints at all.
	if s.Spec.Network {
		views = append(views,
			shellReport{"host-ip", []string{"/usr/bin/hostname", "-I"}},
			shellReport{"ifconfig", []string{"/usr/sbin/ifconfig"}},
			shellReport{"interfaces", []string{"/usr/sbin/ifconfig", "-a"}},
			shellReport{"addresses", []string{"/usr/bin/ip", "address", "show"}},
			shellReport{"ipv4", []string{"/usr/bin/ip", "-4", "address", "show"}},
			shellReport{"ipv6", []string{"/usr/bin/ip", "-6", "address", "show"}},
			shellReport{"brief", []string{"/usr/bin/ip", "-br", "address", "show"}},
			shellReport{"links", []string{"/usr/bin/ip", "link", "show"}},
			shellReport{"routes", []string{"/usr/bin/ip", "route", "show"}},
		)
	}
	return views
}

func (s *localSpace) prepareReports(views []shellReport) error {
	dir := s.channel() + "/reports"
	if err := ownDir(dir, 0, s.uid(), 0550); err != nil {
		return err
	}
	for _, view := range views {
		path := dir + "/" + view.name
		if err := unix.Mkfifo(path, 0600); err != nil {
			return err
		}
		if err := os.Chown(path, 0, s.uid()); err != nil {
			return err
		}
		if err := os.Chmod(path, 0440); err != nil {
			return err
		}
	}
	return nil
}

func (rt *shellRuntime) reports(ctx context.Context, dir string, views []shellReport) {
	const interval = 150 * time.Millisecond
	tick := time.NewTimer(interval)
	defer tick.Stop()
	for {
		select {
		case <-rt.done:
			return
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		tick.Reset(interval)
		rt.mu.Lock()
		active := len(rt.sessions) > 0
		rt.mu.Unlock()
		if !active {
			continue
		}
		for _, v := range views {
			if ctx.Err() != nil {
				return
			}
			// O_NONBLOCK returns ENXIO until a user opens this exact report.
			// The directory and all pipes are owned by root and not writable.
			f, err := os.OpenFile(dir+"/"+v.name, os.O_WRONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
			if err != nil {
				continue
			}
			writeReport(ctx, f, v)
			f.Close()
			// Give a completed reader time to close before polling again,
			// even if obtaining the sample took longer than one interval.
			tick.Reset(interval)
		}
	}
}

func writeReport(parent context.Context, f *os.File, view shellReport) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, view.argv[0], view.argv[1:]...)
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65534, Gid: 65534}}
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "TERM=dumb", "HOME=/nonexistent", "TZ=" + env("TZ", "UTC")}
	data, err := cmd.Output()
	if err != nil {
		return
	}
	if view.name == "top" {
		// Use the delta between samples, not CPU time since boot.
		if i := bytes.LastIndex(data, []byte("\ntop - ")); i >= 0 {
			data = data[i+1:]
		}
	}
	// A reader that stops consuming a pipe must not block another report
	// or delay expiration of its workspace.
	_ = f.SetWriteDeadline(time.Now().Add(300 * time.Millisecond))
	// One NUL-terminated frame per request, independent of FIFO timing.
	_, _ = f.Write(append(data, 0))
}
