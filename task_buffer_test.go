package main

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTaskOutputOverflow(t *testing.T) {
	var out limitedOutput
	write := func(s string) {
		t.Helper()
		n, err := out.Write([]byte(s))
		must(t, err)
		if n != len(s) {
			t.Fatal("short write to SSH output")
		}
	}
	// Exactly 1 MiB, including a rune straddling the eventual prefix cut.
	front := strings.Repeat("a", outputHalf-1)
	full := front + "界" + strings.Repeat("b", outputHalf-2)
	write(full)
	b, n := out.snapshot(-1)
	if string(b) != full || n != int64(len(full)) {
		t.Fatal("changed a result within the limit")
	}
	if unchanged, total := out.snapshot(n); unchanged != nil || total != n {
		t.Fatal("idle tasks must skip progress snapshots")
	}
	write("!")
	b, n = out.snapshot(n)
	if !utf8.Valid(b) || string(b) != front+outputGap+strings.Repeat("b", outputHalf-2)+"!" {
		t.Fatal("invalid first omission")
	}
	// Replace more than a ring in one write, then cross its wrap boundary.
	write(strings.Repeat("x", 2*outputHalf))
	for i := 0; i < 64; i++ {
		write(strings.Repeat("中", 1024))
	}
	write("failure\n")
	b, n = out.snapshot(n)
	if !utf8.Valid(b) || !bytes.HasPrefix(b, []byte(front+outputGap)) || !bytes.HasSuffix(b, []byte(strings.Repeat("中", 64*1024)+"failure\n")) ||
		len(b) > 2*outputHalf+len(outputGap) {
		t.Fatal("lost either the prefix or the newest progress")
	}
	write("new error\n")
	b2, n2 := out.snapshot(n)
	if n2 <= n || !bytes.HasSuffix(b2, []byte("failure\nnew error\n")) || !bytes.HasSuffix(b, []byte("failure\n")) {
		t.Fatal("stopped updating output after filling the ring")
	}
}

func TestTaskOutputRedactionAtCuts(t *testing.T) {
	var out limitedOutput
	secret := "ais_" + strings.Repeat("X", 48)
	left := strings.Repeat("a", outputHalf-24) + " " + secret
	// Place the start of the last visible half inside a credential.
	right := "token=secret-at-cut " + strings.Repeat("y", outputHalf-len("\nerror: token=private-value\n")-12) + "\nerror: token=private-value\n"
	_, err := out.Write([]byte(left + strings.Repeat("z", 20000) + right))
	must(t, err)
	b, _ := out.snapshot(-1)
	if !utf8.Valid(b) || !bytes.Contains(b, []byte("error: token=••••••")) ||
		bytes.Contains(b, []byte("private-value")) || bytes.Contains(b, []byte("at-cut")) || bytes.Contains(b, []byte("XXXXXXXXX")) {
		t.Fatal("a cut bypassed secret redaction")
	}
}

// Masking and UTF-8 replacement can grow a short result beyond the limit.
// The progress counter still tracks raw input, even after the ring wraps.
func TestTaskOutputExpandedText(t *testing.T) {
	const start, end = "开始\x00\n", "\n结束\x1b"
	for _, tc := range []struct {
		name, raw, text string
	}{
		{"masked", strings.Repeat("token=x\n", 42000), strings.Repeat("token=••••••\n", 42000)},
		{"non-UTF8", strings.Repeat("\xff", 400000), strings.Repeat("\ufffd", 400000)},
		{"wrapped", strings.Repeat("\xff中文", 160000), strings.Repeat("\ufffd中文", 160000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out limitedOutput
			input := start + tc.raw + end
			_, err := out.Write([]byte(input))
			must(t, err)
			data, n := out.snapshot(-1)
			head, tail, marked := strings.Cut(string(data), outputGap)
			if n != int64(len(input)) || !marked || !utf8.Valid(data) {
				t.Fatalf("received=%d saved=%d marked=%t valid=%t", n, len(data), marked, utf8.Valid(data))
			}
			want := start + tc.text + end
			if !strings.HasPrefix(want, head) || !strings.HasSuffix(want, tail) {
				t.Fatal("changed the beginning or end of the displayed result")
			}
			for _, part := range []string{head, tail} {
				if len(part) > outputHalf || len(part) <= outputHalf-utf8.UTFMax {
					t.Fatalf("retained %d bytes on one side", len(part))
				}
			}
		})
	}
}

func TestTaskOutputExactUTF8Limit(t *testing.T) {
	// One raw byte expands to U+FFFD. JSON escaping of the controls does
	// not count against the displayed text limit.
	const raw, text = "\x00\x1b界\xff", "\x00\x1b界\ufffd"
	var out limitedOutput
	count := 2 * outputHalf / len(text)
	_, err := out.Write([]byte(strings.Repeat(raw, count)))
	must(t, err)
	data, n := out.snapshot(-1)
	if string(data) != strings.Repeat(text, count) || n != int64(count*len(raw)) {
		t.Fatalf("exact limit changed: received=%d saved=%d", n, len(data))
	}
}
