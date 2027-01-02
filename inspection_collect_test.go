package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

const collectorWireSample = `AISSH_INSPECT_V1
os	Ubuntu 24.04 LTS
arch	x86_64
uptime	86400.25
cores	4
cpu	100	0	50	800	45	2	3	0
memory	8388608	4194304
load	0.12	0.30	0.45
disk	/	104857600	26214400
disk	/data	209715200	52428800
cpu	110	0	60	860	45	2	3	0
end
`

func TestInspectionCollectorMetrics(t *testing.T) {
	info, err := parseInspection(collectorWireSample)
	must(t, err)
	wantDisks := []DiskInfo{
		{Mount: "/", Total: 100 << 30, Used: 25 << 30},
		{Mount: "/data", Total: 200 << 30, Used: 50 << 30},
	}
	if info.OS != "Ubuntu 24.04 LTS" || info.Arch != "x86_64" || info.UptimeSeconds == nil || *info.UptimeSeconds != 86400 ||
		info.CPUCores != 4 || info.CPUPercent == nil || *info.CPUPercent != 25 || info.MemoryTotal != 8<<30 ||
		info.MemoryAvailable == nil || *info.MemoryAvailable != 4<<30 || !slices.Equal(info.Load, []float64{0.12, 0.30, 0.45}) ||
		info.LatencyMS != nil || info.DisksTruncated || !slices.Equal(info.Disks, wantDisks) {
		t.Fatal("incorrect units or measurement")
	}
	for _, tc := range []struct {
		sample  string
		percent float64
	}{
		{"100\t0\t50\t800\t45\t2\t3\t0", -1},
		{"100\t0\t50\t800\t50\t2\t3\t0", 0},
		{"105\t0\t50\t800\t45\t2\t3\t0", 100},
		{"101\t0\t50\t801\t46\t2\t3\t0", 33.3},
	} {
		data := strings.NewReplacer("110\t0\t60\t860\t45\t2\t3\t0", tc.sample, "4194304", "-", "86400.25", "0.01").Replace(collectorWireSample)
		info, err := parseInspection(data)
		must(t, err)
		if info.MemoryAvailable != nil || info.UptimeSeconds == nil || *info.UptimeSeconds != 0 ||
			(tc.percent < 0) != (info.CPUPercent == nil) || tc.percent >= 0 && *info.CPUPercent != tc.percent {
			t.Fatalf("wrong missing value or CPU percentage for %s", tc.sample)
		}
	}
}

func TestInspectionCollectorRejectsInvalidOutput(t *testing.T) {
	for _, tc := range [][2]string{
		{"AISSH_INSPECT_V1", "login banner\nAISSH_INSPECT_V1"},
		{"end\n", ""}, {"end\n", "end\nextra\n"}, {"end\n", "truncated\nend\n"},
		{"os\tUbuntu", "os\tbad\x1b[2J"}, {"Ubuntu", "token=private"}, {"Ubuntu", "\xff"},
		{"x86_64", "x86_64\tdebug"}, {"86400.25", "-1"}, {"cores\t4", "cores\t0"},
		{"cpu\t110", "cpu\tbad"}, {"cpu\t110", "cpu\t10"}, {"memory\t8388608", "memory\t9007199254740992"},
		{"4194304", "9999999"}, {"0.30", "NaN"}, {"0.45", "+Inf"}, {"0.12", "1e6"},
		{"/data", "/"}, {"/data", "relative"}, {"/data", "/data/../tmp"}, {"disk\t/\t", "disk\t/usr\t"},
		{"52428800", "-1"}, {"52428800", "209715201"}, {"52428800", "18446744073709551615"},
		{"Ubuntu", strings.Repeat("x", inspectionOutputLimit)},
	} {
		raw := strings.Replace(collectorWireSample, tc[0], tc[1], 1)
		if info, err := parseInspection(raw); info != nil || !errors.Is(err, errInspectionData) {
			t.Errorf("accepted malformed %q or returned remote output", tc[0])
		}
	}
}

