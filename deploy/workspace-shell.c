// OpenSSH invokes this login shell after switching to an unprivileged workspace UID.
// No shell startup file or untrusted command runs before both filters are active.
#define _GNU_SOURCE
#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <linux/landlock.h>
#include <sched.h>
#include <seccomp.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/prctl.h>
#include <sys/resource.h>
#include <sys/socket.h>
#include <sys/stat.h>
#include <sys/syscall.h>
#include <unistd.h>

static void fail(const char *message) {
    perror(message);
    _exit(126);
}
static void check(int result, const char *message) {
    if (result < 0) fail(message);
}

static void allow(int rules, const char *path, uint64_t access) {
    struct landlock_path_beneath_attr entry = {
        .allowed_access = access,
        .parent_fd = open(path, O_PATH | O_CLOEXEC | O_NOFOLLOW),
    };
    check(entry.parent_fd, path);
    check(syscall(SYS_landlock_add_rule, rules, LANDLOCK_RULE_PATH_BENEATH, &entry, 0),
          "landlock_add_rule");
    close(entry.parent_fd);
}

static void filesystem(const char *home, const char *temp, const char *reports) {
    int abi = syscall(SYS_landlock_create_ruleset, NULL, 0, LANDLOCK_CREATE_RULESET_VERSION);
    if (abi < 1) fail("CloudShell requires Linux Landlock");
    uint64_t read = LANDLOCK_ACCESS_FS_READ_FILE | LANDLOCK_ACCESS_FS_READ_DIR;
    uint64_t tools = read | LANDLOCK_ACCESS_FS_EXECUTE;
    uint64_t work = tools | LANDLOCK_ACCESS_FS_WRITE_FILE | LANDLOCK_ACCESS_FS_REMOVE_DIR |
        LANDLOCK_ACCESS_FS_REMOVE_FILE | LANDLOCK_ACCESS_FS_MAKE_DIR | LANDLOCK_ACCESS_FS_MAKE_REG |
        LANDLOCK_ACCESS_FS_MAKE_SYM | LANDLOCK_ACCESS_FS_MAKE_FIFO | LANDLOCK_ACCESS_FS_MAKE_SOCK;
    if (abi >= 2) work |= LANDLOCK_ACCESS_FS_REFER;
    if (abi >= 3) work |= LANDLOCK_ACCESS_FS_TRUNCATE;
    struct landlock_ruleset_attr policy = {
        .handled_access_fs = work | LANDLOCK_ACCESS_FS_MAKE_CHAR | LANDLOCK_ACCESS_FS_MAKE_BLOCK,
    };
    int rules = syscall(SYS_landlock_create_ruleset, &policy, sizeof(policy.handled_access_fs), 0);
    check(rules, "landlock_create_ruleset");
    // Debian uses a merged /usr. /bin, /sbin and /lib are symlinks.
    allow(rules, "/usr", tools);
    allow(rules, "/etc", read);
    const char *devices[] = {"/dev/null", "/dev/zero", "/dev/tty", "/dev/random", "/dev/urandom", NULL};
    for (int i = 0; devices[i]; ++i)
        allow(rules, devices[i], LANDLOCK_ACCESS_FS_READ_FILE | LANDLOCK_ACCESS_FS_WRITE_FILE);
    const char *stats[] = {"/proc/uptime", "/proc/meminfo", "/proc/loadavg", "/proc/cpuinfo",
                           "/proc/stat", "/proc/vmstat", "/proc/version", NULL};
    for (int i = 0; stats[i]; ++i) allow(rules, stats[i], LANDLOCK_ACCESS_FS_READ_FILE);
    if (reports) allow(rules, reports, read);
    allow(rules, home, work);
    allow(rules, temp, work);
    check(syscall(SYS_landlock_restrict_self, rules, 0), "landlock_restrict_self");
    close(rules);
}

static void filter(int network) {
    scmp_filter_ctx policy = seccomp_init(SCMP_ACT_ALLOW);
    if (!policy) fail("seccomp_init");
    const int deny[] = {SCMP_SYS(unshare), SCMP_SYS(setns), SCMP_SYS(ptrace),
        SCMP_SYS(process_vm_readv), SCMP_SYS(process_vm_writev), SCMP_SYS(pidfd_getfd),
        SCMP_SYS(io_uring_setup), SCMP_SYS(sched_setaffinity), SCMP_SYS(perf_event_open),
        SCMP_SYS(bpf), SCMP_SYS(keyctl), SCMP_SYS(listen), SCMP_SYS(bind)};
    const uint32_t blocked = SCMP_ACT_ERRNO(EPERM);
    for (size_t i = 0; i < sizeof(deny) / sizeof(*deny); ++i)
        check(seccomp_rule_add(policy, blocked, deny[i], 0), "seccomp_rule_add");
    // No Internet or local service sockets by default. Connected workspaces
    // may create IP sockets only. Local socketpair() is kept for subprocesses.
    if (network) {
        check(seccomp_rule_add(policy, blocked, SCMP_SYS(socket), 1,
                               SCMP_A0_32(SCMP_CMP_GT, AF_INET6)), "socket family");
        for (int family = 0; family < AF_INET6; ++family) {
            if (family == AF_INET) continue;
            check(seccomp_rule_add(policy, blocked, SCMP_SYS(socket), 1,
                                   SCMP_A0_32(SCMP_CMP_EQ, family)), "socket family");
        }
    } else {
        check(seccomp_rule_add(policy, blocked, SCMP_SYS(socket), 0), "disable sockets");
    }
    check(seccomp_load(policy), "seccomp_load");
    seccomp_release(policy);
}

