package agent

import (
	"context"
	"encoding/json"
	"iter"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lin9527ya/Norma/llm"
	"github.com/lin9527ya/Norma/transcript"
	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/guard"
)

type mainSteerTestProvider struct {
	mu    sync.Mutex
	calls int
	steps []func(callIdx int, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error)
}

func (p *mainSteerTestProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {}
}

func (p *mainSteerTestProvider) Complete(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.mu.Lock()
	idx := p.calls
	p.calls++
	var fn func(int, llm.CompletionRequest) (llm.Message, string, llm.Usage, error)
	if idx < len(p.steps) {
		fn = p.steps[idx]
	}
	p.mu.Unlock()
	if fn != nil {
		return fn(idx, req)
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("done")}}, "end_turn", llm.Usage{}, nil
}

func mainReqHasText(req llm.CompletionRequest, sub string) bool {
	for _, m := range req.Messages {
		if strings.Contains(m.Text(), sub) {
			return true
		}
		for _, b := range m.Content {
			if strings.Contains(b.Text, sub) {
				return true
			}
			for _, nested := range b.Content {
				if strings.Contains(nested.Text, sub) {
					return true
				}
			}
		}
	}
	return false
}

func TestMainAgentHumanSteerPreToolUseAndStopHooks(t *testing.T) {
	mUnit := NewMainAgent(nil, "test-model", "", nil, 0, 0)
	if mUnit.hasHumanSteerHook() {
		t.Fatal("nil steer drain should report hasHumanSteerHook=false")
	}
	mUnit.SetHumanSteerDrain(func(int64) (string, bool) { return "", false })
	if !mUnit.hasHumanSteerHook() {
		t.Fatal("wired steer drain should report hasHumanSteerHook=true")
	}
	mUnit.SetGuard(guard.New())
	if mUnit.guardHooks() == nil {
		t.Fatal("guardHooks must remain non-nil with steer configured")
	}

	t.Run("stop hook injects mid-run mainagent guidance", func(t *testing.T) {
		d := testDB(t)
		defer d.Close()
		task, err := d.CreateTaskWithOptions("main steer stop", "排查目标", db.TaskCreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer d.DeleteTask(task.ID)
		ts := d.Exploration(task.ExplorationID)

		var qMu sync.Mutex
		var q []string
		prov := &mainSteerTestProvider{}
		prov.steps = []func(int, llm.CompletionRequest) (llm.Message, string, llm.Usage, error){
			func(int, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
				qMu.Lock()
				q = append(q, "先别结束，改为重点关注 /admin 鉴权")
				qMu.Unlock()
				return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("准备收尾")}}, "end_turn", llm.Usage{}, nil
			},
			func(_ int, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
				if !mainReqHasText(req, "【操作者实时对话提示】先别结束，改为重点关注 /admin 鉴权") {
					t.Fatalf("turn 2 did not receive mainagent Stop-hook steer message")
				}
				return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("收到，已转向 /admin 鉴权方向。")}}, "end_turn", llm.Usage{}, nil
			},
		}

		tx := transcript.NewStore(filepath.Join(t.TempDir(), "transcripts"))
		ma := NewMainAgent(prov, "test-model", t.TempDir(), tx, 0, 6)
		ma.SetNonStreaming(func() bool { return true })
		ma.SetHumanSteerDrain(func(gotTaskID int64) (string, bool) {
			if gotTaskID != task.ID {
				return "", false
			}
			qMu.Lock()
			defer qMu.Unlock()
			if len(q) == 0 {
				return "", false
			}
			msg := q[0]
			q = q[1:]
			return msg, true
		})

		reply, err := ma.Chat(t.Context(), task.ID, 0, d.Assets(), ts, "排查目标", "看下当前进展", nil, nil, nil, nil, nil)
		if err != nil {
			t.Fatalf("Chat: %v", err)
		}
		if prov.calls != 2 || !strings.Contains(reply, "/admin") {
			t.Fatalf("calls=%d reply=%q, want 2 calls reflecting steered direction", prov.calls, reply)
		}
	})

	t.Run("pre-tool-use blocks next tool call and feeds steer", func(t *testing.T) {
		d := testDB(t)
		defer d.Close()
		task, err := d.CreateTaskWithOptions("main steer pretool", "排查目标", db.TaskCreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer d.DeleteTask(task.ID)
		ts := d.Exploration(task.ExplorationID)

		var qMu sync.Mutex
		var q []string
		hintInput, _ := json.Marshal(map[string]any{"text": "旧方向提示"})
		prov := &mainSteerTestProvider{}
		prov.steps = []func(int, llm.CompletionRequest) (llm.Message, string, llm.Usage, error){
			func(int, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
				qMu.Lock()
				q = append(q, "停用旧方向，先加高优意图测 /api/v2")
				qMu.Unlock()
				return llm.Message{
					Role: llm.RoleAssistant,
					Content: []llm.ContentBlock{{
						Type:  llm.BlockToolUse,
						ID:    "tool-1",
						Name:  "add_hint",
						Input: hintInput,
					}},
				}, "tool_use", llm.Usage{}, nil
			},
			func(_ int, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
				if !mainReqHasText(req, "【操作者实时对话提示】停用旧方向，先加高优意图测 /api/v2") {
					t.Fatalf("turn 2 did not receive PreToolUse steer block message")
				}
				return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("明白，已跳过 add_hint。")}}, "end_turn", llm.Usage{}, nil
			},
		}

		tx := transcript.NewStore(filepath.Join(t.TempDir(), "transcripts"))
		ma := NewMainAgent(prov, "test-model", t.TempDir(), tx, 0, 6)
		ma.SetNonStreaming(func() bool { return true })
		ma.SetHumanSteerDrain(func(gotTaskID int64) (string, bool) {
			if gotTaskID != task.ID {
				return "", false
			}
			qMu.Lock()
			defer qMu.Unlock()
			if len(q) == 0 {
				return "", false
			}
			msg := q[0]
			q = q[1:]
			return msg, true
		})

		reply, err := ma.Chat(t.Context(), task.ID, 0, d.Assets(), ts, "排查目标", "继续", nil, nil, nil, nil, nil)
		if err != nil {
			t.Fatalf("Chat: %v", err)
		}
		if prov.calls != 2 || !strings.Contains(reply, "已跳过") {
			t.Fatalf("calls=%d reply=%q, want 2 calls after PreToolUse block", prov.calls, reply)
		}
		hints, err := ts.ListByKind(db.KindHint, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(hints) != 0 {
			t.Fatalf("blocked add_hint should not have written hint, got %+v", hints)
		}
	})
}