// Execute only against a synthetic filesystem. Neither uname, df nor the
// kernel counters come from the test computer.
func TestInspectionCollectorLinuxScript(t *testing.T) {
	dir := t.TempDir()
	save := func(name, data string) {
		t.Helper()
		must(t, os.WriteFile(filepath.Join(dir, name), []byte(data), 0600))
	}
	save("release", "PRETTY_NAME=\"Ubuntu 24.04 LTS\"\nexit 99\n")
	save("uptime", "86400.25 110000.09\n")
	const firstStat = "cpu  100 0 50 800 45 2 3 0 80 10\ncpu0 1\ncpu1 2\ncpu2 3\ncpu3 4\n"
	save("memory", "MemTotal: 8388608 kB\nMemFree: 20 kB\nMemAvailable: 4194304 kB\n")
	save("load", "0.12 0.30 0.45 1/20 5\n")
	const local = `/dev/vda1 104857600 26214400 78643200 25% /
/dev/vda2 100 90 10 90% /boot/efi
/dev/loop0 100 90 10 90% /media/loop
/dev/zram0 100 10 90 10% /zram
tmpfs 100 10 90 10% /run
/dev/vda1 100 10 90 10% /same-device
server:/data 100 10 90 10% /network
//files/share 100 10 90 10% /shared
overlay 100 10 90 10% /container
/dev/mapper/data    209715200 52428800 157286400 25% /data
`
	save("disks", local)
	// The two CPU reads observe different counters, including changes to
	// guest counters that must not be counted twice.
	const fake = `
uname() { case "$1" in -s) echo Linux;; -m) echo x86_64;; -sr) echo Linux 6.1;; esac; }
df() { case "$*" in "-kP /") echo '/dev/vda1 104857600 26214400 78643200 25% /';; "-klP") [ ! -f minimal ] || return 1; cat disks;; "-kP") cat disks;; *) exit 99;; esac; }
sleep() { echo 'cpu  110 0 60 860 45 2 3 0 99 20' > stat; }
`
	script := strings.NewReplacer("/etc/os-release", "release", "/proc/uptime", "uptime", "/proc/stat", "stat", "/proc/meminfo", "memory", "/proc/loadavg", "load", "/proc/mounts", "mounts").Replace(inspectionScript)
	run := func() string {
		t.Helper()
		save("stat", firstStat)
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", fake+script)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
		raw, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("synthetic script failed: %v, %s", err, raw)
		}
		return string(raw)
	}
	if got := run(); got != collectorWireSample {
		t.Fatalf("unexpected synthetic sample: %q", got)
	}
	extra := "/dev/vdb1 100 0 100 0% /Data  Archive\n"
	for i := range 7 {
		extra += fmt.Sprintf("/dev/vdc%d 500 250 250 50%% /data%d\n", i+1, i)
	}
	save("disks", local+extra)
	save("release", "NAME=Linux\n")
	info, err := parseInspection(run())
	must(t, err)
	if info.OS != "Linux 6.1" || !info.DisksTruncated || len(info.Disks) != 8 || info.Disks[2].Mount != "/Data  Archive" {
		t.Fatal("missing fallback, mount label or disk truncation")
	}
	// Some minimal Linux systems lack df -l. A plain df must not be used
	// when the mount table also contains remote filesystems.
	save("minimal", "")
	save("disks", "/dev/vda3 500 20 480 4% /backup\n")
	save("mounts", "/dev/vda1 / ext4 rw 0 0\n/dev/vda3 /backup xfs rw 0 0\n")
	info, err = parseInspection(run())
	must(t, err)
	if len(info.Disks) != 2 || info.Disks[1].Mount != "/backup" || info.DisksTruncated {
		t.Fatal("lost local disk without df -l")
	}
	save("mounts", "test:/export /net nfs4 rw 0 0\n")
	info, err = parseInspection(run())
	must(t, err)
	if len(info.Disks) != 1 {
		t.Fatal("enumerated network mounts without df -l")
	}
	// Unsupported systems must fail before emitting a sample.
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", strings.Replace(fake, "echo Linux;", "echo OtherOS;", 1)+script)
	cmd.Dir, cmd.Env = dir, []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	if out, err := cmd.CombinedOutput(); err == nil || len(out) != 0 {
		t.Fatal("non-Linux system returned a host overview")
	}
}

