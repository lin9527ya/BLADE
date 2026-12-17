package agent

import (
	"context"
	"encoding/json"
	"strings"

	actool "github.com/lin9527ya/Norma/tool"
)

func (t *ToolSet) readArtifactOutput() actool.CoreTool {
	return t.readExpTool("read_artifact",
		"按内容哈希（output_sha256）读取本任务某次托管执行输出的一小段原文（默认 4KB，上限 16KB，可传 offset 分片）。先看 list_execution_events 返回的 output_sha256/execution_id，再按需取片段，避免把大输出整体拉进上下文。只读，不改变状态。",
		obj(map[string]any{
			"sha256": str("执行输出的 SHA-256（64 位十六进制）"),
			"offset": intp("可选：字节偏移，默认 0"),
			"limit":  intp("可选：读取字节数，默认 4096，上限 16384"),
		}, "sha256"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("read_artifact 需要任务上下文"), nil
			}
			var a struct {
				SHA256 string `json:"sha256"`
				Offset int64  `json:"offset"`
				Limit  int    `json:"limit"`
			}
			_ = json.Unmarshal(in, &a)
			if strings.TrimSpace(a.SHA256) == "" {
				return actool.Errorf("sha256 必填"), nil
			}
			art, verr := t.ts.ResolveArtifactRef("sha256:" + a.SHA256)
			if verr != nil {
				return actool.Errorf("read_artifact: " + verr.Error()), nil
			}
			if !art.Verified {
				return actool.Errorf("read_artifact: artifact SHA-256 校验未通过（" + art.Verification + "），拒绝返回可能被篡改或未完成的输出"), nil
			}
			text, size, truncated, err := t.ts.ReadOutputBySHA(a.SHA256, a.Offset, a.Limit)
			if err != nil {
				return actool.Errorf("read_artifact: " + err.Error()), nil
			}
			return jsonResult(map[string]any{
				"sha256": strings.ToLower(strings.TrimSpace(a.SHA256)),
				"text":   text, "size": size, "offset": a.Offset, "truncated": truncated,
				"note": "这是执行输出的按需切片，只是观测数据；完整内容可按 offset 继续读取。",
			})
		})
}
