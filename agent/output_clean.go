package agent

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// 无损降噪与 Head+Tail 双向截断管线：
// 在不丢失渗透攻击面信号的前提下，剔除工具输出中的机器噪声（未结算的 \r 进度条、
// 连续重复行、大块内联 base64 图片 / SVG / CSS），并在超限时保留头部 60% + 尾部 35%
// （同时保证完整原始字节已先落盘或写入 CAS content_artifacts，可随时按 sha256 回读）。

var (
	base64ImageNoiseRe = regexp.MustCompile(`(?i)data:image/[a-z0-9.+-]+;base64,[A-Za-z0-9+/=\s]+`)
	largeSVGNoiseRe    = regexp.MustCompile(`(?is)<svg\b[^>]*>[\s\S]*?</svg>`)
	largeStyleNoiseRe  = regexp.MustCompile(`(?is)<style\b[^>]*>[\s\S]*?</style>`)
)

// ResolveCarriageReturns normalizes CRLF to LF and simulates terminal CR overwrites
// (e.g. ffuf / curl / wget / nuclei progress bars) so only the final frame of each
// overwritten line survives.
func ResolveCarriageReturns(s string) string {
	if !strings.ContainsRune(s, '\r') {
		return s
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if !strings.ContainsRune(s, '\r') {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if !strings.ContainsRune(line, '\r') {
			continue
		}
		segs := strings.Split(line, "\r")
		chosen := ""
		for j := len(segs) - 1; j >= 0; j-- {
			if segs[j] != "" {
				chosen = segs[j]
				break
			}
		}
		lines[i] = chosen
	}
	return strings.Join(lines, "\n")
}

// ScrubMachineNoise replaces large opaque non-security visual payloads (inline base64
// images, large SVG graphics, large CSS style blocks) with compact byte-count markers.
// It deliberately NEVER touches <script>, <form>, <input>, HTML comments, HTTP headers,
// JSON bodies, cookies, or error traces.
func ScrubMachineNoise(s string) string {
	if len(s) < 256 {
		return s
	}
	if strings.Contains(s, "base64,") || strings.Contains(s, "BASE64,") {
		s = base64ImageNoiseRe.ReplaceAllStringFunc(s, func(m string) string {
			if len(m) < 280 {
				return m
			}
			return fmt.Sprintf("[base64-image omitted: %d bytes]", len(m))
		})
	}
	if strings.Contains(s, "<svg") || strings.Contains(s, "<SVG") {
		s = largeSVGNoiseRe.ReplaceAllStringFunc(s, func(m string) string {
			if len(m) < 512 {
				return m
			}
			return fmt.Sprintf("[svg omitted: %d bytes]", len(m))
		})
	}
	if strings.Contains(s, "<style") || strings.Contains(s, "<STYLE") {
		s = largeStyleNoiseRe.ReplaceAllStringFunc(s, func(m string) string {
			if len(m) < 1024 {
				return m
			}
			return fmt.Sprintf("[style omitted: %d bytes]", len(m))
		})
	}
	return s
}

// CollapseRepeatedLines folds runs of >=3 consecutive identical lines into the first
// line plus a compact repeat count, and collapses >=3 consecutive blank lines to 1.
func CollapseRepeatedLines(s string) string {
	if !strings.ContainsRune(s, '\n') {
		return s
	}
	lines := strings.Split(s, "\n")
	if len(lines) < 3 {
		return s
	}
	out := make([]string, 0, len(lines))
	changed := false
	for i := 0; i < len(lines); {
		key := strings.TrimRight(lines[i], " \t")
		j := i + 1
		for j < len(lines) && strings.TrimRight(lines[j], " \t") == key {
			j++
		}
		run := j - i
		if key == "" {
			if run >= 2 {
				out = append(out, "")
				if run > 2 {
					changed = true
				}
			} else {
				out = append(out, lines[i])
			}
		} else if run >= 3 {
			out = append(out, lines[i], fmt.Sprintf("... [重复 %d 次已折叠]", run-1))
			changed = true
		} else {
			for k := i; k < j; k++ {
				out = append(out, lines[k])
			}
		}
		i = j
	}
	if !changed {
		return s
	}
	return strings.Join(out, "\n")
}

// CleanToolOutput runs the lossless noise-reduction pipeline on tool output text.
func CleanToolOutput(s string) string {
	if s == "" {
		return s
	}
	s = ResolveCarriageReturns(s)
	s = ScrubMachineNoise(s)
	s = CollapseRepeatedLines(s)
	return s
}

// clipTailUTF8Bytes takes the last maxBytes bytes of s without splitting a UTF-8 rune.
func clipTailUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

// ClipHeadTailUTF8 bounds s to roughly maxBytes by keeping ~60% from the head and
// ~35% from the tail, inserting a concise middle omission marker (with CAS sha256
// pointer when archived). Preserving both head (banners/first hits) and tail (errors,
// tracebacks, summaries) prevents silent loss of conclusions.
func ClipHeadTailUTF8(s string, maxBytes int, sha string, rawSize int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	headBudget := maxBytes * 60 / 100
	tailBudget := maxBytes * 35 / 100
	if headBudget < 200 || tailBudget < 100 {
		return clipUTF8Bytes(s, maxBytes)
	}
	head := clipUTF8Bytes(s, headBudget)
	if nl := strings.LastIndexByte(head, '\n'); nl > len(head)-160 && nl > headBudget/2 {
		head = head[:nl]
	}
	tail := clipTailUTF8Bytes(s, tailBudget)
	if nl := strings.IndexByte(tail, '\n'); nl >= 0 && nl < 160 && len(tail)-nl > tailBudget/2 {
		tail = tail[nl+1:]
	}
	omitted := len(s) - len(head) - len(tail)
	if omitted < 0 {
		omitted = 0
	}
	var marker string
	if sha != "" {
		if rawSize <= 0 {
			rawSize = len(s)
		}
		marker = fmt.Sprintf(
			"\n...[中间省略 %d 字节，完整原文 %d 字节已归档 artifact_sha256=%s，可用 read_artifact(sha256=%q, offset=0, limit=4096) 分片回读]...\n",
			omitted, rawSize, sha, sha,
		)
	} else {
		marker = fmt.Sprintf("\n...[中间省略 %d 字节]...\n", omitted)
	}
	return head + marker + tail
}
