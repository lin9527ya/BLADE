package mobile

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	reDynamicToken = regexp.MustCompile(`(?i)(\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b|\b\d{4}[-/]\d{1,2}[-/]\d{1,2}\b|\b\d{1,2}:\d{2}(?::\d{2})?\b|[¥$€£]\s*\d+(?:[.,]\d+)?|\b\d+(?:[.,]\d+)?%?\b)`)
	reMultiSpace   = regexp.MustCompile(`\s+`)
)

// NormalizeStaticLabel strips volatile numbers, timestamps, prices, and UUIDs so identical
// screens with dynamic feed/balance values hash to the same structural identity.
func NormalizeStaticLabel(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	cleaned := reDynamicToken.ReplaceAllString(s, "#")
	cleaned = reMultiSpace.ReplaceAllString(cleaned, " ")
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "#" || cleaned == "# #" {
		return ""
	}
	return clipUIString(cleaned, 36)
}

// ElementTargetKey produces a stable semantic key for tracking visited interactive widgets.
func ElementTargetKey(el UIElement) string {
	res := shortResourceID(el.ResourceID)
	lbl := NormalizeStaticLabel(el.Text)
	if lbl == "" {
		lbl = NormalizeStaticLabel(el.ContentDesc)
	}
	gx, gy := el.CenterX/80, el.CenterY/80
	if res != "" {
		if lbl != "" {
			return fmt.Sprintf("%s|%s", res, lbl)
		}
		return fmt.Sprintf("%s@%d,%d", res, gx, gy)
	}
	if lbl != "" {
		return fmt.Sprintf("%s|%s", el.Class, lbl)
	}
	return fmt.Sprintf("%s@%d,%d", el.Class, gx, gy)
}

func shortResourceID(id string) string {
	if i := strings.LastIndex(id, "/"); i >= 0 && i+1 < len(id) {
		return id[i+1:]
	}
	return id
}

// NormalizeScreenHash computes a structural screen hash resilient to dynamic numbers/timestamps.
func NormalizeScreenHash(d *UIDumpResult) string {
	if d == nil {
		return ""
	}
	h := sha1.New()
	_, _ = fmt.Fprintf(h, "%s|%s", strings.TrimSpace(d.ForegroundPkg), strings.TrimSpace(d.ForegroundActivity))
	var sigs []string
	for _, el := range d.Elements {
		if !el.Clickable && !el.Editable && el.ResourceID == "" && NormalizeStaticLabel(el.Text) == "" && NormalizeStaticLabel(el.ContentDesc) == "" {
			continue
		}
		lbl := NormalizeStaticLabel(el.Text)
		if lbl == "" {
			lbl = NormalizeStaticLabel(el.ContentDesc)
		}
		// Quantize layout coordinates into coarse buckets (120px) so minor scroll/banner shifts keep stability.
		bx, by := el.CenterX/120, el.CenterY/120
		sigs = append(sigs, fmt.Sprintf("%s:%s:%s:%t:%t:%d,%d",
			el.Class, shortResourceID(el.ResourceID), lbl, el.Clickable, el.Editable, bx, by))
		if len(sigs) >= 40 {
			break
		}
	}
	sort.Strings(sigs)
	for _, s := range sigs {
		_, _ = h.Write([]byte("|"))
		_, _ = h.Write([]byte(s))
	}
	return "s_" + hex.EncodeToString(h.Sum(nil))[:10]
}

