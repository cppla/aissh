package main

import "unicode/utf8"

// Only clients requesting a byte offset get a page. The web UI and the
// default CLI continue to receive a complete, redacted task result.
type taskPage struct {
	Event
	Offset      int `json:"offset,omitempty"`
	OutputBytes int `json:"output_bytes,omitempty"`
	NextOffset  int `json:"next_offset,omitempty"`
}

// Limit the encoded JSON as well as the actual text. Shell output can be
// mostly control characters or markup, which expands on the wire.
func textPrefix(s string, budget int) string {
	n := min(len(s), budget)
	for {
		for n > 0 && n < len(s) && !utf8.RuneStart(s[n]) {
			n--
		}
		if len(jsonBytes(s[:n]))-2 <= budget {
			return s[:n]
		}
		n /= 2
	}
}

func outputPage(v Event, offset int) (taskPage, error) {
	output := v.Output
	// Match encoding/json's replacement of invalid UTF-8 in the full view.
	if !utf8.ValidString(output) {
		output = string([]rune(output))
	}
	if offset < 0 || offset > len(output) || offset < len(output) && !utf8.RuneStart(output[offset]) {
		return taskPage{}, fail(400, "无效的输出位置，请使用上页的 next_offset")
	}
	v.Output = textPrefix(output[offset:], 12<<10)
	p := taskPage{Event: v, Offset: offset, OutputBytes: len(output)}
	if end := offset + len(v.Output); end < len(output) {
		p.NextOffset = end
	}
	return p, nil
}
