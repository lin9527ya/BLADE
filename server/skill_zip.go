package server

import (
	"archive/zip"
	"bytes"
	"compress/bzip2"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/text/encoding/simplifiedchinese"
)

// Go 的 archive/zip 只内置 Store(0) 和 Deflate(8) 两种解压器，遇到别的方法会返回
// "zip: unsupported compression algorithm"。压缩软件在非默认档位下经常写出别的方法
// (7-Zip 的 bzip2、WinZip 的 zstd)，所以这里把纯 Go 能解的两种补上；真的解不了的
// (Deflate64 / LZMA / XZ / PPMd / 加密包) 在解压前就报出中文提示，而不是把底层
// 错误原样甩给用户。
const (
	zipMethodStore     = 0
	zipMethodDeflate   = 8
	zipMethodDeflate64 = 9
	zipMethodBzip2     = 12
	zipMethodLZMA      = 14
	zipMethodZstdPKW   = 20 // PKWARE 早期给 zstd 分配的编号
	zipMethodZstd      = 93
	zipMethodXZ        = 95
	zipMethodJPEG      = 96
	zipMethodWavPack   = 97
	zipMethodPPMd      = 98
	zipMethodAES       = 99
)

var zipMethodNames = map[uint16]string{
	zipMethodStore:     "Store",
	zipMethodDeflate:   "Deflate",
	zipMethodDeflate64: "Deflate64",
	zipMethodBzip2:     "bzip2",
	zipMethodLZMA:      "LZMA",
	zipMethodZstdPKW:   "Zstandard",
	zipMethodZstd:      "Zstandard",
	zipMethodXZ:        "XZ",
	zipMethodJPEG:      "JPEG",
	zipMethodWavPack:   "WavPack",
	zipMethodPPMd:      "PPMd",
	zipMethodAES:       "AES 加密",
}

func zipMethodName(m uint16) string {
	if n, ok := zipMethodNames[m]; ok {
		return n
	}
	return "未知"
}

// newSkillZipReader parses an uploaded archive and registers the extra decompressors
// we can support beyond the stdlib's Store/Deflate.
func newSkillZipReader(buf []byte) (*zip.Reader, error) {
	zr, err := zip.NewReader(bytes.NewReader(buf), int64(len(buf)))
	if err != nil {
		return nil, fmt.Errorf("无法解析压缩包(需为 zip 格式)：%w", err)
	}
	zr.RegisterDecompressor(zipMethodBzip2, func(r io.Reader) io.ReadCloser {
		return io.NopCloser(bzip2.NewReader(r))
	})
	zdec := zstd.ZipDecompressor(zstd.WithDecoderConcurrency(1))
	zr.RegisterDecompressor(zipMethodZstd, zdec)
	zr.RegisterDecompressor(zipMethodZstdPKW, zdec)
	return zr, nil
}

// skillZipEntry pairs a zip entry with its decoded (UTF-8) name — f.Name may hold
// raw GBK bytes, see zipEntryName.
type skillZipEntry struct {
	f    *zip.File
	name string
}

// skillZipEntries lists the archive's real files (no directory entries, no archiver
// junk) with their names decoded to UTF-8.
func skillZipEntries(zr *zip.Reader) []skillZipEntry {
	out := make([]skillZipEntry, 0, len(zr.File))
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		name := zipEntryName(f)
		if strings.HasPrefix(name, "__MACOSX/") || strings.Contains(name, "/__MACOSX/") ||
			path.Base(name) == ".DS_Store" {
			continue // macOS 打包残留
		}
		out = append(out, skillZipEntry{f: f, name: name})
	}
	return out
}

// zipEntryName returns the entry path as UTF-8. Windows 上的 7-Zip / WinRAR / 资源管理器
// 在不置 UTF-8 标志位时会把中文文件名按 GBK 写进 zip，Go 原样保留这些字节，于是名字
// 既不是合法 UTF-8 也过不了路径校验 —— 这里按 GBK 兜底解码。
func zipEntryName(f *zip.File) string {
	if utf8.ValidString(f.Name) {
		return f.Name
	}
	if dec, err := simplifiedchinese.GBK.NewDecoder().String(f.Name); err == nil && utf8.ValidString(dec) {
		return dec
	}
	return f.Name
}