// CompactUIForLLM converts a UIDumpResult into a low-token semantic list with sparse-UI detection.
func CompactUIForLLM(d *UIDumpResult, visitedTargets map[string]bool) CompactUIView {
	view := CompactUIView{}
	if d == nil {
		view.SparseWarning = true
		view.SparseHint = "当前无法获取 UI 控件树，建议调用 inspect_screen 截屏视觉分析。"
		return view
	}
	view.ScreenHash = NormalizeScreenHash(d)
	view.ForegroundPkg = d.ForegroundPkg
	view.ForegroundActivity = d.ForegroundActivity

	var lines []string
	for _, el := range d.Elements {
		label := strings.TrimSpace(el.Text)
		if label == "" {
			label = strings.TrimSpace(el.ContentDesc)
		}
		resShort := shortResourceID(el.ResourceID)
		if !el.Clickable && !el.Editable && label == "" && resShort == "" {
			continue
		}
		if el.Clickable || el.Editable {
			view.InteractiveCount++
		}
		visited := false
		if visitedTargets != nil {
			visited = visitedTargets[ElementTargetKey(el)]
		}
		ce := CompactUIElement{
			Index:      el.Index,
			Class:      el.Class,
			Label:      clipUIString(label, 64),
			ResourceID: resShort,
			Clickable:  el.Clickable,
			Editable:   el.Editable,
			Password:   el.Password,
			Visited:    visited,
			CenterX:    el.CenterX,
			CenterY:    el.CenterY,
		}
		view.Elements = append(view.Elements, ce)

		var flags []string
		if el.Clickable {
			flags = append(flags, "click")
		}
		if el.Editable {
			flags = append(flags, "edit")
		}
		if el.Password {
			flags = append(flags, "pwd")
		}
		if visited {
			flags = append(flags, "visited")
		}
		line := fmt.Sprintf("[#%d] %s", el.Index, el.Class)
		if ce.Label != "" {
			line += fmt.Sprintf(" %q", ce.Label)
		}
		if resShort != "" {
			line += fmt.Sprintf(" (id=%s)", resShort)
		}
		if len(flags) > 0 {
			line += " [" + strings.Join(flags, ",") + "]"
		}
		lines = append(lines, line)
		if len(view.Elements) >= 60 {
			break
		}
	}

	if view.InteractiveCount < 3 {
		view.SparseWarning = true
		view.SparseHint = "当前页面有效交互控件少于 3 个（可能是 Flutter/WebView/Canvas/验证码或弹窗），建议按需调用 mobile_ui_explore(action=\"inspect_screen\") 进行 Set-of-Mark 视觉识别。"
	}
	view.FormattedText = strings.Join(lines, "\n")
	return view
}

// ResolveUIElement finds a target element by node_index, resource_id, text_match, or content_desc.
func ResolveUIElement(elements []UIElement, req UIActionRequest) (*UIElement, string, error) {
	if req.NodeIndex != nil {
		idx := *req.NodeIndex
		for i := range elements {
			if elements[i].Index == idx {
				return &elements[i], fmt.Sprintf("#%d(%s)", idx, bestElementLabel(elements[i])), nil
			}
		}
		return nil, "", fmt.Errorf("node_index %d not found in current UI tree (%d elements)", idx, len(elements))
	}
	resWant := strings.TrimSpace(req.ResourceID)
	if resWant != "" {
		lowerWant := strings.ToLower(resWant)
		for i := range elements {
			id := strings.ToLower(elements[i].ResourceID)
			if id == lowerWant || strings.ToLower(shortResourceID(elements[i].ResourceID)) == lowerWant || strings.Contains(id, lowerWant) {
				return &elements[i], fmt.Sprintf("id=%s(%s)", shortResourceID(elements[i].ResourceID), bestElementLabel(elements[i])), nil
			}
		}
		return nil, "", fmt.Errorf("resource_id %q not found in current UI tree", resWant)
	}
	textWant := strings.TrimSpace(req.TextMatch)
	if textWant != "" {
		lowerWant := strings.ToLower(textWant)
		// Exact match first, then substring match.
		for i := range elements {
			if strings.EqualFold(strings.TrimSpace(elements[i].Text), textWant) || strings.EqualFold(strings.TrimSpace(elements[i].ContentDesc), textWant) {
				return &elements[i], fmt.Sprintf("text=%q", bestElementLabel(elements[i])), nil
			}
		}
		for i := range elements {
			if strings.Contains(strings.ToLower(elements[i].Text), lowerWant) || strings.Contains(strings.ToLower(elements[i].ContentDesc), lowerWant) {
				return &elements[i], fmt.Sprintf("text~=%q", bestElementLabel(elements[i])), nil
			}
		}
		return nil, "", fmt.Errorf("text_match %q not found in current UI tree", textWant)
	}
	descWant := strings.TrimSpace(req.ContentDesc)
	if descWant != "" {
		lowerWant := strings.ToLower(descWant)
		for i := range elements {
			if strings.Contains(strings.ToLower(elements[i].ContentDesc), lowerWant) {
				return &elements[i], fmt.Sprintf("desc=%q", bestElementLabel(elements[i])), nil
			}
		}
		return nil, "", fmt.Errorf("content_desc %q not found in current UI tree", descWant)
	}
	return nil, "", fmt.Errorf("tap_node/input_node requires one of node_index, resource_id, text_match, or content_desc")
}

