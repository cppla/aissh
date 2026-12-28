package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestNativeCommandArgs(t *testing.T) {
	if arg := os.Getenv("AISSH_TEST_NATIVE_CMD"); arg != "" {
		os.Args = append([]string{"aissh"}, strings.Fields(arg)...)
		main()
		return
	}
	for _, tc := range []struct {
		args string
		help bool
	}{
		{"serve --help", true},
		{"setup-code -h", true},
		{"serve --listen 127.0.0.1:0", false},
		{"setup-code other", false},
	} {
		t.Run(tc.args, func(t *testing.T) {
			dir := t.TempDir()
			code := strings.Repeat("x", 32)
			must(t, os.WriteFile(filepath.Join(dir, "setup-code"), []byte(code), 0600))
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNativeCommandArgs$")
			// No listener can be created even if the command erroneously starts the server.
			cmd.Env = []string{"GOMAXPROCS=2", "AISSH_TEST_NATIVE_CMD=" + tc.args, "AISSH_DATA=" + dir, "AISSH_LISTEN=127.0.0.1:65536"}
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.help || !strings.Contains(string(out), "AISSH_DATA") || strings.Contains(string(out), code) {
				t.Errorf("expected usage only, with help=%t", tc.help)
			}
			if _, err = os.Stat(filepath.Join(dir, "service.lock")); !os.IsNotExist(err) {
				t.Error("argument handling reached server startup")
			}
		})
	}
}

func TestContainerCommandArgs(t *testing.T) {
	for _, name := range []string{"standalone", "manager", "manager-health"} {
		for _, arg := range []string{"-h", "--help", "extra", "--help extra"} {
			t.Run(name+" "+arg, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNativeCommandArgs$")
				cmd.Env = []string{"GOMAXPROCS=2", "AISSH_TEST_NATIVE_CMD=" + name + " " + arg}
				out, err := cmd.CombinedOutput()
				help := arg == "-h" || arg == "--help"
				if (err == nil) != help || !strings.Contains(string(out), "用法: aissh "+name+"\n") {
					t.Errorf("want usage with help=%v, got %q, %v", help, out, err)
				}
			})
		}
	}
}

func TestInvalidOriginBeforeStartup(t *testing.T) {
	mask := syscall.Umask(0077)
	defer syscall.Umask(mask)
	t.Setenv("AISSH_STANDALONE", "")
	t.Setenv("AISSH_LISTEN", "127.0.0.1:65536")
	t.Setenv("AISSH_LOG_DIR", t.TempDir())
	for _, suffix := range []string{":", ":0", ":65536", "#"} {
		dir := filepath.Join(t.TempDir(), "data")
		t.Setenv("AISSH_ORIGIN", "https://ssh.example.com"+suffix)
		if err := serve(dir); err == nil || !strings.Contains(err.Error(), "AISSH_ORIGIN") {
			t.Errorf("expected origin diagnostic for suffix %q, got %v", suffix, err)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("invalid origin %q initialized data", suffix)
		}
	}
}

func TestPublicOriginPortNormalization(t *testing.T) {
	for configured, browser := range map[string]string{
		"https://ssh.example.com:0443":  "https://ssh.example.com",
		"https://ssh.example.com:08080": "https://ssh.example.com:8080",
		"https://[::1]:08080":           "https://[::1]:8080",
	} {
		u, err := parseHTTPSOrigin(configured)
		must(t, err)
		if !sameOrigin("https://"+u.Host, browser) {
			t.Errorf("configured origin %q did not match browser origin %q", configured, browser)
		}
	}
}
