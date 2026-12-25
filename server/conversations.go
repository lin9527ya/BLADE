package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lin9527ya/Norma/llm"
	"github.com/lin9527ya/Norma/transcript"
	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/intercept"
	"github.com/lin9527ya/blade/llmpool"
	"github.com/lin9527ya/blade/llmrec"
	"github.com/lin9527ya/blade/sidequestion"
)

const (
	maxConversationRequestBytes  = 64 << 10
	maxConversationAgentKeyRunes = 120
	maxConversationTitleRunes    = 200
)

func decodeConversationRequest(w http.ResponseWriter, r *http.Request, value any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxConversationRequestBytes)
	if err := decode(r, value); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, "请求正文过大")
		} else {
			writeErr(w, http.StatusBadRequest, err.Error())
		}
		return false
	}
	return true
}

// ---------- conversations (chat page) ----------
//
// A conversation is a ChatGPT-style thread bound to an agent key, independent of
// the pentest task graph. Turns run on ChatAgent; steps persist to
// conversation_activities and the browser POLLS ?since=cursor for live updates
// (no per-conversation SSE broadcaster needed).

type conversationListItem struct {
	*db.Conversation
	Running bool `json:"running"`
}

// pgListConversations 列出对话。带 offset/limit 时走服务端分页（侧栏只取需要的
// 一段，不再每次轮询拉全量）；不带时保持原全量行为（其它内部调用/兼容）。
func (s *Server) pgListConversations(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	q := r.URL.Query()
	paginated := q.Has("offset") || q.Has("limit")
	var cs []*db.Conversation
	var err error
	if paginated {
		offset := atoiDefault(q.Get("offset"), 0)
		if offset < 0 {
			offset = 0
		}
		limit := atoiDefault(q.Get("limit"), 100)
		if limit < 1 {
			limit = 100
		}
		if limit > 500 {
			limit = 500
		}
		cs, err = pg.ListConversationsPageContext(r.Context(), strings.TrimSpace(q.Get("agent")), offset, limit)
	} else {
		cs, err = pg.ListConversations()
	}
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	items := s.conversationItems(cs)
	if !paginated {
		writeJSONETag(w, r, 200, map[string]any{"conversations": items})
		return
	}
	agent := strings.TrimSpace(q.Get("agent"))
	total, terr := pg.CountConversations(agent)
	if terr != nil {
		log.Printf("[conversations] 总数读取失败：%v", terr)
		total = len(items)
	}
	// 每个 agent 的对话数供侧栏筛选项显示；读取失败只影响标签上的计数。
	counts, cerr := pg.CountConversationsByAgent()
	if cerr != nil {
		log.Printf("[conversations] 分 agent 计数读取失败：%v", cerr)
		counts = map[string]int{}
	}
	writeJSONETag(w, r, 200, map[string]any{
		"conversations": items,
		"total":         total,
		"agent_counts":  counts,
	})
}

// conversationItems adds the live "running" flag to each row.
func (s *Server) conversationItems(cs []*db.Conversation) []conversationListItem {
	items := make([]conversationListItem, 0, len(cs))
	s.chatRuns.mu.Lock()
	for _, c := range cs {
		items = append(items, conversationListItem{Conversation: c, Running: s.chatRuns.busy[s.convBusyKey(c.ID)]})
	}
	s.chatRuns.mu.Unlock()
	return items
}

// pgGetConversation 返回单个对话。侧栏分页后，深链接 ?c=<id> 指向的对话可能不在
// 已加载的窗口里，前端用它单独取一次，避免打开空白会话。
func (s *Server) pgGetConversation(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, "invalid conversation id")
		return
	}
	c, err := pg.GetConversation(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if c == nil {
		writeErr(w, 404, "conversation not found")
		return
	}
	s.chatRuns.mu.Lock()
	running := s.chatRuns.busy[s.convBusyKey(c.ID)]
	s.chatRuns.mu.Unlock()
	writeJSON(w, 200, conversationListItem{Conversation: c, Running: running})
}

// pgConversationTokensByModel returns per-model token usage and USD cost for one
// standalone conversation, sourced from the always-on llm_usage ledger.
func (s *Server) pgConversationTokensByModel(w http.ResponseWriter, r *http.Request) {
	pg, c, ok := s.convByID(w, r)
	if !ok {
		return
	}
	models, err := pg.ConversationTokensByModel(c.ID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"models": models})
}

func (s *Server) pgCreateConversation(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req struct {
		AgentKey     string `json:"agent_key"`
		Title        string `json:"title"`
		LLMProfileID *int64 `json:"llm_profile_id"`
	}
	if !decodeConversationRequest(w, r, &req) {
		return
	}
	req.AgentKey = strings.TrimSpace(req.AgentKey)
	if req.AgentKey == "" {
		writeErr(w, 400, "agent_key 不能为空")
		return
	}
	if utf8.RuneCountInString(req.AgentKey) > maxConversationAgentKeyRunes {
		writeErr(w, 400, fmt.Sprintf("agent_key 最多 %d 个字符", maxConversationAgentKeyRunes))
		return
	}
	a, err := pg.GetAgentByKey(req.AgentKey)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if a == nil {
		writeErr(w, 404, "agent 不存在")
		return
	}
	if req.LLMProfileID != nil {
		if _, ok := s.loadProfileConfig(*req.LLMProfileID); !ok {
			writeErr(w, 400, "指定的 LLM 配置不存在或未设置 API Key")
			return
		}
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "新对话"
	}
	if utf8.RuneCountInString(title) > maxConversationTitleRunes {
		writeErr(w, 400, fmt.Sprintf("标题最多 %d 个字符", maxConversationTitleRunes))
		return
	}
	c, err := pg.CreateConversation(req.AgentKey, title, req.LLMProfileID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, c)
}