static void limit(int resource, rlim_t value) {
    struct rlimit limits;
    check(getrlimit(resource, &limits), "getrlimit");
    if (value > limits.rlim_max) value = limits.rlim_max;
    limits.rlim_cur = limits.rlim_max = value;
    check(setrlimit(resource, &limits), "setrlimit");
}

static void restrict_cpu(int cores) {
    cpu_set_t available, selected;
    CPU_ZERO(&selected);
    check(sched_getaffinity(0, sizeof(available), &available), "sched_getaffinity");
    for (int j = 0; j < CPU_SETSIZE && cores; j++) {
        int i = (getuid() + j) % CPU_SETSIZE;
        if (CPU_ISSET(i, &available)) {
            CPU_SET(i, &selected);
            cores--;
        }
    }
    check(sched_setaffinity(0, sizeof(selected), &selected), "sched_setaffinity");
}

int main(int argc, char **argv) {
    // The supervisor probes the same kernel features before accepting work.
    int probe = (argc == 2 && !strcmp(argv[1], "--probe") && getuid() == 0);
    if (!probe && (argc != 3 || strcmp(argv[1], "-c") || getuid() < 20000 || getuid() > 20012 ||
                   getuid() != geteuid() || getuid() != getgid())) return 126;
    const char *name = getenv("USER"), *dir = getenv("AISSH_WORKSPACE");
    if (probe) dir = "cloud";
    if (!dir || !(strcmp(dir, "cloud") == 0 || (strlen(dir) == 27 && !strncmp(dir, "cs-", 3) &&
                  strspn(dir + 3, "0123456789abcdef") == 24))) return 126;
    char home[80], temp[80], reports[96];
    snprintf(home, sizeof(home), "/config/workspaces/%s", dir);
    snprintf(temp, sizeof(temp), "/run/aissh/tmp/%s", dir);
    snprintf(reports, sizeof(reports), "/run/aissh/channels/%s/reports", dir);
    struct stat st;
    if (!probe && (!name || lstat(home, &st) || !S_ISDIR(st.st_mode) || st.st_uid != getuid())) return 126;
    int net = getenv("AISSH_NET") && !strcmp(getenv("AISSH_NET"), "1");
    int cores = getenv("AISSH_CORES") ? atoi(getenv("AISSH_CORES")) : 1;
    int mem = getenv("AISSH_MEMORY") ? atoi(getenv("AISSH_MEMORY")) : 512;
    if (mem < 256 || mem > 4096 || cores < 1 || cores > 4) return 126;
    umask(0077);
    check(chdir(home), "workspace");
    check(prctl(PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0), "no new privileges");
    limit(RLIMIT_CORE, 0);
    limit(RLIMIT_NOFILE, 1024);
    limit(RLIMIT_NPROC, 128);
    // Avoid wrapping at 4 GiB or selecting RLIM_INFINITY on 32-bit ARM.
    uint64_t bytes = (uint64_t)mem << 20;
    limit(RLIMIT_AS, bytes >= ULONG_MAX ? ULONG_MAX - 1 : (rlim_t)bytes);
    restrict_cpu(cores);
    filesystem(home, temp, probe ? NULL : reports);
    filter(net);
    if (probe) return 0;
    check(setenv("HOME", home, 1), "HOME");
    check(setenv("PWD", home, 1), "PWD");
    check(setenv("TMPDIR", temp, 1), "TMPDIR");
    check(setenv("SHELL", "/bin/bash", 1), "SHELL");
    check(setenv("HISTFILE", "/dev/null", 1), "HISTFILE");
    check(setenv("PATH", "/usr/local/libexec/cloud-tools:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin", 1), "PATH");
    check(setenv("LANG", "C.UTF-8", 1), "LANG");
    execl("/bin/bash", "bash", "--noprofile", "--norc", "-c", argv[2], (char *)NULL);
    fail("exec bash");
}
