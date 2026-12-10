package report

import (
	"strings"
	"testing"
	"time"

	"github.com/lin9527ya/blade/db"
)

func TestMarkdownGoalsSection(t *testing.T) {
	md := Markdown(Input{
		Title: "t", Goal: "g", GeneratedAt: time.Unix(0, 0),
		Goals: []GoalNote{
			{Text: "拿到后台权限", State: "met", VulnClass: "authz"},
			{Text: "读取指定数据", State: "open"},
			{Text: "清理遗留物", State: "abandoned"},
		},
	})
	for _, want := range []string{
		"## 目标达成情况",
		"**1/3** 已达成",
		"**1** 个已放弃",
		"1. [已达成] 拿到后台权限（authz）",
		"2. [未达成] 读取指定数据",
		"3. [已放弃] 清理遗留物",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("report missing %q:\n%s", want, md)
		}
	}
}

func TestMarkdownGoalsProofReviewTruth(t *testing.T) {
	md := Markdown(Input{
		Title: "t", Goal: "g", GeneratedAt: time.Unix(0, 0),
		Goals: []GoalNote{
			{Text: "目标 A", State: "met", Proof: &db.GoalProofSummary{Total: 2, NeedsReview: 1, HistoryUnknown: 1}},
			{Text: "目标 B", State: "met", Proof: &db.GoalProofSummary{}},
			{Text: "目标 C", State: "open"},
		},
	})
	for _, want := range []string{
		"目标“已达成”表示已按验收条件标记",
		"1. [已达成 · 1 条证明待复核，1 条证明历史版本未知] 目标 A",
		"2. [已达成 · 缺少可核对证明] 目标 B",
		"3. [未达成] 目标 C",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("report missing %q:\n%s", want, md)
		}
	}
}