func (s *Server) pgUpdateConversation(w http.ResponseWriter, r *http.Request) {
	pg, c, ok := s.convByID(w, r)
	if !ok {
		return
	}
	var req struct {
		LLMProfileID *int64 `json:"llm_profile_id"` // null clears the override
	}
	if !decodeConversationRequest(w, r, &req) {
		return
	}
	if req.LLMProfileID != nil {
		if _, ok := s.loadProfileConfig(*req.LLMProfileID); !ok {
			writeErr(w, 400, "指定的 LLM 配置不存在或未设置 API Key")
			return
		}
	}
	if err := pg.UpdateConversationProfile(c.ID, req.LLMProfileID); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// convByID resolves the {id} path value to a conversation (404 if absent).
func (s *Server) convByID(w http.ResponseWriter, r *http.Request) (*db.DB, *db.Conversation, bool) {
	pg := s.pg(w)
	if pg == nil {
		return nil, nil, false
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "bad conversation id")
		return nil, nil, false
	}
	c, err := pg.GetConversation(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return nil, nil, false
	}
	if c == nil {
		writeErr(w, 404, "conversation not found")
		return nil, nil, false
	}
	return pg, c, true
}

func (s *Server) pgRenameConversation(w http.ResponseWriter, r *http.Request) {
	pg, c, ok := s.convByID(w, r)
	if !ok {
		return
	}
	var req struct {
		Title  *string `json:"title"`
		Pinned *bool   `json:"pinned"`
	}
	if !decodeConversationRequest(w, r, &req) {
		return
	}
	if req.Title == nil && req.Pinned == nil {
		writeErr(w, 400, "至少需要提供 title 或 pinned")
		return
	}
	if req.Title != nil {
		title := strings.TrimSpace(*req.Title)
		if title == "" {
			writeErr(w, 400, "标题不能为空")
			return
		}
		if utf8.RuneCountInString(title) > maxConversationTitleRunes {
			writeErr(w, 400, fmt.Sprintf("标题最多 %d 个字符", maxConversationTitleRunes))
			return
		}
		req.Title = &title
	}
	updated, err := pg.UpdateConversation(c.ID, db.ConversationPatch{Title: req.Title, Pinned: req.Pinned})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if updated == nil {
		writeErr(w, 404, "conversation not found")
		return
	}
	writeJSON(w, 200, updated)
}

func (s *Server) pgDeleteConversation(w http.ResponseWriter, r *http.Request) {
	pg, c, ok := s.convByID(w, r)
	if !ok {
		return
	}
	s.cancelConversation(c.ID)
	s.cancelSideWhere(func(p sidequestion.Parent) bool { return p.ConversationID == c.ID })
	if err := pg.DeleteConversation(c.ID); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.removeConversationNoaDir(c.ID)
	writeJSON(w, 200, map[string]any{"deleted": c.ID})
}

const maxConversationDeleteBatch = 100

