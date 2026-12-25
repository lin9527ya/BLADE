package agent

import (
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
)

// 触发器必须把「终态」和「退回续跑」讲清楚：no_output 与 done 对下一轮的含义完全
// 相反；requeued 更不是完成——旧版对执行观察者发 done，planner 会去取一个并不存在
// 的输出结论。
func TestRenderTriggersCarriesTerminalState(t *testing.T) {
	_, ts, intent := newToolWorker(t)

	got := renderTriggers(ts, []TriggerEvent{{Kind: "done", IntentID: intent, State: "no_output"}})
	if !strings.Contains(got, "no_output") || !strings.Contains(got, "没有写回任何产出") {
		t.Fatalf("no_output 应明确提示不要当成已覆盖：%s", got)
	}
	if strings.Contains(got, "输出结论") {
		t.Fatalf("no_output 不应让 planner 去取输出结论：%s", got)
	}

	got = renderTriggers(ts, []TriggerEvent{{Kind: "done", IntentID: intent, State: "negative"}})
	if !strings.Contains(got, "negative") || !strings.Contains(got, "否定结论") {
		t.Fatalf("negative 应带终态标签：%s", got)
	}

	got = renderTriggers(ts, []TriggerEvent{{Kind: "requeued", IntentID: intent, Detail: "租约到期"}})
	if !strings.Contains(got, "退回 open") || !strings.Contains(got, "租约到期") {
		t.Fatalf("requeued 应说明退回续跑及原因：%s", got)
	}
	if strings.Contains(got, "worker 结束") {
		t.Fatalf("requeued 不能被写成已结束：%s", got)
	}

	got = renderTriggers(ts, []TriggerEvent{{Kind: "done", IntentID: intent, State: "stopped"}})
	if !strings.Contains(got, "被终止") {
		t.Fatalf("stopped 应带中文标签：%s", got)
	}
}

func TestRenderTriggersBatchesAndCapsOutput(t *testing.T) {
	_, ts, _ := newToolWorker(t)
	evs := []TriggerEvent{
		{Kind: "facts_batch", Count: 7, Summary: "端口开放"},
		{Kind: "assets_batch", Count: 3, Summary: "新增子域"},
	}
	out := renderTriggers(ts, evs)
	if !strings.Contains(out, "7 条普通事实") || !strings.Contains(out, "3 次批量") {
		t.Fatalf("batch triggers not rendered: %s", out)
	}
	many := make([]TriggerEvent, 0, 30)
	for i := 0; i < 30; i++ {
		many = append(many, TriggerEvent{Kind: "triggers_dropped", Count: 1})
	}
	out = renderTriggers(ts, many)
	if !strings.Contains(out, "另有 6 条较早触发未展开") {
		t.Fatalf("render cap missing: %s", out)
	}
}

func TestRenderTriggersMidRunCheckAdvisory(t *testing.T) {
	if p := TriggerPriority("midrun_check"); p != 2 {
		t.Fatalf("expected midrun_check priority=2, got %d", p)
	}
	got := renderTriggers(new(db.ExplorationStore), []TriggerEvent{{
		Kind:     "midrun_check",
		IntentID: 42,
		Count:    14,
		Summary:  "深度验证 JWT 签名绕过",
	}})
	for _, want := range []string{
		"运行中意图抽检建议",
		"意图 #42",
		"14 次工具调用",
		"get_worker_output(intent_id=42)",
		"steer_work",
		"kill_work",
		"深度验证 JWT 签名绕过",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("midrun_check render missing %q: %s", want, got)
		}
	}
}
