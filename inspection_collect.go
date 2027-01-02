package main

import (
	"context"
	"errors"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"
)

// This is the entire command, including the versioned output format. Do not
// interpolate a host, a mount point or a caller-provided shell argument.
const inspectionScript = `export LC_ALL=C PATH=/usr/bin:/bin:/usr/sbin:/sbin
[ "$(uname -s)" = Linux ] || exit 1
printf 'AISSH_INSPECT_V1\n'
os=$(awk '/^PRETTY_NAME=/{sub(/^PRETTY_NAME=/,""); gsub(/^["\047]|["\047]$/,""); print; exit}' /etc/os-release 2>/dev/null)
[ -n "$os" ] || os=$(uname -sr)
printf 'os\t%s\narch\t%s\n' "$os" "$(uname -m)"
awk 'NR==1 {printf "uptime\t%s\n",$1}' /proc/uptime
awk '/^cpu[0-9]+[[:space:]]/ {n++} END {printf "cores\t%d\n",n}' /proc/stat
cpu() {
  awk '$1=="cpu" {printf "cpu"; for(i=2;i<=9;i++) printf "\t%s", $i; print ""; exit}' /proc/stat
}
cpu
awk 'BEGIN {a="-"} $3=="kB" && $1=="MemTotal:" {t=$2}
     $3=="kB" && $1=="MemAvailable:" {a=$2}
     END {printf "memory\t%s\t%s\n",t,a}' /proc/meminfo
awk 'NR==1 {printf "load\t%s\t%s\t%s\n",$1,$2,$3}' /proc/loadavg
{
  df -kP /
  if ! df -klP 2>/dev/null; then
    # BusyBox may lack -l. Only walk mounts known to be local.
    awk '$1 !~ /^\/dev\// && $3 !~ /^(proc|sysfs|tmpfs|devtmpfs|devpts|ramfs|rootfs|overlay|cgroup2?|mqueue|securityfs|debugfs|tracefs|pstore|hugetlbfs|bpf|configfs|fusectl|binfmt_misc)$/ {exit 1}' /proc/mounts && df -kP
  fi
} | awk '
  $2 ~ /^[0-9]+$/ && $3 ~ /^[0-9]+$/ && $6 ~ /^\// {
    m=$0
    for(i=0;i<5;i++) sub(/^[[:space:]]*[^[:space:]]+[[:space:]]+/,"",m)
    if (m!="/" && ($1 !~ /^\/dev\// || $1 ~ /^\/dev\/(loop|ram|zram|fd|sr|nbd|rbd)[0-9]/ ||
        m ~ /^\/(boot|dev|proc|sys|run|snap)(\/|$)/ || m ~ /^\/etc\/(hosts|hostname|resolv\.conf)$/)) next
    if (m ~ /[[:cntrl:]]/ || seen[$1] || mounted[m]) next
    seen[$1]=mounted[m]=1
    if (++n>8) {print "truncated"; exit}
    printf "disk\t%s\t%s\t%s\n",m,$2,$3
  }'
sleep 0.2 2>/dev/null || sleep 1 || exit 1
cpu
printf 'end\n'`

const inspectionOutputLimit = 16 << 10

var errInspectionData = errors.New("无法读取 Linux 主机概览")