func TestCollectHostInfoSSH(t *testing.T) {
	for _, mode := range []string{"accepted", "rejected", "no-reply", "bad-output", "oversize", "exit-status"} {
		t.Run(mode, func(t *testing.T) {
			var requests, commands atomic.Int32
			h, logins := sshFixtureWithRequests(t, func(ssh.Channel, string) { t.Error("unexpected PTY") }, func(ch ssh.Channel, command string) {
				commands.Add(1)
				if command != inspectionScript {
					t.Error("expected exactly the fixed inspection script")
				}
				_, _ = io.WriteString(ch.Stderr(), "private diagnostic")
				output := collectorWireSample
				var code uint32
				switch mode {
				case "bad-output":
					output = "private response"
				case "oversize":
					output = strings.Repeat("x", inspectionOutputLimit+1)
				case "exit-status":
					code = 2
				}
				_, _ = io.WriteString(ch, output)
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{code}))
			}, nil, func(in <-chan *ssh.Request) {
				for r := range in {
					requests.Add(1)
					if r.Type != "keepalive@openssh.com" || !r.WantReply || len(r.Payload) != 0 {
						t.Error("unexpected SSH request")
					}
					if mode != "no-reply" {
						time.Sleep(12 * time.Millisecond)
						_ = r.Reply(mode == "accepted", nil)
					}
				}
			})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			c, _, err := connectSSH(ctx, h, false)
			must(t, err)
			defer c.Close()
			info, err := collectHostInfo(ctx, c)
			if logins.Load() != 1 || commands.Load() != 1 {
				t.Fatal("expected exactly one SSH login and command")
			}
			switch mode {
			case "bad-output", "oversize", "exit-status":
				if err != errInspectionData || info != nil {
					t.Fatal("unexpected result or remote diagnostic exposed")
				}
			default:
				must(t, err)
				if requests.Load() != 1 || info.CPUPercent == nil || *info.CPUPercent != 25 ||
					(info.LatencyMS == nil) != (mode == "no-reply") || info.LatencyMS != nil && *info.LatencyMS < 12 {
					t.Fatal("unexpected SSH heartbeat or host metrics")
				}
			}
		})
	}
}

func TestCollectHostInfoCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	release := make(chan struct{})
	defer close(release)
	h, _ := sshFixtureWithExecReply(t, nil, nil, func(r *ssh.Request, _ string) {
		cancel()
		<-release
	})
	c, _, err := connectSSH(t.Context(), h, false)
	must(t, err)
	defer c.Close()
	done := make(chan error, 1)
	go func() { _, err := collectHostInfo(ctx, c); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("lost cancellation during SSH exec confirmation")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SSH exec confirmation outlived cancellation")
	}
}

func TestCollectHostInfoDeadline(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	h, _ := sshFixtureWithHandlers(t, nil, func(ch ssh.Channel, _ string) {
		_, _ = io.WriteString(ch, "AISSH_INSPECT_V1\n")
		<-release
	})
	c, _, err := connectSSH(t.Context(), h, false)
	must(t, err)
	defer c.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	unblock := time.AfterFunc(2*time.Second, func() { c.Close() })
	info, err := collectHostInfo(ctx, c)
	if info != nil || !errors.Is(err, context.DeadlineExceeded) || !unblock.Stop() {
		t.Fatal("stalled output outlived inspection deadline")
	}
}
