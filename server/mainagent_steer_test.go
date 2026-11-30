package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lin9527ya/Norma/llm"
	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
)

func setupMainChatServer(t *testing.T, prov *plannerChatTestProvider) (*Server, *Task, context.CancelFunc) {
	t.Helper()
	s, task, _, cancel := setupPlannerChatServer(t, prov, 6, true)
	s.chatRuns = chatState{
		busy:        map[string]bool{},
		cancel:      map[string]context.CancelCauseFunc{},
		done:        map[string]chan struct{}{},
		deletingSeg: map[mainSegKey]bool{},
		meta:        map[string]chatRunMeta{},
		steer:       map[string][]string{},
	}
	s.agents = agentState{bundles: map[string]*taskAgentBundle{}}
	s.providers = providerState{
		byProfile: map[int64]*provEntry{},
		limiters:  map[int64]*agent.RequestLimiter{},
		health:    newLLMHealthRegistry(s.m.pg, &s.m.bgWG),
	}
	bundle := s.agentsForTask(task)
	bundle.main.SetNonStreaming(func() bool { return true })
	return s, task, cancel
}

func postTaskChatHTTP(s *Server, taskID, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/chat?task="+taskID, strings.NewReader(body))
	w := httptest.NewRecorder()
	s.chat(w, r)
	return w
}