func collectHostInfo(ctx context.Context, client *ssh.Client) (*HostInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// A canceled inspection must also interrupt NewSession and Start, which
	// cannot take a context. The caller owns this dedicated connection.
	stop := context.AfterFunc(ctx, func() { client.Close() })
	defer stop()
	failed := func() (*HostInfo, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, errInspectionData
	}
	session, err := client.NewSession()
	if err != nil {
		return failed()
	}
	defer session.Close()
	stdout, err := session.StdoutPipe()
	if err != nil {
		return failed()
	}
	session.Stderr = io.Discard
	samples := make(chan latencySample, 1)
	var probe sshLatencyProbe
	probe.start(ctx, client, 1, samples)
	if ctx.Err() != nil || session.Start(inspectionScript) != nil {
		return failed()
	}
	data, err := io.ReadAll(io.LimitReader(stdout, inspectionOutputLimit+1))
	if err != nil || len(data) > inspectionOutputLimit || session.Wait() != nil {
		return failed()
	}
	info, err := parseInspection(string(data))
	if err != nil || ctx.Err() != nil {
		return failed()
	}
	select {
	case sample := <-samples:
		info.LatencyMS = sample.ms
		return info, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

var inspectionArch = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.+-]{0,63}$`)
var inspectionDecimal = regexp.MustCompile(`^[0-9]{1,16}(\.[0-9]{1,9})?$`)

func inspectionText(s string, limit int) bool {
	return s != "" && len(s) <= limit && strings.TrimSpace(s) == s &&
		strings.IndexFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) < 0 && redact(s) == s
}

// Negative values are never part of the wire format. Return -1 for bad
// counters, including values that would overflow when converted from KiB.
func inspectionCount(s string, unit int64) int64 {
	n, err := strconv.ParseUint(s, 10, 63)
	if err != nil || int64(n) > math.MaxInt64/unit {
		return -1
	}
	return int64(n) * unit
}

// The first eight Linux counters exclude guest and guest_nice, already
// included in user and nice. Idle and I/O wait do not count as CPU work.
func inspectionCPU(first, last []string) (*float64, error) {
	var total, busy float64
	for i, raw := range first {
		a, b := inspectionCount(raw, 1), inspectionCount(last[i], 1)
		if a < 0 || b < 0 || b < a {
			return nil, errInspectionData
		}
		delta := float64(b - a)
		total += delta
		if i != 3 && i != 4 {
			busy += delta
		}
	}
	if total == 0 {
		return nil, nil
	}
	return new(math.Round(busy/total*1000) / 10), nil
}

func parseInspection(raw string) (*HostInfo, error) {
	if len(raw) > inspectionOutputLimit || !utf8.ValidString(raw) ||
		!strings.HasPrefix(raw, "AISSH_INSPECT_V1\n") || !strings.HasSuffix(raw, "\nend\n") {
		return nil, errInspectionData
	}
	lines := strings.SplitN(strings.TrimSuffix(raw, "\n"), "\n", 20)
	if len(lines) < 11 || len(lines) > 19 {
		return nil, errInspectionData
	}
	fields := func(index int, key string, count int) []string {
		row := strings.SplitN(lines[index], "\t", count+2)
		if len(row) != count+1 || row[0] != key {
			return nil
		}
		return row[1:]
	}
	os, arch := fields(1, "os", 1), fields(2, "arch", 1)
	uptime, cores := fields(3, "uptime", 1), fields(4, "cores", 1)
	first, last := fields(5, "cpu", 8), fields(len(lines)-2, "cpu", 8)
	memory, load := fields(6, "memory", 2), fields(7, "load", 3)
	if os == nil || !inspectionText(os[0], 160) || arch == nil || !inspectionArch.MatchString(arch[0]) ||
		uptime == nil || !inspectionDecimal.MatchString(uptime[0]) || cores == nil ||
		first == nil || last == nil || memory == nil || load == nil {
		return nil, errInspectionData
	}
	seconds, _, _ := strings.Cut(uptime[0], ".")
	count := inspectionCount(cores[0], 1)
	total := inspectionCount(memory[0], 1024)
	if count <= 0 || count > 1<<20 || total <= 0 {
		return nil, errInspectionData
	}
	percent, err := inspectionCPU(first, last)
	if err != nil {
		return nil, err
	}
	info := &HostInfo{
		OS: os[0], Arch: arch[0], UptimeSeconds: new(inspectionCount(seconds, 1)),
		CPUCores: int(count), CPUPercent: percent, MemoryTotal: total,
	}
	if memory[1] != "-" {
		available := inspectionCount(memory[1], 1024)
		if available < 0 || available > total {
			return nil, errInspectionData
		}
		info.MemoryAvailable = &available
	}
	for _, value := range load {
		if !inspectionDecimal.MatchString(value) {
			return nil, errInspectionData
		}
		n, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return nil, errInspectionData
		}
		info.Load = append(info.Load, n)
	}
	for i := 8; i < len(lines)-2; i++ {
		if lines[i] == "truncated" && len(info.Disks) == maxInspectionDisks && i == len(lines)-3 {
			info.DisksTruncated = true
			break
		}
		row := fields(i, "disk", 3)
		if row == nil {
			return nil, errInspectionData
		}
		d := DiskInfo{Mount: row[0], Total: inspectionCount(row[1], 1024), Used: inspectionCount(row[2], 1024)}
		info.Disks = append(info.Disks, d)
	}
	if !info.validDisks() {
		return nil, errInspectionData
	}
	return info, nil
}