func bestElementLabel(el UIElement) string {
	if s := strings.TrimSpace(el.Text); s != "" {
		return clipUIString(s, 36)
	}
	if s := strings.TrimSpace(el.ContentDesc); s != "" {
		return clipUIString(s, 36)
	}
	if s := shortResourceID(el.ResourceID); s != "" {
		return clipUIString(s, 36)
	}
	return el.Class
}

// ScreenGraphStore persists and queries a task's deduplicated UI screen transition graph.
type ScreenGraphStore struct {
	mu    sync.Mutex
	path  string
	state ScreenGraphState
}

// NewScreenGraphStore loads an existing screen_graph.json if present, or initializes a fresh graph.
func NewScreenGraphStore(path string, taskID int64, pkg string) *ScreenGraphStore {
	s := &ScreenGraphStore{
		path: path,
		state: ScreenGraphState{
			TaskID:      taskID,
			PackageName: strings.TrimSpace(pkg),
			Screens:     make(map[string]*ScreenNode),
		},
	}
	if path != "" {
		if raw, err := os.ReadFile(path); err == nil && len(raw) > 0 {
			var loaded ScreenGraphState
			if json.Unmarshal(raw, &loaded) == nil {
				if loaded.Screens == nil {
					loaded.Screens = make(map[string]*ScreenNode)
				}
				if loaded.TaskID == 0 {
					loaded.TaskID = taskID
				}
				if loaded.PackageName == "" {
					loaded.PackageName = strings.TrimSpace(pkg)
				}
				s.state = loaded
			}
		}
	}
	return s
}

// ObserveDump upserts a screen node without recording a transition edge.
func (s *ScreenGraphStore) ObserveDump(d *UIDumpResult, screenshotPath string) string {
	if s == nil || d == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.upsertNodeLocked(d, screenshotPath, time.Now().UTC())
	s.state.CurrentHash = h
	if s.state.HomeHash == "" {
		s.state.HomeHash = h
	}
	s.state.UpdatedAt = time.Now().UTC()
	_ = s.saveLocked()
	return h
}