func getTaskChatStatusHTTP(s *Server, taskID string) (int, map[string]any) {
	r := httptest.NewRequest(http.MethodGet, "/api/tasks/"+taskID+"/chat/status", nil)
	r.SetPathValue("id", taskID)
	w := httptest.NewRecorder()
	s.taskChatStatus(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func stopTaskChatHTTP(s *Server, taskID string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/tasks/"+taskID+"/chat/stop", nil)
	r.SetPathValue("id", taskID)
	w := httptest.NewRecorder()
	s.stopChat(w, r)
	return w
}

func waitTaskChatIdle(t *testing.T, s *Server, taskID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		code, st := getTaskChatStatusHTTP(s, taskID)
		if code == http.StatusOK {
			if running, _ := st["running"].(bool); !running {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("mainagent turn did not return to idle in time")
}

func TestServerMainAgentLiveSteerStopAndResidualRecovery(t *testing.T) {
	t.Run("mid-turn steer delivered while running and cross-seg rejected", func(t *testing.T) {
		call1Started := make(chan struct{})
		allowCall1 := make(chan struct{})
		call2Req := make(chan llm.CompletionRequest, 1)

		prov := &plannerChatTestProvider{
			complete: func(ctx context.Context, idx int, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
				if idx == 0 {
					close(call1Started)
					select {
					case <-allowCall1:
					case <-ctx.Done():
						return llm.Message{}, "", llm.Usage{}, ctx.Err()
					}
					return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("初步观察结束。")}}, "end_turn", llm.Usage{}, nil
				}
				select {
				case call2Req <- req:
				default:
				}
				return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("已按引导聚焦 /admin。")}}, "end_turn", llm.Usage{}, nil
			},
		}
		s, task, _ := setupMainChatServer(t, prov)

		w1 := postTaskChatHTTP(s, task.ID, `{"message":"帮我查看当前情况","seg":0}`)
		if w1.Code != http.StatusAccepted {
			t.Fatalf("initial POST /chat status=%d body=%s", w1.Code, w1.Body.String())
		}
		<-call1Started

		code, st := getTaskChatStatusHTTP(s, task.ID)
		if code != http.StatusOK || st["running"] != true || st["steerable"] != true {
			t.Fatalf("unexpected running chat status code=%d body=%+v", code, st)
		}

		if _, err := task.Store.NewMainSession(); err != nil {
			t.Fatal(err)
		}
		wCross := postTaskChatHTTP(s, task.ID, `{"message":"切另一段发消息","seg":1}`)
		if wCross.Code != http.StatusConflict {
			t.Fatalf("cross-segment send should return 409, got %d: %s", wCross.Code, wCross.Body.String())
		}

		wSteer := postTaskChatHTTP(s, task.ID, `{"message":"别停，继续深入看 /admin 鉴权","seg":0}`)
		if wSteer.Code != http.StatusAccepted {
			t.Fatalf("live steer POST /chat status=%d body=%s", wSteer.Code, wSteer.Body.String())
		}
		var steerResp map[string]any
		if err := json.Unmarshal(wSteer.Body.Bytes(), &steerResp); err != nil {
			t.Fatal(err)
		}
		if steerResp["steered"] != true || steerResp["mode"] != "steered" {
			t.Fatalf("unexpected steer response: %+v", steerResp)
		}

		close(allowCall1)
		select {
		case req2 := <-call2Req:
			if !reqHasSubstring(req2, "【操作者实时对话提示】别停，继续深入看 /admin 鉴权") {
				t.Fatalf("second turn did not receive mid-run mainagent steer")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for steered continuation call")
		}
		waitTaskChatIdle(t, s, task.ID)

		acts, _, err := task.Store.ActivityPage(db.ActivitySessionFilter{Worker: "mainagent"}, 0, 50)
		if err != nil {
			t.Fatal(err)
		}
		var sawInitial, sawSteer, sawReply bool
		for _, a := range acts {
			if a.Kind == "user" && strings.Contains(a.Summary, "帮我查看当前情况") {
				sawInitial = true
			}
			if a.Kind == "user" && strings.Contains(a.Summary, "别停，继续深入看 /admin 鉴权") {
				sawSteer = true
			}
			if a.Kind == "result" && strings.Contains(a.Summary, "已按引导聚焦 /admin") {
				sawReply = true
			}
		}
		if !sawInitial || !sawSteer || !sawReply {
			t.Fatalf("expected persisted initial+steer+reply activities: initial=%v steer=%v reply=%v acts=%+v", sawInitial, sawSteer, sawReply, acts)
		}
	})

	t.Run("stop cancels active run and clears pending steer", func(t *testing.T) {
		started := make(chan struct{})
		prov := &plannerChatTestProvider{
			complete: func(ctx context.Context, _ int, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
				select {
				case <-started:
				default:
					close(started)
				}
				<-ctx.Done()
				return llm.Message{}, "", llm.Usage{}, ctx.Err()
			},
		}
		s, task, _ := setupMainChatServer(t, prov)

		w1 := postTaskChatHTTP(s, task.ID, `{"message":"开始长执行","seg":0}`)
		if w1.Code != http.StatusAccepted {
			t.Fatalf("POST /chat status=%d body=%s", w1.Code, w1.Body.String())
		}
		<-started

		wSteer := postTaskChatHTTP(s, task.ID, `{"message":"排队引导","seg":0}`)
		if wSteer.Code != http.StatusAccepted {
			t.Fatalf("steer POST /chat status=%d body=%s", wSteer.Code, wSteer.Body.String())
		}

		wStop := stopTaskChatHTTP(s, task.ID)
		if wStop.Code != http.StatusOK {
			t.Fatalf("stopChat status=%d body=%s", wStop.Code, wStop.Body.String())
		}
		waitTaskChatIdle(t, s, task.ID)

		_, st := getTaskChatStatusHTTP(s, task.ID)
		if q, _ := st["queued"].(float64); q != 0 {
			t.Fatalf("stop must clear queued steers, status=%+v", st)
		}
	})

	t.Run("claimLeftoverMainSteerOrFinish atomically keeps busy on leftover", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		s := &Server{
			engine: NewEngine(nil),
			chatRuns: chatState{
				busy:   map[string]bool{"77": true},
				cancel: map[string]context.CancelCauseFunc{"77": cancel},
				meta:   map[string]chatRunMeta{"77": {seg: 0, steerable: true}},
				steer:  map[string][]string{"77": {"末尾补充指令"}},
			},
		}
		leftover, finished := s.claimLeftoverMainSteerOrFinish("77", ctx, cancel, false)
		if finished || len(leftover) != 1 || leftover[0] != "末尾补充指令" {
			t.Fatalf("expected leftover claim without finishing: leftover=%v finished=%v", leftover, finished)
		}
		if !s.chatRuns.busy["77"] {
			t.Fatal("busy flag must stay true when leftover steer is claimed")
		}
		leftover, finished = s.claimLeftoverMainSteerOrFinish("77", ctx, cancel, false)
		if !finished || len(leftover) != 0 {
			t.Fatalf("expected clean finish when no steer left: leftover=%v finished=%v", leftover, finished)
		}
		if s.chatRuns.busy["77"] {
			t.Fatal("busy flag must clear after finish")
		}
	})
}