// checkSkillZipMethods rejects archives we cannot extract, naming the offending
// entry and method instead of letting f.Open() fail with an opaque English error.
func checkSkillZipMethods(entries []skillZipEntry) error {
	for _, e := range entries {
		if e.f.Flags&0x1 != 0 || e.f.Method == zipMethodAES {
			return fmt.Errorf("压缩包已加密(%s)，请上传未加密的 zip", e.name)
		}
		switch e.f.Method {
		case zipMethodStore, zipMethodDeflate, zipMethodBzip2, zipMethodZstd, zipMethodZstdPKW:
		default:
			return fmt.Errorf("压缩包使用了不支持的压缩方式 %s(method %d)：%s。"+
				"请改用「存储」或「Deflate」重新打包(7-Zip/WinRAR 的压缩方式选 Deflate，"+
				"或直接用系统自带的“压缩/发送到压缩文件夹”、命令行 zip -r)",
				zipMethodName(e.f.Method), e.f.Method, e.name)
		}
	}
	return nil
}

// discoverSkillZipRoots returns the top-most skill directories containing a SKILL.md
// inside an archive, supporting both single-skill zips and multi-skill bundles while
// preventing nested SKILL.md fixtures inside a skill from splitting it into duplicates.
func discoverSkillZipRoots(entries []skillZipEntry) []string {
	seen := map[string]bool{}
	var candidates []string
	for i := range entries {
		if path.Base(entries[i].name) != "SKILL.md" {
			continue
		}
		root := path.Dir(entries[i].name)
		if root == "." {
			return []string{"."}
		}
		if !seen[root] {
			seen[root] = true
			candidates = append(candidates, root)
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		di, dj := strings.Count(candidates[i], "/"), strings.Count(candidates[j], "/")
		if di != dj {
			return di < dj
		}
		return candidates[i] < candidates[j]
	})
	var roots []string
	for _, c := range candidates {
		nested := false
		for _, r := range roots {
			if strings.HasPrefix(c+"/", r+"/") {
				nested = true
				break
			}
		}
		if !nested {
			roots = append(roots, c)
		}
	}
	return roots
}

func asciiSkillZipFilename(name string) string {
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 0x20 && c < 0x7f && c != '"' && c != '\\' && c != '/' {
			b.WriteByte(c)
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" || out == ".zip" {
		return "skills.zip"
	}
	if !strings.HasSuffix(strings.ToLower(out), ".zip") {
		return out + ".zip"
	}
	return out
}

func collectSkillDirNames(skillDir string) ([]string, error) {
	entries, err := os.ReadDir(skillDir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.Type()&os.ModeSymlink != 0 || !e.IsDir() || !validSkillName(e.Name()) {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names, nil
}

// buildSkillsZip packages one or more skill directories under skillDir into a zip
// archive whose entries live under "<skillName>/..." so the archive works both with
// POST /api/skills/upload and direct CLI unzip into skills/.
func buildSkillsZip(skillDir string, names []string) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	var totalBytes int64
	totalEntries := 0

	for _, name := range names {
		dirPath := filepath.Join(skillDir, name)
		err := filepath.WalkDir(dirPath, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.Type()&os.ModeSymlink != 0 {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			base := d.Name()
			if base == ".DS_Store" || base == "__MACOSX" {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			rel, err := filepath.Rel(dirPath, p)
			if err != nil {
				return err
			}
			if rel == "." {
				return nil
			}
			archiveRel := path.Join(name, filepath.ToSlash(rel))
			if d.IsDir() {
				sub, err := os.ReadDir(p)
				if err == nil && len(sub) == 0 {
					_, err = zw.Create(archiveRel + "/")
					return err
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if totalEntries++; totalEntries > maxSkillEntries {
				return fmt.Errorf("压缩包文件数量超出上限（最多 %d 个）", maxSkillEntries)
			}
			if info.Size() > maxSkillFileBytes {
				return fmt.Errorf("文件过大（单文件上限 %dMB）：%s", maxSkillFileBytes>>20, rel)
			}
			totalBytes += info.Size()
			if totalBytes > maxSkillTotalBytes {
				return fmt.Errorf("压缩包总大小超出上限（最多 %dMB）", maxSkillTotalBytes>>20)
			}
			fh, err := zip.FileInfoHeader(info)
			if err != nil {
				return err
			}
			fh.Name = archiveRel
			fh.Method = zip.Deflate
			w, err := zw.CreateHeader(fh)
			if err != nil {
				return err
			}
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(w, io.LimitReader(f, maxSkillFileBytes+1))
			closeErr := f.Close()
			if copyErr != nil {
				return copyErr
			}
			return closeErr
		})
		if err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeSkillsArchive(w http.ResponseWriter, skillDir string, names []string, archiveName string) {
	blob, err := buildSkillsZip(skillDir, names)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition",
		fmt.Sprintf("attachment; filename=%q; filename*=UTF-8''%s",
			asciiSkillZipFilename(archiveName), url.PathEscape(archiveName)))
	w.Header().Set("Content-Length", strconv.Itoa(len(blob)))
	w.WriteHeader(200)
	_, _ = w.Write(blob)
}
