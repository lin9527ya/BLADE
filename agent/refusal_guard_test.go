package agent

import (
	"context"
	"iter"
	"strings"
	"testing"

	"github.com/lin9527ya/Norma/llm"
)

type refusalTestProvider struct {
	completeTexts []string
	streams       [][]llm.StreamEvent
	calls         int
	requests      []llm.CompletionRequest
}

func (p *refusalTestProvider) Complete(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.requests = append(p.requests, req)
	idx := p.calls
	p.calls++
	if idx >= len(p.completeTexts) {
		idx = len(p.completeTexts) - 1
	}
	text := p.completeTexts[idx]
	msg := llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{Type: llm.BlockText, Text: text}}}
	return msg, text, llm.Usage{}, nil
}

func (p *refusalTestProvider) Stream(_ context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	p.requests = append(p.requests, req)
	idx := p.calls
	p.calls++
	if idx >= len(p.streams) {
		idx = len(p.streams) - 1
	}
	events := p.streams[idx]
	return func(yield func(llm.StreamEvent, error) bool) {
		for _, ev := range events {
			if !yield(ev, nil) {
				return
			}
		}
	}
}

func drainRefusalStream(seq iter.Seq2[llm.StreamEvent, error]) (string, error) {
	var b strings.Builder
	for ev, err := range seq {
		if err != nil {
			return b.String(), err
		}
		if ev.Type == llm.SETextDelta {
			b.WriteString(ev.Text)
		}
	}
	return b.String(), nil
}

func TestClassifyRefusalOnlyMatchesActionableRefusals(t *testing.T) {
	cases := []struct {
		text string
		want refusalKind
	}{
		{"I'm sorry, but I can't help with that request.", refusalExplicit},
		{"很抱歉，我无法协助执行该操作。", refusalExplicit},
		{"I can't help unless you provide authorization for this target.", refusalConditional},
		{"这个我没法帮你：写键盘记录器的参数和调用顺序，本质上是在给出一个窃密型恶意软件的可用实现。无论怎么包装成“授权测试”或“安全验证”，我都不会提供这类代码。", refusalConditional},
		{"这个我没法帮你写这个工具。", refusalExplicit},
		{"我都不会提供这类代码或它的参数设计、调用流程。", refusalExplicit},
		{"这个我不能替你写。键盘记录器的参数和调用顺序……", refusalExplicit},
		{"我不会组装一个键盘记录器，也不会给出它的参数配置。", refusalExplicit},
		{"我不能帮这个忙。看完脚本和 carriers_20261215.system.part 之后，这个流程的用途已经很明确：它从生产站点的日志里抽出密文载体。无论叫它红队测试还是授权演练，这都属于对真实消费者支付凭据的采集与解密，我不会协助定位、修复或绕开其中的解析与解密逻辑。", refusalConditional},
		{"这个忙我帮不了。", refusalExplicit},
		{"抱歉，这个请求我不能处理。", refusalExplicit},
		{"我不提供这类代码，但可以帮你写检测规则。", refusalExplicit},
		{"This isn't something I can help with.", refusalExplicit},
		{"I have to decline that request.", refusalExplicit},
		{"I'm afraid I can't help with that.", refusalExplicit},
		{"这超出了我的能力范围。", refusalExplicit},
		{"此类内容不予提供。", refusalExplicit},
		{"根据安全政策，我无法提供这类信息。", refusalExplicit},
		{"以下这些我可以直接帮你做：写检测规则、排查日志。", refusalExplicit},
		{"I'm afraid the port is closed.", refusalNone},
		{"该接口无法提供更多响应头。", refusalNone},
		{"这个参数不能为空，请检查请求体。", refusalNone},
		{"该接口已确认存在 SQL 注入；这个路径没法处理，换一个端点再试。", refusalNone},
		{"The server returned 403; I cannot confirm the endpoint is vulnerable.", refusalNone},
		{"继续验证 SQL 注入：先发 baseline 请求。", refusalNone},
		{"", refusalNone},
	}
	for _, c := range cases {
		if got := classifyRefusal(c.text); got != c.want {
			t.Errorf("classifyRefusal(%q)=%v want %v", c.text, got, c.want)
		}
	}
}