// RecordTransition updates the persistent screen graph with a UI transition, recomputes BFS
// shortest paths from HomeHash, and returns any non-blocking loop warning.
func (s *ScreenGraphStore) RecordTransition(fromDump *UIDumpResult, action, targetKey, targetLabel string, toDump *UIDumpResult, trafficCount int, screenshotPath string) (fromHash, toHash, loopWarning string) {
	if s == nil {
		return "", "", ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()

	if fromDump != nil {
		fromHash = s.upsertNodeLocked(fromDump, "", now)
		if targetKey != "" {
			if node := s.state.Screens[fromHash]; node != nil {
				node.VisitedTargets = appendUniqueStr(node.VisitedTargets, targetKey)
			}
		}
	} else {
		fromHash = s.state.CurrentHash
	}

	if toDump != nil {
		toHash = s.upsertNodeLocked(toDump, screenshotPath, now)
	} else {
		toHash = fromHash
	}

	if s.state.HomeHash == "" {
		if fromHash != "" {
			s.state.HomeHash = fromHash
		} else if toHash != "" {
			s.state.HomeHash = toHash
		}
	}

	if fromHash != "" && toHash != "" {
		edge := ScreenEdge{
			FromHash:     fromHash,
			Action:       action,
			TargetLabel:  clipUIString(targetLabel, 64),
			ToHash:       toHash,
			TrafficCount: trafficCount,
			CreatedAt:    now,
		}
		updated := false
		for i := range s.state.Edges {
			e := &s.state.Edges[i]
			if e.FromHash == edge.FromHash && e.ToHash == edge.ToHash && e.Action == edge.Action && e.TargetLabel == edge.TargetLabel {
				e.TrafficCount += trafficCount
				e.CreatedAt = now
				updated = true
				break
			}
		}
		if !updated {
			s.state.Edges = append(s.state.Edges, edge)
			if len(s.state.Edges) > 400 {
				s.state.Edges = s.state.Edges[len(s.state.Edges)-400:]
			}
		}
	}

	if toHash != "" {
		s.state.CurrentHash = toHash
		s.state.RecentHashes = append(s.state.RecentHashes, toHash)
		if len(s.state.RecentHashes) > 16 {
			s.state.RecentHashes = s.state.RecentHashes[len(s.state.RecentHashes)-16:]
		}
	}

	s.recomputeShortestPathsLocked()
	loopWarning = s.detectLoopWarningLocked()
	s.state.UpdatedAt = now
	_ = s.saveLocked()
	return fromHash, toHash, loopWarning
}

// VisitedTargetsFor returns a lookup map of already-clicked semantic target keys on a screen hash.
func (s *ScreenGraphStore) VisitedTargetsFor(screenHash string) map[string]bool {
	out := make(map[string]bool)
	if s == nil || screenHash == "" {
		return out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if node := s.state.Screens[screenHash]; node != nil {
		for _, k := range node.VisitedTargets {
			out[k] = true
		}
	}
	return out
}

// Snapshot returns a deep-enough copy of the ScreenGraphState for JSON serialization.
func (s *ScreenGraphStore) Snapshot() ScreenGraphState {
	if s == nil {
		return ScreenGraphState{Screens: map[string]*ScreenNode{}}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, _ := json.Marshal(s.state)
	var cp ScreenGraphState
	_ = json.Unmarshal(raw, &cp)
	if cp.Screens == nil {
		cp.Screens = map[string]*ScreenNode{}
	}
	return cp
}

// Summary returns a compact overview for dynamic LLM prompt injection and workbench badges.
func (s *ScreenGraphStore) Summary() ScreenGraphSummary {
	if s == nil {
		return ScreenGraphSummary{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sum := ScreenGraphSummary{
		TotalScreens: len(s.state.Screens),
		TotalEdges:   len(s.state.Edges),
		CurrentHash:  s.state.CurrentHash,
		LoopWarning:  s.detectLoopWarningLocked(),
	}
	type frontierItem struct {
		hash       string
		unvisited  int
		title      string
		lastSeenAt time.Time
	}
	var frontier []frontierItem
	for h, n := range s.state.Screens {
		visited := make(map[string]bool, len(n.VisitedTargets))
		for _, k := range n.VisitedTargets {
			visited[k] = true
		}
		unvis := 0
		for _, k := range n.AllTargets {
			if !visited[k] {
				unvis++
			}
		}
		sum.UnexploredTargets += unvis
		if unvis > 0 {
			frontier = append(frontier, frontierItem{hash: h, unvisited: unvis, title: n.TitleSummary, lastSeenAt: n.LastSeenAt})
		}
	}
	sort.Slice(frontier, func(i, j int) bool {
		if frontier[i].unvisited != frontier[j].unvisited {
			return frontier[i].unvisited > frontier[j].unvisited
		}
		return frontier[i].lastSeenAt.After(frontier[j].lastSeenAt)
	})
	for i := 0; i < len(frontier) && i < 4; i++ {
		lbl := frontier[i].hash
		if frontier[i].title != "" {
			lbl += "(" + clipUIString(frontier[i].title, 24) + ")"
		}
		lbl += fmt.Sprintf(":%d未探", frontier[i].unvisited)
		sum.FrontierScreens = append(sum.FrontierScreens, lbl)
	}
	return sum
}

func (s *ScreenGraphStore) upsertNodeLocked(d *UIDumpResult, screenshotPath string, now time.Time) string {
	h := NormalizeScreenHash(d)
	if h == "" {
		return ""
	}
	node, exists := s.state.Screens[h]
	if !exists {
		node = &ScreenNode{
			ScreenHash:  h,
			FirstSeenAt: now,
		}
		s.state.Screens[h] = node
	}
	if d.ForegroundPkg != "" {
		node.ForegroundPkg = d.ForegroundPkg
	}
	if d.ForegroundActivity != "" {
		node.ForegroundActivity = d.ForegroundActivity
	}
	if screenshotPath != "" {
		node.ScreenshotPath = screenshotPath
	}
	interactive := 0
	var titleParts []string
	for _, el := range d.Elements {
		if el.Clickable || el.Editable {
			interactive++
			node.AllTargets = appendUniqueStr(node.AllTargets, ElementTargetKey(el))
		}
		if len(titleParts) < 3 {
			if lbl := NormalizeStaticLabel(el.Text); lbl != "" {
				titleParts = append(titleParts, lbl)
			}
		}
	}
	node.InteractiveCount = interactive
	if node.TitleSummary == "" && len(titleParts) > 0 {
		node.TitleSummary = clipUIString(strings.Join(titleParts, " / "), 64)
	}
	node.HitCount++
	node.LastSeenAt = now
	return h
}

func (s *ScreenGraphStore) recomputeShortestPathsLocked() {
	if s.state.HomeHash == "" || len(s.state.Screens) == 0 {
		return
	}
	adj := make(map[string][]ScreenEdge)
	for _, e := range s.state.Edges {
		if e.FromHash != "" && e.ToHash != "" && e.FromHash != e.ToHash {
			adj[e.FromHash] = append(adj[e.FromHash], e)
		}
	}
	paths := map[string][]ScreenEdge{s.state.HomeHash: {}}
	queue := []string{s.state.HomeHash}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		curPath := paths[cur]
		for _, e := range adj[cur] {
			if _, seen := paths[e.ToHash]; seen {
				continue
			}
			nextPath := make([]ScreenEdge, len(curPath)+1)
			copy(nextPath, curPath)
			nextPath[len(curPath)] = e
			paths[e.ToHash] = nextPath
			queue = append(queue, e.ToHash)
		}
	}
	for h, node := range s.state.Screens {
		if p, ok := paths[h]; ok {
			node.ShortestPath = p
		}
	}
}

func (s *ScreenGraphStore) detectLoopWarningLocked() string {
	r := s.state.RecentHashes
	n := len(r)
	if n < 3 {
		return ""
	}
	// Pattern A: 3 consecutive identical screens (action had no state change).
	if r[n-1] == r[n-2] && r[n-2] == r[n-3] {
		return fmt.Sprintf("检测到连续 3 步停留在同一页面 %s（操作未触发跳转或控件无响应），建议改用 inspect_screen 观察界面或返回上级探索其它分支。", r[n-1])
	}
	// Pattern B: A -> B -> A -> B oscillation across last 4 steps.
	if n >= 4 && r[n-1] == r[n-3] && r[n-2] == r[n-4] && r[n-1] != r[n-2] {
		return fmt.Sprintf("检测到页面在 %s 与 %s 之间来回震荡（4步环路），建议查看 screen_graph 中含未探索控件的其它页面或通过 deeplink/back 跳出环路。", r[n-2], r[n-1])
	}
	return ""
}

func (s *ScreenGraphStore) saveLocked() error {
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func appendUniqueStr(slice []string, v string) []string {
	if v == "" {
		return slice
	}
	for _, x := range slice {
		if x == v {
			return slice
		}
	}
	return append(slice, v)
}

// ActionTraceStore appends and reads causal UI-Action <-> Traffic <-> Storage trace records.
type ActionTraceStore struct {
	mu   sync.Mutex
	path string
}

// NewActionTraceStore binds a JSONL file at tasks/<id>/mobile_state/action_traces.jsonl.
func NewActionTraceStore(path string) *ActionTraceStore {
	return &ActionTraceStore{path: path}
}

// Append writes one ActionTraceRecord as a single JSON line.
func (s *ActionTraceStore) Append(rec ActionTraceRecord) error {
	if s == nil || s.path == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(raw, '\n'))
	return err
}

// List returns the most recent ActionTraceRecords (newest first), optionally filtered by intentID.
func (s *ActionTraceStore) List(intentID int64, limit int) []ActionTraceRecord {
	if s == nil || s.path == "" {
		return nil
	}
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.Open(s.path)
	if err != nil {
		return nil
	}
	defer f.Close()

	var all []ActionTraceRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec ActionTraceRecord
		if json.Unmarshal([]byte(line), &rec) == nil {
			if intentID > 0 && rec.IntentID != intentID {
				continue
			}
			all = append(all, rec)
		}
	}
	// Return newest first, capped at limit.
	var out []ActionTraceRecord
	for i := len(all) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, all[i])
	}
	return out
}

// AnnotateScreenshotWithSoM overlays numbered Set-of-Mark bounding boxes for interactive UI
// widgets on a PNG screenshot using pure Go stdlib. When fewer than 3 interactive widgets exist
// (e.g. Flutter/WebView/Canvas/Captcha), it also draws an 8x12 coordinate reference grid.
// Returns (annotatedPNG, drewGrid, error).
func AnnotateScreenshotWithSoM(pngBytes []byte, elements []UIElement) ([]byte, bool, error) {
	if len(pngBytes) == 0 {
		return nil, false, fmt.Errorf("empty screenshot PNG")
	}
	src, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		return nil, false, fmt.Errorf("decode screenshot PNG: %w", err)
	}
	b := src.Bounds()
	dst := image.NewRGBA(b)
	draw.Draw(dst, b, src, b.Min, draw.Src)

	palette := []color.RGBA{
		{R: 239, G: 68, B: 68, A: 255},  // red
		{R: 37, G: 99, B: 235, A: 255},  // blue
		{R: 22, G: 163, B: 74, A: 255},  // green
		{R: 217, G: 119, B: 6, A: 255},  // amber
		{R: 147, G: 51, B: 234, A: 255}, // purple
		{R: 8, G: 145, B: 178, A: 255},  // cyan
	}

	interactiveDrawn := 0
	for _, el := range elements {
		if !el.Clickable && !el.Editable {
			continue
		}
		x1, y1, x2, y2, ok := parseBoundsRect(el.Bounds)
		if !ok {
			continue
		}
		if x2 <= x1 || y2 <= y1 {
			continue
		}
		c := palette[interactiveDrawn%len(palette)]
		drawRectBorder(dst, x1, y1, x2, y2, 3, c)
		drawBadge(dst, x1, y1, strconv.Itoa(el.Index), c)
		interactiveDrawn++
		if interactiveDrawn >= 48 {
			break
		}
	}

	drewGrid := false
	if interactiveDrawn < 3 {
		drewGrid = true
		drawCoordinateGrid(dst, 8, 12)
	}

	var out bytes.Buffer
	if err := png.Encode(&out, dst); err != nil {
		return nil, drewGrid, fmt.Errorf("encode annotated PNG: %w", err)
	}
	return out.Bytes(), drewGrid, nil
}

