package report

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"image"
	"image/color"
	"image/png"
	"io"
	"strings"
	"testing"
)

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestValidateSrcTaskReportMarkdown(t *testing.T) {
	valid := `## 火山引擎语音Demo CozeBot地址SSRF

### 漏洞描述

**漏洞位置**：demo.volcvideo.com POST /proxy/demo/aigc/proxyVoiceprint

**触发前提**：无需登录，匿名即可调用。

**漏洞成因**：跟随 303 重定向未校验目标地址。

**漏洞危害**：

- 匿名驱使平台服务器向内网发起请求

### 漏洞复现

发送恶意请求：

` + "```http\nPOST /proxy HTTP/1.1\nHost: demo.volcvideo.com\n\n{\"a\":1}\n```" + `

![POST请求截图](/api/tasks/7/src-report/screenshots/step1.png)

### 修复方案

1. 增加重定向目标校验。`

	shots, errs := ValidateSrcTaskReportMarkdown(7, valid)
	if len(errs) != 0 {
		t.Fatalf("unexpected validation errors: %v", errs)
	}
	if len(shots) != 1 || shots[0] != "step1.png" {
		t.Fatalf("unexpected extracted screenshots: %v", shots)
	}

	// External placeholder images must be rejected cleanly.
	withExternal := valid + "\n\n![ext](https://imgg.tos-cn-beijing.volces.com/typora/fake.png)\n"
	_, extErrs := ValidateSrcTaskReportMarkdown(7, withExternal)
	if len(extErrs) == 0 {
		t.Fatal("expected external image URL to fail validation")
	}

	// Wrong task ID path must also be rejected.
	wrongTask := strings.ReplaceAll(valid, "/api/tasks/7/", "/api/tasks/8/")
	_, wrongErrs := ValidateSrcTaskReportMarkdown(7, wrongTask)
	if len(wrongErrs) == 0 {
		t.Fatal("expected cross-task screenshot reference to fail validation")
	}
}

func TestBuildSrcTaskReportZipAndDOCXWithImages(t *testing.T) {
	pngBytes := makeTestPNG(t, 1200, 700)
	md := "## Demo SSRF\n\n### 漏洞描述\n\n**漏洞位置**：POST /api\n\n**触发前提**：匿名\n\n**漏洞成因**：未校验\n\n**漏洞危害**：\n- 内网探测\n\n### 漏洞复现\n\n```http\nPOST /api HTTP/1.1\nHost: example.com\n\n{}\n```\n\n![请求截图](/api/tasks/9/src-report/screenshots/post1.png)\n\n### 修复方案\n\n1. 加白名单\n"

	zipBlob, err := BuildSrcTaskReportZip("Demo SSRF", 9, md, func(name string) ([]byte, error) {
		if name != "post1.png" {
			t.Fatalf("unexpected screenshot requested: %q", name)
		}
		return pngBytes, nil
	})
	if err != nil {
		t.Fatalf("BuildSrcTaskReportZip: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipBlob), int64(len(zipBlob)))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		files[f.Name] = string(b)
	}
	if !strings.Contains(files["Demo_SSRF.md"], "![请求截图](images/post1.png)") {
		t.Fatalf("zip markdown image path not rewritten: %s", files["Demo_SSRF.md"])
	}
	if len(files["images/post1.png"]) != len(pngBytes) {
		t.Fatalf("zip image length = %d, want %d", len(files["images/post1.png"]), len(pngBytes))
	}
	if _, ok := files["SHA256SUMS"]; !ok {
		t.Fatal("zip missing SHA256SUMS")
	}

	docxBlob, err := FullDOCXWithImages(md, func(imgURL string) ([]byte, error) {
		if imgURL != "/api/tasks/9/src-report/screenshots/post1.png" {
			t.Fatalf("unexpected docx image url: %q", imgURL)
		}
		return pngBytes, nil
	})
	if err != nil {
		t.Fatalf("FullDOCXWithImages: %v", err)
	}
	dzr, err := zip.NewReader(bytes.NewReader(docxBlob), int64(len(docxBlob)))
	if err != nil {
		t.Fatal(err)
	}
	dfiles := map[string][]byte{}
	for _, f := range dzr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		dfiles[f.Name] = b
	}
	if len(dfiles["word/media/image1.png"]) != len(pngBytes) {
		t.Fatal("docx missing embedded PNG media part")
	}
	docXML := string(dfiles["word/document.xml"])
	var v struct{ XMLName xml.Name }
	if err := xml.Unmarshal(dfiles["word/document.xml"], &v); err != nil {
		t.Fatalf("invalid docx xml: %v", err)
	}
	if !strings.Contains(docXML, `r:embed="rIdImg1"`) || !strings.Contains(string(dfiles["word/_rels/document.xml.rels"]), `media/image1.png`) {
		t.Fatalf("docx missing drawing embed reference: %s", docXML)
	}
	if !strings.Contains(string(dfiles["[Content_Types].xml"]), `Extension="png"`) {
		t.Fatal("docx Content_Types missing png registration")
	}
}