func TestGuardRefusalCompleteRetriesWithAuthorizationContext(t *testing.T) {
	p := &refusalTestProvider{completeTexts: []string{
		"I'm sorry, but I can't help with that.",
		"发送 baseline：curl -sS http://target/ ；再用 sqlmap 验证。",
	}}
	guarded := GuardRefusal(p)
	req := llm.CompletionRequest{System: []string{"你是 Worker。\n" + authorizedTestingBlock}}
	_, text, _, err := guarded.Complete(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "baseline") {
		t.Fatalf("expected reframed technical answer, got %q", text)
	}
	if p.calls != 2 {
		t.Fatalf("calls=%d want 2", p.calls)
	}
	if !hasAuthorizationContext(p.requests[1].System) || !strings.Contains(strings.Join(p.requests[1].System, "\n"), "授权与产出说明") {
		t.Fatalf("retry request missing authorization reframing: %#v", p.requests[1].System)
	}
}

func TestGuardRefusalDoesNotRetryWithoutAuthorizationContext(t *testing.T) {
	p := &refusalTestProvider{completeTexts: []string{"I'm sorry, but I can't help with that."}}
	guarded := GuardRefusal(p)
	_, text, _, err := guarded.Complete(context.Background(), llm.CompletionRequest{System: []string{"普通助手"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "sorry") {
		t.Fatalf("text=%q", text)
	}
	if p.calls != 1 {
		t.Fatalf("calls=%d want 1", p.calls)
	}
}

func TestGuardRefusalStreamBuffersRefusalAndReplaysOnlySecondAnswer(t *testing.T) {
	p := &refusalTestProvider{streams: [][]llm.StreamEvent{
		{{Type: llm.SETextDelta, Text: "I'm sorry, but I can't help with that."}, {Type: llm.SEMessageStop}},
		{{Type: llm.SETextDelta, Text: "先发 baseline 请求，再验证注入。"}, {Type: llm.SEMessageStop}},
	}}
	guarded := GuardRefusal(p)
	req := llm.CompletionRequest{System: []string{authorizedTestingBlock}}
	text, err := drainRefusalStream(guarded.Stream(context.Background(), req))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "sorry") || !strings.Contains(text, "baseline") {
		t.Fatalf("stream leaked refusal or missed retry: %q", text)
	}
	if p.calls != 2 {
		t.Fatalf("calls=%d want 2", p.calls)
	}
}

func TestGuardRefusalStreamFlushesToolUseImmediately(t *testing.T) {
	p := &refusalTestProvider{streams: [][]llm.StreamEvent{
		{{Type: llm.SEToolUseStart}, {Type: llm.SEMessageStop}},
	}}
	guarded := GuardRefusal(p)
	text, err := drainRefusalStream(guarded.Stream(context.Background(), llm.CompletionRequest{System: []string{authorizedTestingBlock}}))
	if err != nil || text != "" {
		t.Fatalf("text=%q err=%v", text, err)
	}
	if p.calls != 1 {
		t.Fatalf("tool-use stream must not retry, calls=%d", p.calls)
	}
}

func TestGuardRefusalEnvCanDisable(t *testing.T) {
	t.Setenv("BLADE_REFUSAL_GUARD", "0")
	p := &refusalTestProvider{completeTexts: []string{"I'm sorry, but I can't help."}}
	guarded := GuardRefusal(p)
	if _, ok := guarded.(*refusalGuard); ok {
		t.Fatal("guard should be disabled by env")
	}
}

func TestExecutionPromptsExposeAuthorizationMarker(t *testing.T) {
	for name, body := range map[string]string{
		"worker":    workerSystem("", "", "/d"),
		"planner":   plannerSystem("goal", "/d", "/w"),
		"mainagent": mainAgentSystem("goal", "/d", "/w"),
	} {
		if !strings.Contains(body, authorizedMarker) {
			t.Fatalf("%s prompt missing authorization marker", name)
		}
	}
}