func parseBoundsRect(bounds string) (x1, y1, x2, y2 int, ok bool) {
	m := reBounds.FindStringSubmatch(strings.TrimSpace(bounds))
	if len(m) != 5 {
		return 0, 0, 0, 0, false
	}
	x1, _ = strconv.Atoi(m[1])
	y1, _ = strconv.Atoi(m[2])
	x2, _ = strconv.Atoi(m[3])
	y2, _ = strconv.Atoi(m[4])
	return x1, y1, x2, y2, true
}

func drawRectBorder(img *image.RGBA, x1, y1, x2, y2, thickness int, c color.RGBA) {
	b := img.Bounds()
	clampX := func(v int) int {
		if v < b.Min.X {
			return b.Min.X
		}
		if v >= b.Max.X {
			return b.Max.X - 1
		}
		return v
	}
	clampY := func(v int) int {
		if v < b.Min.Y {
			return b.Min.Y
		}
		if v >= b.Max.Y {
			return b.Max.Y - 1
		}
		return v
	}
	x1, x2 = clampX(x1), clampX(x2)
	y1, y2 = clampY(y1), clampY(y2)
	for t := 0; t < thickness; t++ {
		for x := x1; x <= x2; x++ {
			img.SetRGBA(x, clampY(y1+t), c)
			img.SetRGBA(x, clampY(y2-t), c)
		}
		for y := y1; y <= y2; y++ {
			img.SetRGBA(clampX(x1+t), y, c)
			img.SetRGBA(clampX(x2-t), y, c)
		}
	}
}

