package report

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"
)

// SrcReportTemplateGuide 描述「任务 - 报告 -> SRC 报告」对齐《火山引擎语音Demo CozeBot地址SSRF.md》的标准Markdown结构。
const SrcReportTemplateGuide = `## <漏洞标题>

### 漏洞描述

**漏洞位置**：...

**触发前提**：...

**漏洞成因**：...

**漏洞危害**：

- ...

### 漏洞复现

<步骤说明>

` + "```http" + `
POST /... HTTP/1.1
Host: ...
` + "```" + `

![请求包截图](/api/tasks/<task_id>/src-report/screenshots/<name>.png)

### 修复方案

1. ...`

var markdownImageRe = regexp.MustCompile(`!\[([^\]]*)\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)

// SrcScreenshotURL returns the canonical API URL for a task SRC report screenshot.
func SrcScreenshotURL(taskID int64, filename string) string {
	return fmt.Sprintf("/api/tasks/%d/src-report/screenshots/%s", taskID, filename)
}

// ParseSrcScreenshotFilename validates and extracts the screenshot filename if rawURL
// points to the task's SRC screenshot endpoint.
func ParseSrcScreenshotFilename(taskID int64, rawURL string) (string, bool) {
	prefix := fmt.Sprintf("/api/tasks/%d/src-report/screenshots/", taskID)
	if !strings.HasPrefix(rawURL, prefix) {
		return "", false
	}
	name := strings.TrimPrefix(rawURL, prefix)
	if name == "" || strings.ContainsAny(name, `/\?&#`) || strings.Contains(name, "..") {
		return "", false
	}
	ext := strings.ToLower(path.Ext(name))
	if ext != ".png" && ext != ".jpg" && ext != ".jpeg" && ext != ".webp" {
		return "", false
	}
	return name, true
}

// ExtractSrcScreenshotRefs extracts all local task SRC screenshot filenames referenced
// in md in appearance order (deduplicated).
func ExtractSrcScreenshotRefs(taskID int64, md string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range markdownImageRe.FindAllStringSubmatch(md, -1) {
		if len(m) < 3 {
			continue
		}
		if name, ok := ParseSrcScreenshotFilename(taskID, strings.TrimSpace(m[2])); ok && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

// ValidateSrcTaskReportMarkdown verifies that a generated SRC report strictly matches
// the target template structure and contains only valid locally captured screenshots.
func ValidateSrcTaskReportMarkdown(taskID int64, md string) (screenshots []string, errs []string) {
	trimmed := strings.TrimSpace(md)
	if trimmed == "" {
		return nil, []string{"报告内容不能为空"}
	}
	lines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
	hasH2Title := false
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "## ") && strings.TrimSpace(strings.TrimPrefix(t, "## ")) != "" {
			hasH2Title = true
			break
		}
	}
	if !hasH2Title {
		errs = append(errs, "缺少一级漏洞标题（需使用 `## <漏洞标题>`）")
	}
	for _, req := range []string{
		"### 漏洞描述",
		"**漏洞位置**",
		"**触发前提**",
		"**漏洞成因**",
		"**漏洞危害**",
		"### 漏洞复现",
		"### 修复方案",
	} {
		if !strings.Contains(trimmed, req) {
			errs = append(errs, "缺少必需章节或要素："+req)
		}
	}
	if !strings.Contains(trimmed, "```") {
		errs = append(errs, "「### 漏洞复现」中缺少完整 HTTP 请求报文代码块（```）")
	}
	for _, m := range markdownImageRe.FindAllStringSubmatch(trimmed, -1) {
		if len(m) < 3 {
			continue
		}
		rawURL := strings.TrimSpace(m[2])
		if name, ok := ParseSrcScreenshotFilename(taskID, rawURL); ok {
			if !containsString(screenshots, name) {
				screenshots = append(screenshots, name)
			}
			continue
		}
		errs = append(errs, "发现未落盘的外部或非法截图链接（请先通过 capture_mcp_packet_screenshot 截图落盘）："+rawURL)
	}
	if len(screenshots) == 0 {
		errs = append(errs, "报告中缺少已落盘的数据包截图引用 `![说明](/api/tasks/.../src-report/screenshots/...png)`")
	}
	return screenshots, errs
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

// RewriteSrcMarkdownForZip rewrites local API screenshot paths into relative `images/<file>`
// links so an exported ZIP works offline in any Markdown viewer.
func RewriteSrcMarkdownForZip(taskID int64, md string) string {
	return markdownImageRe.ReplaceAllStringFunc(md, func(match string) string {
		sub := markdownImageRe.FindStringSubmatch(match)
		if len(sub) < 3 {
			return match
		}
		if name, ok := ParseSrcScreenshotFilename(taskID, strings.TrimSpace(sub[2])); ok {
			return fmt.Sprintf("![%s](images/%s)", sub[1], name)
		}
		return match
	})
}

// BuildSrcTaskReportZip packages the rewritten SRC Markdown report, its referenced
// PNG/image screenshots under `images/`, a manifest.json, and SHA256SUMS.
func BuildSrcTaskReportZip(title string, taskID int64, md string, loadScreenshot func(name string) ([]byte, error)) ([]byte, error) {
	rewritten := RewriteSrcMarkdownForZip(taskID, md)
	mdBytes := []byte(rewritten)
	mdName := SrcFilename(title, ".md")
	shots := ExtractSrcScreenshotRefs(taskID, md)

	type zipEntry struct {
		path string
		data []byte
	}
	entries := []zipEntry{{path: mdName, data: mdBytes}}
	for _, name := range shots {
		if loadScreenshot == nil {
			continue
		}
		raw, err := loadScreenshot(name)
		if err != nil {
			return nil, fmt.Errorf("读取截图 %s 失败: %w", name, err)
		}
		entries = append(entries, zipEntry{path: "images/" + name, data: raw})
	}

	manifestFiles := make([]map[string]any, 0, len(entries))
	var sumLines []string
	for _, e := range entries {
		sum := fmt.Sprintf("%x", sha256.Sum256(e.data))
		manifestFiles = append(manifestFiles, map[string]any{
			"path":   e.path,
			"size":   len(e.data),
			"sha256": sum,
		})
		sumLines = append(sumLines, fmt.Sprintf("%s  %s", sum, e.path))
	}
	manifestRaw, err := json.MarshalIndent(map[string]any{
		"format":       "blade-src-report-v1",
		"task_id":      taskID,
		"generated_at": time.Now().UTC(),
		"files":        manifestFiles,
	}, "", "  ")
	if err != nil {
		return nil, err
	}
	manifestSum := fmt.Sprintf("%x", sha256.Sum256(manifestRaw))
	sumLines = append(sumLines, fmt.Sprintf("%s  manifest.json", manifestSum))

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range append(entries,
		zipEntry{path: "manifest.json", data: manifestRaw},
		zipEntry{path: "SHA256SUMS", data: []byte(strings.Join(sumLines, "\n") + "\n")},
	) {
		fw, err := zw.Create(e.path)
		if err != nil {
			return nil, err
		}
		if _, err := fw.Write(e.data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
