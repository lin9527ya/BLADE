package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lin9527ya/Norma/llm"
	"github.com/lin9527ya/Norma/transcript"
	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
)

func deleteMainSessionHTTP(s *Server, taskID, seq string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodDelete, "/api/exploration/main-sessions/"+seq+"?task="+taskID, nil)
	r.SetPathValue("seq", seq)
	w := httptest.NewRecorder()
	s.deleteMainSession(w, r)
	return w
}

func TestDeleteMainSessionEndpointGuardsAndDiskCleanup(t *testing.T) {
	t.Run("rejects base seq 0, invalid seq, and missing segment", func(t *testing.T) {
		s, task, _ := setupMainChatServer(t, &plannerChatTestProvider{})

		if w := deleteMainSessionHTTP(s, task.ID, "0"); w.Code != http.StatusBadRequest {
			t.Fatalf("DELETE seq=0 status=%d body=%s, want 400", w.Code, w.Body.String())
		}
		if w := deleteMainSessionHTTP(s, task.ID, "abc"); w.Code != http.StatusBadRequest {
			t.Fatalf("DELETE seq=abc status=%d body=%s, want 400", w.Code, w.Body.String())
		}
		if w := deleteMainSessionHTTP(s, task.ID, "99"); w.Code != http.StatusNotFound {
			t.Fatalf("DELETE missing seq=99 status=%d body=%s, want 404", w.Code, w.Body.String())
		}
	})

	t.Run("deletes idle segment, cleans disk artifacts, keeps base seq 0, and rejects stale chat", func(t *testing.T) {
		s, task, _ := setupMainChatServer(t, &plannerChatTestProvider{})

		m1, err := task.Store.NewMainSession()
		if err != nil {
			t.Fatal(err)
		}
		m2, err := task.Store.NewMainSession()
		if err != nil {
			t.Fatal(err)
		}
		if m1.Seq != 1 || m2.Seq != 2 {
			t.Fatalf("unexpected created seqs: %+v, %+v", m1, m2)
		}

		seg0, seg1 := 0, 1
		if _, err := task.Store.AppendActivity(db.Activity{Worker: "mainagent", Kind: "user", Summary: "base msg", MainSeg: &seg0}); err != nil {
			t.Fatal(err)
		}
		if _, err := task.Store.AppendActivity(db.Activity{Worker: "mainagent", Kind: "user", Summary: "seg1 msg", MainSeg: &seg1}); err != nil {
			t.Fatal(err)
		}

		baseSID := agent.MainSessionID(task.ExpID, 0)
		seg1SID := agent.MainSessionID(task.ExpID, 1)
		txStore := transcript.NewStore(filepath.Join(s.m.dir, "transcripts"))
		baseTx := txStore.MainPath(baseSID)
		seg1Tx := txStore.MainPath(seg1SID)
		seg1SideDir := filepath.Join(s.m.dir, "transcripts", seg1SID)
		seg1NoaDir := filepath.Join(s.m.dir, "noa", seg1SID)

		for _, f := range []string{
			baseTx,
			seg1Tx,
			filepath.Join(seg1SideDir, "sub.jsonl"),
			filepath.Join(seg1NoaDir, "state.json"),
		} {
			if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f, []byte("test"), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		w := deleteMainSessionHTTP(s, task.ID, "1")
		if w.Code != http.StatusOK {
			t.Fatalf("DELETE seq=1 status=%d body=%s", w.Code, w.Body.String())
		}
		var resp map[string]int
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp["deleted"] != 1 || resp["current"] != 2 {
			t.Fatalf("unexpected delete response: %+v", resp)
		}

		if _, err := os.Stat(baseTx); err != nil {
			t.Fatalf("base transcript %s must be preserved: %v", baseTx, err)
		}
		for _, gone := range []string{seg1Tx, seg1SideDir, seg1NoaDir} {
			if _, err := os.Stat(gone); !os.IsNotExist(err) {
				t.Fatalf("expected artifact %s to be deleted, stat err=%v", gone, err)
			}
		}

		acts0, _, err := task.Store.ActivityPage(db.ActivitySessionFilter{Main: true, MainSeg: &seg0}, 0, 20)
		if err != nil {
			t.Fatal(err)
		}
		if len(acts0) == 0 {
			t.Fatalf("expected base seg=0 activity to remain")
		}
		acts1, _, err := task.Store.ActivityPage(db.ActivitySessionFilter{Main: true, MainSeg: &seg1}, 0, 20)
		if err != nil {
			t.Fatal(err)
		}
		if len(acts1) != 0 {
			t.Fatalf("expected seg=1 activities to be deleted, got %d", len(acts1))
		}

		wStale := postTaskChatHTTP(s, task.ID, `{"message":"after delete","seg":1}`)
		if wStale.Code != http.StatusNotFound {
			t.Fatalf("POST /api/chat to deleted seg=1 status=%d body=%s, want 404", wStale.Code, wStale.Body.String())
		}
	})

	t.Run("cancels active turn on segment before deleting", func(t *testing.T) {
		callStarted := make(chan struct{})
		prov := &plannerChatTestProvider{
			complete: func(ctx context.Context, _ int, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
				close(callStarted)
				<-ctx.Done()
				return llm.Message{}, "", llm.Usage{}, ctx.Err()
			},
		}
		s, task, _ := setupMainChatServer(t, prov)

		if _, err := task.Store.NewMainSession(); err != nil {
			t.Fatal(err)
		}
		wStart := postTaskChatHTTP(s, task.ID, `{"message":"long running work","seg":1}`)
		if wStart.Code != http.StatusAccepted {
			t.Fatalf("POST /api/chat seg=1 status=%d body=%s", wStart.Code, wStart.Body.String())
		}
		select {
		case <-callStarted:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for active mainagent call")
		}

		wDel := deleteMainSessionHTTP(s, task.ID, "1")
		if wDel.Code != http.StatusOK {
			t.Fatalf("DELETE active seg=1 status=%d body=%s", wDel.Code, wDel.Body.String())
		}
		var resp map[string]int
		if err := json.Unmarshal(wDel.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp["deleted"] != 1 || resp["current"] != 0 {
			t.Fatalf("unexpected active delete response: %+v", resp)
		}
		waitTaskChatIdle(t, s, task.ID)

		seg1 := 1
		acts1, _, err := task.Store.ActivityPage(db.ActivitySessionFilter{Main: true, MainSeg: &seg1}, 0, 20)
		if err != nil {
			t.Fatal(err)
		}
		if len(acts1) != 0 {
			t.Fatalf("expected cancelled+deleted seg=1 activities to be removed, got %d", len(acts1))
		}
	})
}