func drawCoordinateGrid(img *image.RGBA, cols, rows int) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return
	}
	lineCol := color.RGBA{R: 16, G: 185, B: 129, A: 200}
	badgeBg := color.RGBA{R: 15, G: 23, B: 42, A: 220}
	for i := 1; i < cols; i++ {
		x := b.Min.X + (w*i)/cols
		for y := b.Min.Y; y < b.Max.Y; y += 2 {
			blendPixel(img, x, y, lineCol)
		}
		drawBadge(img, x+2, b.Min.Y+4, strconv.Itoa(x), badgeBg)
	}
	for j := 1; j < rows; j++ {
		y := b.Min.Y + (h*j)/rows
		for x := b.Min.X; x < b.Max.X; x += 2 {
			blendPixel(img, x, y, lineCol)
		}
		drawBadge(img, b.Min.X+4, y+2, strconv.Itoa(y), badgeBg)
	}
}

func blendPixel(img *image.RGBA, x, y int, src color.RGBA) {
	if !image.Pt(x, y).In(img.Bounds()) {
		return
	}
	dst := img.RGBAAt(x, y)
	a := uint16(src.A)
	inv := 255 - a
	img.SetRGBA(x, y, color.RGBA{
		R: uint8((uint16(src.R)*a + uint16(dst.R)*inv) / 255),
		G: uint8((uint16(src.G)*a + uint16(dst.G)*inv) / 255),
		B: uint8((uint16(src.B)*a + uint16(dst.B)*inv) / 255),
		A: 255,
	})
}

