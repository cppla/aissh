package main

import (
	"strings"
	"unicode/utf8"
)

const outputBudget = 12 << 10

// Pages address the saved, redacted UTF-8 output, never the raw SSH stream.
type taskPage struct {
	Event
	Offset        int  `json:"offset,omitempty" jsonschema:"Start byte of this page. Pass as before with tail to read earlier output."`
	OutputBytes   int  `json:"output_bytes,omitempty" jsonschema:"Total UTF-8 bytes of saved output."`
	NextOffset    int  `json:"next_offset,omitempty" jsonschema:"Pass as offset to read the next page."`
	MiddleOmitted bool `json:"middle_omitted,omitempty" jsonschema:"Only the beginning and end of the log were retained."`
}

// Limit the encoded JSON as well as the actual text. Shell output can be
// mostly control characters or markup, which expands on the wire.
// A few escaped newlines used to halve a page of ordinary logs. Trim
// only the excess bytes, at most half a page at once for dense escapes.
func pageTrim(s string, budget int) int {
	excess := len(jsonBytes(s)) - 2 - budget
	return min(max(excess, 0), (len(s)+1)/2)
}

func textPrefix(s string, budget int) string {
	n := min(len(s), budget)
	for {
		for n > 0 && n < len(s) && !utf8.RuneStart(s[n]) {
			n--
		}
		trim := pageTrim(s[:n], budget)
		if trim == 0 {
			return s[:n]
		}
		n -= trim
	}
}

func savedOutput(output string) string {
	// Match encoding/json's replacement of invalid UTF-8 in the full view.
	if !utf8.ValidString(output) {
		output = string([]rune(output))
	}
	return output
}

func outputPage(v Event, offset int) (taskPage, error) {
	output := savedOutput(v.Output)
	if offset < 0 || offset > len(output) || offset < len(output) && !utf8.RuneStart(output[offset]) {
		return taskPage{}, fail(400, "无效的输出位置，请使用上页的 next_offset")
	}
	v.Output = textPrefix(output[offset:], outputBudget)
	p := taskPage{Event: v, Offset: offset, OutputBytes: len(output), MiddleOmitted: strings.Contains(output, outputGap)}
	if end := offset + len(v.Output); end < len(output) {
		p.NextOffset = end
	}
	return p, nil
}

// Read up to lines ending just before the previous page. A trailing newline
// terminates the last line; it does not create an extra empty line.
func tailPage(v Event, lines, before int) (taskPage, error) {
	output := savedOutput(v.Output)
	end := before
	if end == 0 {
		end = len(output)
	}
	if lines <= 0 || end < 0 || end > len(output) || end < len(output) && !utf8.RuneStart(output[end]) {
		return taskPage{}, fail(400, "请指定正数行数，向前翻页时使用上一页的 offset")
	}
	start := max(0, end-outputBudget)
	for i := end - 2; i >= start; i-- {
		if output[i] == '\n' {
			lines--
			if lines == 0 {
				start = i + 1
				break
			}
		}
	}
	for {
		for start < end && !utf8.RuneStart(output[start]) {
			start++
		}
		v.Output = output[start:end]
		trim := pageTrim(v.Output, outputBudget)
		if trim == 0 {
			break
		}
		start += trim
	}
	return taskPage{Event: v, Offset: start, OutputBytes: len(output), MiddleOmitted: strings.Contains(output, outputGap)}, nil
}