type conversationDeleteItem struct {
	ID    int64  `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

func (s *Server) cancelConversation(id int64) {
	busyKey := s.convBusyKey(id)
	s.chatRuns.mu.Lock()
	cancel := s.chatRuns.cancel[busyKey]
	s.chatRuns.mu.Unlock()
	if cancel != nil {
		cancel(agent.AbortChatStoppedByUser)
	}
}

// pgDeleteConversationsBatch deletes up to 100 selected conversations in one
// database statement. Missing ids are reported per item so a stale list does not
// hide what was actually removed.
func (s *Server) pgDeleteConversationsBatch(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var request struct {
		IDs []int64 `json:"ids"`
	}
	if !decodeConversationRequest(w, r, &request) {
		return
	}
	ids := make([]int64, 0, len(request.IDs))
	seen := make(map[int64]struct{}, len(request.IDs))
	for _, id := range request.IDs {
		if id <= 0 {
			writeErr(w, http.StatusBadRequest, "对话 id 无效")
			return
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 || len(ids) > maxConversationDeleteBatch {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("ids 数量必须为 1-%d", maxConversationDeleteBatch))
		return
	}
	for _, id := range ids {
		s.cancelConversation(id)
		s.cancelSideWhere(func(p sidequestion.Parent) bool { return p.ConversationID == id })
	}
	deleted, err := pg.DeleteConversations(ids)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	deletedSet := make(map[int64]struct{}, len(deleted))
	for _, id := range deleted {
		deletedSet[id] = struct{}{}
		s.removeConversationNoaDir(id)
	}
	items := make([]conversationDeleteItem, 0, len(ids))
	for _, id := range ids {
		_, ok := deletedSet[id]
		item := conversationDeleteItem{ID: id, OK: ok}
		if !ok {
			item.Error = "conversation not found"
		}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) removeConversationNoaDir(id int64) {
	if s.m == nil || s.m.dir == "" || id <= 0 {
		return
	}
	noaRoot := filepath.Join(s.m.dir, "noa")
	target := filepath.Join(noaRoot, "chat-"+s.convBusyKey(id))
	if !pathWithin(noaRoot, target) {
		return
	}
	if err := os.RemoveAll(target); err != nil {
		log.Printf("[conv %d] remove noa archive %s failed: %v", id, target, err)
	}
}

func (s *Server) convBusyKey(id int64) string { return "conv-" + strconv.FormatInt(id, 10) }

// pgConversationMessages returns steps after ?since=cursor plus whether a turn is
// still running (so the client knows to keep polling). Same item shape as the task
// activity stream, so the frontend transcript renderer is reused verbatim.
func (s *Server) pgConversationMessages(w http.ResponseWriter, r *http.Request) {
	pg, c, ok := s.convByID(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	limit := atoiDefault(q.Get("limit"), 200)
	s.chatRuns.mu.Lock()
	running := s.chatRuns.busy[s.convBusyKey(c.ID)]
	s.chatRuns.mu.Unlock()

	// Incremental tail: ?since=N returns steps after id N (ASC) — used by the live
	// poll and the post-send fetch. hasMore keeps the tail alive until it is drained.
	if sv := q.Get("since"); sv != "" {
		since, _ := strconv.ParseInt(sv, 10, 64)
		tailLimit := atoiDefault(q.Get("limit"), 1000)
		items, cursor, hasMore, err := pg.ConvActivityTailPageContext(r.Context(), c.ID, since, tailLimit)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"items": activityDTOs(items), "cursor": cursor, "running": running, "hasMore": hasMore})
		return
	}

	// History page (reverse pagination): no ?since → the latest page; ?before=N →
	// the page of older steps ending before id N. hasMore lets the client stop
	// loading earlier history once the top of the thread is reached.
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	items, hasMore, err := pg.ConvActivityPageContext(r.Context(), c.ID, before, limit)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	cursor := before
	if n := len(items); n > 0 {
		cursor = items[n-1].ID
	}
	writeJSON(w, 200, map[string]any{"items": activityDTOs(items), "cursor": cursor, "running": running, "hasMore": hasMore})
}

// pgConversationMsgDetail lazily returns one step's full detail blob.
func (s *Server) pgConversationMsgDetail(w http.ResponseWriter, r *http.Request) {
	pg, c, ok := s.convByID(w, r)
	if !ok {
		return
	}
	seq, ok := pathInt(r, "seq")
	if !ok {
		writeErr(w, 400, "bad seq")
		return
	}
	detail, err := pg.ConvActivityDetail(c.ID, seq)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"detail": detail})
}

// pgStopConversation aborts the in-flight run for one conversation (manual stop —
// the run/stop button in the chat UI). It cancels only THIS session's agent run;
// the P3 trigger queue is untouched, so the agent's next queued fire still starts.
func (s *Server) pgStopConversation(w http.ResponseWriter, r *http.Request) {
	_, c, ok := s.convByID(w, r)
	if !ok {
		return
	}
	busyKey := s.convBusyKey(c.ID)
	s.chatRuns.mu.Lock()
	cancel := s.chatRuns.cancel[busyKey]
	s.chatRuns.mu.Unlock()
	if cancel == nil {
		writeJSON(w, 200, map[string]any{"status": "idle"}) // nothing running
		return
	}
	cancel(agent.AbortChatStoppedByUser)
	writeJSON(w, 200, map[string]any{"status": "stopping"})
}

// pgSendConversationMessage persists the human turn, then runs the agent in the
// background (steps stream to conversation_activities, polled by the client). One
// in-flight turn per conversation.
func (s *Server) pgSendConversationMessage(w http.ResponseWriter, r *http.Request) {
	pg, c, ok := s.convByID(w, r)
	if !ok {
		return
	}
	var req struct {
		Message     string           `json:"message"`
		Attachments []chatAttachment `json:"attachments,omitempty"` // 方式1 上传的文件(路径相对会话工作目录)
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	msg := strings.TrimSpace(req.Message)
	if msg == "" && len(req.Attachments) == 0 {
		writeErr(w, 400, "消息不能为空")
		return
	}
	agentMessage, ok := s.prepareChatMentionMessage(w, msg)
	if !ok {
		return
	}
	// Same resolution as the background runner: honour the agent binding / this
	// conversation's chosen profile before falling back to the global config, so a
	// conversation that picked a valid LLM is not rejected just because no global
	// config is active.
	busyKey := s.convBusyKey(c.ID)
	baseDir := filepath.Join(s.m.dir, "sessions", busyKey)
	vision, ok := s.prepareVisionTurn(w, nil, c, baseDir, req.Attachments)
	if !ok {
		return
	}
	if vision == nil && s.resolveChatAgent(c) == nil {
		writeErr(w, 503, s.chatUnavailableReason())
		return
	}

	s.chatRuns.mu.Lock()
	if s.chatRuns.busy[busyKey] {
		s.chatRuns.mu.Unlock()
		writeErr(w, 409, "该会话正在处理上一条消息，请稍候")
		return
	}
	s.chatRuns.busy[busyKey] = true
	s.chatRuns.mu.Unlock()

	// persist + float the human turn; auto-title the thread from the first message.
	// Worker is the agent key (not "user") so the transcript stays a single lane
	// (no worker chips) — the kind='user' already right-aligns it as a human bubble.
	// With attachments, Detail carries {text, attachments} JSON so the transcript
	// renders attachment cards; without, Detail is the full text (Summary is truncated,
	// so the transcript lazy-loads Detail to show the message untruncated).
	ua := userActivityWithAttachments(c.AgentKey, msg, req.Attachments)
	ua.Summary = firstLine(msg, 200)
	if ua.Detail == "" {
		ua.Detail = msg
	}
	if _, err := pg.AppendConvActivity(c.ID, ua); err != nil {
		log.Printf("[conv %d] append user msg failed: %v", c.ID, err)
	}
	if c.Title == "" || c.Title == "新对话" {
		title := firstLine(msg, 40)
		titleContent := msg
		if title == "" {
			title = attachmentDefaultTitle(req.Attachments)
			titleContent = attachmentTitlePromptSeed(req.Attachments)
		}
		_ = pg.RenameConversation(c.ID, title)
		// 自动标题（可选）：先落一个可用的默认标题，再异步换成更好的；生成失败就
		// 保持默认值——标题是便利功能，不能影响会话本身。
		if pg.GetBool(settingChatAutoTitle, false) {
			s.autoTitleConversation(c.ID, c.AgentKey, c.LLMProfileID, titleContent, title)
		}
	}
	_ = pg.TouchConversation(c.ID)

	// Append the uploaded files' ABSOLUTE paths so the ChatAgent opens them with its
	// Read/Bash tools. baseDir = the agent's per-session CWD (<workDir>/sessions/
	// conv-<id>/), matching chatUpload's landing dir and agent/chat.go's sessionWorkDir
	// — busyKey == convBusyKey(c.ID) == "conv-<id>" == that session id.
	if vision != nil {
		ctx, cancel := s.conversationRunContext(c.ID, busyKey)
		goSafe("conversation/manual-image", nil, func() {
			defer s.finishTaskChat(busyKey, cancel)
			rec := vision.answer(ctx, busyKey, c.AgentKey, msg)
			if _, err := pg.AppendConvActivity(c.ID, rec); err != nil {
				log.Printf("save vision response: %v", err)
			}
			_ = pg.TouchConversation(c.ID)
		})
		writeJSON(w, 202, map[string]string{"status": "accepted"})
		return
	}
	s.runConversationAs(r.Context(), c, composeAgentMessage(agentMessage, req.Attachments, baseDir), busyKey, msg)
	writeJSON(w, 202, map[string]any{"status": "accepted"})
}

func attachmentNames(atts []chatAttachment) []string {
	names := make([]string, 0, len(atts))
	for _, a := range atts {
		name := strings.TrimSpace(filepath.Base(strings.TrimSpace(a.Name)))
		if name == "" || name == "." || name == string(filepath.Separator) {
			continue
		}
		names = append(names, name)
	}
	return names
}

func attachmentDefaultTitle(atts []chatAttachment) string {
	names := attachmentNames(atts)
	if len(names) == 0 {
		return "附件消息"
	}
	if len(names) == 1 {
		return firstLine(names[0], 40)
	}
	return firstLine(fmt.Sprintf("%s 等 %d 个附件", names[0], len(names)), 40)
}

func attachmentTitlePromptSeed(atts []chatAttachment) string {
	names := attachmentNames(atts)
	if len(names) == 0 {
		return ""
	}
	if len(names) > 6 {
		names = names[:6]
	}
	return "用户上传了以下附件发起对话：" + strings.Join(names, ", ")
}

func (s *Server) resolveAutoTitleProvider(agentKey string, pinnedProfile *int64) llm.Provider {
	if id := s.effectiveProfileForAgent(agentKey, pinnedProfile); id != nil {
		if prov, cfg, ok := s.providerForProfile(*id); ok {
			return llmpool.WithStreamRetry(s.poolForBinding(*id, prov, cfg), toPoolStreamPolicy(cfg.Retry))
		}
	}
	if s.m != nil && s.m.pg != nil {
		if active, err := s.m.pg.ActiveProfile(); err == nil && active != nil {
			if prov, cfg, ok := s.providerForProfile(active.ID); ok {
				return llmpool.WithStreamRetry(s.poolForActive(active.ID, prov, cfg), toPoolStreamPolicy(cfg.Retry))
			}
		}
	}
	if prov, cfg, ok := s.globalProvider(); ok {
		return llmpool.WithStreamRetry(prov, toPoolStreamPolicy(cfg.Retry))
	}
	return nil
}

// autoTitleConversation 异步生成会话标题并写回。
//
// 三条纪律：只读用户输入（不读 agent 输出，那里可能有目标侧回显）、只在标题仍是
// 默认值时写入（CAS，避免覆盖用户手动改名）、失败记录日志不打断会话。
func (s *Server) autoTitleConversation(conversationID int64, agentKey string, pinnedProfile *int64, msg, expectedTitle string) {
	content := strings.TrimSpace(msg)
	if content == "" {
		return
	}
	goSafe("conversations/auto-title", nil, func() {
		parent := s.ctx
		if parent == nil {
			parent = context.Background()
		}
		ctx, cancel := context.WithTimeout(parent, 20*time.Second)
		defer cancel()
		ctx = transcript.WithSessionID(ctx, s.convBusyKey(conversationID))
		ctx = llmrec.WithWorker(ctx, "auto-title")
		prov := s.resolveAutoTitleProvider(agentKey, pinnedProfile)
		if prov == nil {
			log.Printf("[auto-title] conversation %d: no available profile", conversationID)
			return
		}
		title, err := agent.GenerateAutoTitle(ctx, prov, content)
		if err != nil {
			log.Printf("[auto-title] conversation %d: %v", conversationID, err)
			return
		}
		if err := s.m.pg.RenameConversationIfTitle(conversationID, title, expectedTitle); err != nil {
			log.Printf("[auto-title] conversation %d rename failed: %v", conversationID, err)
		}
	})
}

// runConversation runs ONE agent turn on a conversation in a background goroutine
// (each conversation is independent → parallel). Steps stream to
// conversation_activities. Shared by the chat HTTP handler and the P3 scheduler.
// busyKey clears when the run ends (best-effort in-flight marker).
func (s *Server) runConversation(c *db.Conversation, msg, busyKey string, userMessage ...string) {
	p := agentPrincipal("chat", "")
	if c != nil {
		p = agentPrincipal("chat", fmt.Sprintf("conv:%d", c.ID))
	}
	s.runConversationAs(withPrincipal(s.ctx, p), c, msg, busyKey, userMessage...)
}

func (s *Server) runConversationAs(parent context.Context, c *db.Conversation, msg, busyKey string, userMessage ...string) {
	ctx, cancel := s.conversationRunContext(c.ID, busyKey)
	// Copy authority, not the HTTP cancellation: a completed response must not
	// cancel the asynchronous turn or elevate its caller to the service principal.
	// Model turns always run as the restricted "agent" principal, even when the
	// HTTP request that kicked them off carried an admin principal.
	p := principalFrom(parent)
	if p.Surface != "im" {
		p = agentPrincipal("chat", fmt.Sprintf("conv:%d", c.ID))
	}
	ctx = withPrincipal(ctx, p)
	// Only the human-message handler supplies this field, before adding the
	// attachment manifest. Scheduler/retest prompts must not be labelled as users.
	if len(userMessage) == 1 {
		ctx = intercept.WithReviewContext(ctx, "", intercept.ReviewBackground{Source: intercept.BackgroundUserMessage, Text: userMessage[0]})
	}
	goSafe("conversations/turn", nil, func() { s.runConversationTurn(ctx, cancel, c, msg, busyKey) })
}

func (s *Server) runConversationWithTask(parent context.Context, c *db.Conversation, msg, busyKey string, taskID int64) {
	ctx, cancel := s.conversationRunContext(c.ID, busyKey)
	p := principalFrom(parent)
	if p.Surface != "im" {
		p = agentPrincipal("chat", fmt.Sprintf("conv:%d", c.ID))
	}
	ctx = withPrincipal(ctx, p)
	ctx = s.attachTaskRunContext(ctx, c, taskID)
	goSafe("conversations/turn", nil, func() { s.runConversationTurn(ctx, cancel, c, msg, busyKey) })
}

func (s *Server) attachTaskRunContext(ctx context.Context, c *db.Conversation, taskID int64) context.Context {
	if taskID <= 0 || c == nil {
		return ctx
	}
	ctx = llmrec.WithTaskID(ctx, strconv.FormatInt(taskID, 10))
	ctx = llmrec.WithWorker(ctx, c.AgentKey)
	var expID int64
	if err := s.m.pg.QueryRow(`SELECT exploration_id FROM tasks WHERE id=$1`, taskID).Scan(&expID); err == nil && expID > 0 {
		ctx = llmrec.WithExplorationID(ctx, expID)
	}
	return agent.WithRunInfo(ctx, agent.RunInfo{TaskID: taskID, ExplorationID: expID})
}

// runConversationSync runs ONE agent turn on a conversation and BLOCKS until the
// run ends (clearing busyKey). runConversation wraps it in a goroutine for the
// fire-and-forget chat path; the P3 trigger queue calls it directly so it can wait
// for completion before starting the next queued fire for the same agent.
func (s *Server) runConversationSync(c *db.Conversation, msg, busyKey string, taskID int64, principals ...runPrincipal) {
	ctx, cancel := s.conversationRunContext(c.ID, busyKey)
	p := agentPrincipal("trigger", "")
	if len(principals) > 0 {
		p = principals[0]
	}
	ctx = withPrincipal(ctx, p)
	// 触发式运行（reporter/retester/playbook…）的会话名是 conv-<id>，台账解析不出
	// task/worker；把任务上下文显式带上，否则这部分花费在 Token 视图里是「无归属」。
	ctx = s.attachTaskRunContext(ctx, c, taskID)
	s.runConversationTurn(ctx, cancel, c, msg, busyKey)
}

// Register cancellation before returning 202, so an immediate stop/delete cannot
// miss a background goroutine which has not started yet.
func (s *Server) conversationRunContext(id int64, busyKey string) (context.Context, context.CancelCauseFunc) {
	// Per-run cancellable context so a manual stop (pgStopConversation) can abort
	// just this session. Registered under chatMu so the stop handler can find it.
	ctx, cancel := context.WithCancelCause(intercept.WithConvID(s.ctx, id))
	s.chatRuns.mu.Lock()
	s.chatRuns.cancel[busyKey] = cancel
	s.chatRuns.mu.Unlock()
	return ctx, cancel
}

func (s *Server) runConversationTurn(ctx context.Context, cancel context.CancelCauseFunc, c *db.Conversation, msg, busyKey string) (reply string) {
	defer func() {
		cancel(agent.AbortChatTurnFinished)
		s.chatRuns.mu.Lock()
		delete(s.chatRuns.busy, busyKey)
		delete(s.chatRuns.cancel, busyKey)
		s.chatRuns.mu.Unlock()
	}()
	// Only the first turn executes a historical retest. Follow-up conversation
	// turns may explain the sealed result; the result tool refuses to overwrite it.
	finishStatus, finishReason := "failed", "复测未能启动"
	if c.AgentKey == db.FindingRetestAgentKey {
		// Read without the run cancellation so an immediate stop still seals pending.
		r, err := s.m.pg.FindingRetestForConversation(context.Background(), c.ID)
		if err != nil {
			// The sealing defer below needs r.ID, which we do not have here. Seal by
			// conversation instead, otherwise the row stays 'pending' forever.
			log.Printf("[conv %d] load retest: %v", c.ID, err)
			if err := s.m.pg.FailPendingRetestForConversation(c.ID, "复测状态读取失败，请重新发起"); err != nil {
				log.Printf("[conv %d] seal retest: %v", c.ID, err)
			}
			return
		}
		if r != nil && r.Status == "pending" {
			defer func() {
				if ctx.Err() != nil {
					finishStatus, finishReason = "stopped", "复测已停止或服务已关闭"
				}
				s.finishRetest(r.ID, finishStatus, finishReason)
			}()
			if ctx.Err() != nil {
				return
			}
			started, err := s.m.pg.StartFindingRetest(ctx, r.ID)
			if err != nil {
				finishReason = err.Error()
				return
			}
			if !started {
				return
			}
		}
	}
	if c.AgentKey == db.SrcReportAgentKey {
		finishStatus, finishReason = "failed", "SRC 报告生成未能启动"
		sr, err := s.m.pg.FindingSrcReportForConversation(context.Background(), c.ID)
		if err != nil {
			log.Printf("[conv %d] load src report: %v", c.ID, err)
			if ferr := s.m.pg.FailPendingSrcReportForConversation(c.ID, "SRC 报告状态读取失败，请重新发起"); ferr != nil {
				log.Printf("[conv %d] seal src report: %v", c.ID, ferr)
			}
			return
		}
		if sr != nil && sr.Status == "pending" {
			defer func() {
				if ctx.Err() != nil {
					finishStatus, finishReason = "stopped", "SRC 报告生成已停止或服务已关闭"
				}
				s.finishSrcReport(sr.ID, finishStatus, finishReason)
			}()
			if ctx.Err() != nil {
				return
			}
			started, err := s.m.pg.StartFindingSrcReport(ctx, sr.ID)
			if err != nil {
				finishReason = err.Error()
				return
			}
			if !started {
				return
			}
		}
	}
	if ctx.Err() != nil {
		return
	}
	// precedence: the conversation agent's own binding → this conversation's pin → global.
	ca := s.resolveChatAgent(c)
	if ca == nil {
		finishReason = s.chatUnavailableReason()
		return
	}
	pg := s.m.pg
	maxTurns := s.agentMaxTurns(c.AgentKey)
	if maxTurns == 0 && c.AgentKey == "reporter" {
		// Prevent unbounded reporter Bash/trace crawling when no explicit DB max_turns is configured.
		maxTurns = defaultReporterMaxTurns
	}
	maxDuration := time.Duration(s.agentRunSeconds(c.AgentKey)) * time.Second
	webSearch := false
	if a, err := pg.GetAgentByKey(c.AgentKey); err == nil && a != nil {
		webSearch = a.WebSearch
	}
	// IM runs have a hard tool allowlist; ChatAgent appends WebSearch after
	// AugmentTools, which would bypass restrictIMSurfaceTools.
	if principalFrom(ctx).Surface == "im" {
		webSearch = false
	}
	sessionID := s.convBusyKey(c.ID) // "conv-<id>" transcript session
	emit := func(rec db.Activity) {
		if _, err := pg.AppendConvActivity(c.ID, rec); err != nil {
			log.Printf("[conv %d] append activity failed: %v", c.ID, err)
		}
	}
	// On a manual stop ctx is cancelled; Chat already emits a clean "已手动停止"
	// step, so skip the raw-error entry — only surface genuine failures.
	chatReply, chatErr := ca.Chat(ctx, c.AgentKey, sessionID, msg, maxTurns, maxDuration, webSearch, emit)
	if chatErr != nil {
		finishReason = chatErr.Error()
		if ctx.Err() == nil {
			_, _ = pg.AppendConvActivity(c.ID, db.Activity{Worker: c.AgentKey, Kind: "text", IsError: true,
				Summary: "（出错：" + chatErr.Error() + "）", Detail: chatErr.Error()})
		}
	} else {
		finishStatus, finishReason = "completed", ""
		reply = chatReply
	}
	_ = pg.TouchConversation(c.ID)
	return reply
}

// triggerBehavior is an agent's cached P3 trigger post-processing策略 (see the
// agents table trigger_* columns). Read once per fire in StartTriggeredRun so the
// pump never touches the DB while holding queueMu.
type triggerBehavior struct {
	runMode     string // serial | parallel
	mergeMode   string // by_task | all | none (serial 用;parallel 忽略,每条各自一个会话)
	maxParallel int    // parallel 用的每 agent 并发上限;<=0=不限
}

// readTriggerBehavior loads an agent's策略, falling back to safe defaults
// (serial / all / 5) on any error or unknown enum value.
func (s *Server) readTriggerBehavior(agentKey string) triggerBehavior {
	b := triggerBehavior{runMode: "serial", mergeMode: "all", maxParallel: 5}
	if s.m.pg == nil {
		return b
	}
	a, err := s.m.pg.GetAgentByKey(agentKey)
	if err != nil || a == nil {
		return b
	}
	if a.TriggerRunMode == "parallel" {
		b.runMode = "parallel"
	}
	switch a.TriggerMergeMode {
	case "by_task", "all", "none":
		b.mergeMode = a.TriggerMergeMode
	}
	b.maxParallel = a.TriggerMaxParallel
	return b
}

// StartTriggeredRun enqueues a P3 trigger fire for agentKey and pumps the queue. The
// agent's策略 decides concurrency + merge: serial → run one at a time (optionally
// merging by task / all / none); parallel → run each fire in its own concurrent
// conversation up to trigger_max_parallel. Distinct agents always run concurrently.
func (s *Server) StartTriggeredRun(agentKey, title, message string, taskID int64, mergeable bool, taskDesc, taskGoal string) bool {
	return s.startTriggeredRunAs(agentPrincipal("trigger", "scheduler"), agentKey, title, message, taskID, mergeable, taskDesc, taskGoal)
}

func (s *Server) startTriggeredRunAs(principal runPrincipal, agentKey, title, message string, taskID int64, mergeable bool, taskDesc, taskGoal string) bool {
	if s.m.pg == nil || s.chatAgentRef() == nil || !s.triggerPumpAllowed() {
		return false
	}
	cfg := s.readTriggerBehavior(agentKey) // DB read BEFORE the lock (never under queueMu)
	batch := s.triggers.Enqueue(agentKey, triggeredRun{
		agentKey: agentKey, title: title, message: message, taskID: taskID,
		taskDesc: taskDesc, taskGoal: taskGoal, mergeable: mergeable, principal: principal,
	}, cfg, s.triggerPumpAllowed())
	s.launchTriggered(agentKey, batch)
	return true
}

// triggerPumpAllowed 是"现在还能不能起新 run"：调度器已取消就不再泵，
// 但排队项保留在队列里（与改动前一致）。
func (s *Server) triggerPumpAllowed() bool { return s.ctx.Err() == nil }

// launchTriggered 在**锁外**启动队列交出来的一批 run；每个 run 结束时会回调 Done
// 补位（runAndPump）。通过 s.loops.tryStart 纳入 Shutdown 等待生命周期，避免停机写库失败。
func (s *Server) launchTriggered(agentKey string, batch []triggeredRun) {
	for _, item := range batch {
		it := item
		if !s.loops.tryStart("conversations/trigger-run", func() { s.runAndPump(agentKey, it) }) {
			// 已进入停机，把预扣的 active 配额归还。
			s.triggers.Done(agentKey, false)
		}
	}
}

// runAndPump runs one fire to completion, then reports it done to the queue and
// launches whatever the freed slot admits. defer 保证即使 runTriggeredRun 发生 panic
// 也能释放占位并泵出后续排队项，不把队列永久卡死。
func (s *Server) runAndPump(agentKey string, item triggeredRun) {
	defer func() {
		s.launchTriggered(agentKey, s.triggers.Done(agentKey, s.triggerPumpAllowed()))
	}()
	s.runTriggeredRun(item)
}

// taskContextHeader renders a task's description/goal once. Same-task fires share
// this block, so the scheduler no longer repeats it per event (a long task goal
// times N fires was the dominant bloat). Returns "" for interval/none triggers
// (taskID==0, no task context). desc/goal are truncated to keep even a single copy
// bounded.
func taskContextHeader(taskID int64, desc, goal string) string {
	if desc == "" && goal == "" {
		// No task context to show (interval/none fire, or a merged run that already
		// embedded its per-task headers and cleared these fields).
		return ""
	}
	if goal != "" {
		return fmt.Sprintf("【任务 #%d %s（目标：%s）】", taskID, trunc(desc, 200), trunc(goal, 500))
	}
	return fmt.Sprintf("【任务 #%d %s】", taskID, trunc(desc, 200))
}

// finalTriggerMessage renders the message actually sent to the agent for a single
// (non-merged) fire: the task-context header (written once) followed by the event
// body. Merged runs embed their per-task headers inline and clear taskDesc/taskGoal,
// so this returns their message unchanged.
func finalTriggerMessage(item triggeredRun) string {
	if h := taskContextHeader(item.taskID, item.taskDesc, item.taskGoal); h != "" {
		return h + "\n" + item.message
	}
	return item.message
}

// mergeTriggeredRuns folds several same-task event fires into one run: the shared
// task-context header written ONCE, then each fire's event body, so the agent handles
// the task's burst in a single conversation without repeating the (possibly long)
// task description/goal per event.
func mergeTriggeredRuns(items []triggeredRun) triggeredRun {
	if len(items) == 1 {
		return items[0]
	}
	first := items[0]
	var b strings.Builder
	fmt.Fprintf(&b, "【本会话合并了任务 #%d 的 %d 条触发事件，请一并处理】\n", first.taskID, len(items))
	if h := taskContextHeader(first.taskID, first.taskDesc, first.taskGoal); h != "" {
		fmt.Fprintf(&b, "%s\n", h) // same task → task context appears once
	}
	for i, it := range items {
		fmt.Fprintf(&b, "\n── 触发 %d ──\n%s\n", i+1, it.message)
	}
	return triggeredRun{
		agentKey:  first.agentKey,
		title:     fmt.Sprintf("合并触发 · task#%d · %d 条", first.taskID, len(items)),
		message:   b.String(),
		taskID:    first.taskID,
		mergeable: true,
		principal: first.principal,
		// taskDesc/taskGoal left empty: header already embedded above.
	}
}

// mergeAllRuns folds the ENTIRE queued burst into one run (merge_mode='all'),
// regardless of type. Events are grouped by task (tasks in first-appearance order,
// events in their original order within a task), so each task's context header — and
// its possibly long description/goal — is written exactly ONCE even when fires from
// different tasks interleave in the queue. Cross-task chronology is not preserved
// (event bodies carry no timestamps, so per-task grouping reads better for the agent).
func mergeAllRuns(items []triggeredRun) triggeredRun {
	if len(items) == 1 {
		return items[0]
	}
	first := items[0]
	order := []int64{}
	groups := map[int64][]triggeredRun{}
	for _, it := range items {
		if _, seen := groups[it.taskID]; !seen {
			order = append(order, it.taskID)
		}
		groups[it.taskID] = append(groups[it.taskID], it)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "【本会话合并了队列中的 %d 条触发事件（共 %d 个任务），请一并处理】\n", len(items), len(order))
	seq := 0
	for _, tid := range order {
		g := groups[tid]
		if h := taskContextHeader(tid, g[0].taskDesc, g[0].taskGoal); h != "" {
			fmt.Fprintf(&b, "\n%s\n", h) // same task → context appears once, even if interleaved
		}
		for _, it := range g {
			seq++
			fmt.Fprintf(&b, "\n── 触发 %d（task#%d）──\n%s\n", seq, tid, it.message)
		}
	}
	return triggeredRun{
		agentKey:  first.agentKey,
		title:     fmt.Sprintf("合并触发 · 全部 · %d 条", len(items)),
		message:   b.String(),
		taskID:    first.taskID,
		mergeable: true,
		principal: first.principal,
		// taskDesc/taskGoal left empty: per-task headers already embedded above.
	}
}

// runTriggeredRun creates the conversation for one queued fire, records the human
// turn, and runs it synchronously (blocks until the run ends). recover keeps a
// panic from killing the drain loop and wedging the agent's queue.
func (s *Server) runTriggeredRun(item triggeredRun) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[trigger] run for %s panicked: %v", item.agentKey, r)
		}
	}()
	pg := s.m.pg
	c, err := pg.CreateConversation(item.agentKey, firstLine(item.title, 60), nil)
	if err != nil {
		log.Printf("[trigger] create conversation for %s failed: %v", item.agentKey, err)
		return
	}
	msg := finalTriggerMessage(item) // prepend the task-context header for single (non-merged) fires
	if _, err := pg.AppendConvActivity(c.ID, db.Activity{Worker: item.agentKey, Kind: "user", Summary: firstLine(msg, 200), Detail: msg}); err != nil {
		log.Printf("[trigger] append msg failed: %v", err)
	}
	busyKey := s.convBusyKey(c.ID)
	s.chatRuns.mu.Lock()
	s.chatRuns.busy[busyKey] = true
	s.chatRuns.mu.Unlock()
	s.runConversationSync(c, msg, busyKey, item.taskID, item.principal)
}

// firstLine returns a single-line, length-capped preview (shared with summaries).
func firstLine(s string, max int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	if len([]rune(s)) > max {
		s = string([]rune(s)[:max]) + "…"
	}
	return s
}

var errIMConversationBusy = errors.New("该会话正在处理上一条消息")

// runConversationForIM runs one synchronous auto-agent turn for an external IM
// message and returns the final assistant text. It holds the same per-session
// busy marker as the web chat, so a platform retry cannot run two turns on the
// same conversation at once.
func (s *Server) runConversationForIM(parent context.Context, c *db.Conversation, msg string, p runPrincipal) (string, error) {
	if c == nil || s.resolveChatAgent(c) == nil {
		return "", errors.New(s.chatUnavailableReason())
	}
	busyKey := s.convBusyKey(c.ID)
	s.chatRuns.mu.Lock()
	if s.chatRuns.busy[busyKey] {
		s.chatRuns.mu.Unlock()
		return "", errIMConversationBusy
	}
	s.chatRuns.busy[busyKey] = true
	s.chatRuns.mu.Unlock()
	ctx, cancel := context.WithCancelCause(intercept.WithConvID(parent, c.ID))
	s.chatRuns.mu.Lock()
	s.chatRuns.cancel[busyKey] = cancel
	s.chatRuns.mu.Unlock()
	ctx = withPrincipal(ctx, p)
	ctx = intercept.WithReviewContext(ctx, "", intercept.ReviewBackground{Source: intercept.BackgroundUserMessage, Text: msg})
	return s.runConversationTurn(ctx, cancel, c, msg, busyKey), nil
}