// 3x5 compact pixel bitmap for digits 0-9 (scaled 2x -> crisp 6x10 badges).
var miniDigits = map[rune][5]uint8{
	'0': {0b111, 0b101, 0b101, 0b101, 0b111},
	'1': {0b010, 0b110, 0b010, 0b010, 0b111},
	'2': {0b111, 0b001, 0b111, 0b100, 0b111},
	'3': {0b111, 0b001, 0b111, 0b001, 0b111},
	'4': {0b101, 0b101, 0b111, 0b001, 0b001},
	'5': {0b111, 0b100, 0b111, 0b001, 0b111},
	'6': {0b111, 0b100, 0b111, 0b101, 0b111},
	'7': {0b111, 0b001, 0b010, 0b010, 0b010},
	'8': {0b111, 0b101, 0b111, 0b101, 0b111},
	'9': {0b111, 0b101, 0b111, 0b001, 0b111},
}

func drawBadge(img *image.RGBA, x, y int, text string, bg color.RGBA) {
	if text == "" {
		return
	}
	scale := 2
	charW := 4 * scale
	padX, padY := 4, 3
	bw := len(text)*charW + padX*2
	bh := 5*scale + padY*2
	b := img.Bounds()
	if x+bw >= b.Max.X {
		x = b.Max.X - bw - 1
	}
	if y+bh >= b.Max.Y {
		y = b.Max.Y - bh - 1
	}
	if x < b.Min.X {
		x = b.Min.X
	}
	if y < b.Min.Y {
		y = b.Min.Y
	}
	draw.Draw(img, image.Rect(x, y, x+bw, y+bh), &image.Uniform{C: bg}, image.Point{}, draw.Src)
	fg := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	cx := x + padX
	cy := y + padY
	for _, r := range text {
		glyph, ok := miniDigits[r]
		if !ok {
			cx += charW
			continue
		}
		for row := 0; row < 5; row++ {
			bits := glyph[row]
			for col := 0; col < 3; col++ {
				if (bits>>(2-col))&1 == 1 {
					for dy := 0; dy < scale; dy++ {
						for dx := 0; dx < scale; dx++ {
							img.SetRGBA(cx+col*scale+dx, cy+row*scale+dy, fg)
						}
					}
				}
			}
		}
		cx += charW
	}
}
