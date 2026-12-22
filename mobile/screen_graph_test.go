package mobile

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNormalizeScreenHashStableAcrossDynamicValues(t *testing.T) {
	d1 := &UIDumpResult{
		ForegroundPkg:      "com.example.shop",
		ForegroundActivity: ".ui.HomeActivity",
		Elements: []UIElement{
			{Index: 0, Class: "TextView", Text: "余额 ¥128.50", ResourceID: "com.example.shop:id/balance", CenterX: 200, CenterY: 100},
			{Index: 1, Class: "TextView", Text: "2026-12-22 14:30", ResourceID: "com.example.shop:id/time", CenterX: 200, CenterY: 160},
			{Index: 2, Class: "Button", Text: "立即下单", ResourceID: "com.example.shop:id/btn_order", Clickable: true, CenterX: 540, CenterY: 920},
		},
	}
	d2 := &UIDumpResult{
		ForegroundPkg:      "com.example.shop",
		ForegroundActivity: ".ui.HomeActivity",
		Elements: []UIElement{
			{Index: 0, Class: "TextView", Text: "余额 ¥9999.00", ResourceID: "com.example.shop:id/balance", CenterX: 205, CenterY: 102},
			{Index: 1, Class: "TextView", Text: "2026-12-23 09:15", ResourceID: "com.example.shop:id/time", CenterX: 205, CenterY: 162},
			{Index: 2, Class: "Button", Text: "立即下单", ResourceID: "com.example.shop:id/btn_order", Clickable: true, CenterX: 545, CenterY: 925},
		},
	}
	d3 := &UIDumpResult{
		ForegroundPkg:      "com.example.shop",
		ForegroundActivity: ".ui.ProfileActivity",
		Elements: []UIElement{
			{Index: 0, Class: "Button", Text: "修改资料", ResourceID: "com.example.shop:id/btn_edit", Clickable: true, CenterX: 540, CenterY: 400},
		},
	}

	h1 := NormalizeScreenHash(d1)
	h2 := NormalizeScreenHash(d2)
	h3 := NormalizeScreenHash(d3)
	if h1 == "" || h1 != h2 {
		t.Fatalf("expected identical normalized hash across dynamic values, got %q vs %q", h1, h2)
	}
	if h1 == h3 {
		t.Fatalf("expected different hash for different screen, both got %q", h1)
	}
}

func TestCompactUIForLLMAndSparseHint(t *testing.T) {
	sparse := &UIDumpResult{
		ForegroundPkg: "com.example.flutter",
		Elements: []UIElement{
			{Index: 0, Class: "View", ContentDesc: "canvas", Clickable: true, CenterX: 500, CenterY: 500},
		},
	}
	view := CompactUIForLLM(sparse, nil)
	if !view.SparseWarning || !strings.Contains(view.SparseHint, "inspect_screen") {
		t.Fatalf("expected sparse UI warning with inspect_screen hint, got %+v", view)
	}

	rich := &UIDumpResult{
		ForegroundPkg: "com.example.shop",
		Elements: []UIElement{
			{Index: 0, Class: "Button", Text: "登录", ResourceID: "com.example.shop:id/login", Clickable: true, CenterX: 100, CenterY: 100},
			{Index: 1, Class: "EditText", Text: "手机号", ResourceID: "com.example.shop:id/phone", Editable: true, CenterX: 100, CenterY: 200},
			{Index: 2, Class: "Button", Text: "注册", ResourceID: "com.example.shop:id/reg", Clickable: true, CenterX: 100, CenterY: 300},
		},
	}
	visited := map[string]bool{ElementTargetKey(rich.Elements[0]): true}
	v2 := CompactUIForLLM(rich, visited)
	if v2.SparseWarning {
		t.Fatalf("did not expect sparse warning for 3 interactive widgets")
	}
	if !strings.Contains(v2.FormattedText, "[#0] Button \"登录\" (id=login) [click,visited]") {
		t.Fatalf("unexpected formatted text:\n%s", v2.FormattedText)
	}
}

func TestScreenGraphShortestPathLoopAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mobile_state", "screen_graph.json")
	g := NewScreenGraphStore(path, 7, "com.example.app")

	sHome := &UIDumpResult{ForegroundPkg: "com.example.app", ForegroundActivity: ".Home", Elements: []UIElement{
		{Index: 0, Class: "Button", Text: "我的", Clickable: true, CenterX: 100, CenterY: 900},
		{Index: 1, Class: "Button", Text: "订单", Clickable: true, CenterX: 300, CenterY: 900},
	}}
	sProfile := &UIDumpResult{ForegroundPkg: "com.example.app", ForegroundActivity: ".Profile", Elements: []UIElement{
		{Index: 0, Class: "Button", Text: "设置", Clickable: true, CenterX: 500, CenterY: 200},
	}}
	sSettings := &UIDumpResult{ForegroundPkg: "com.example.app", ForegroundActivity: ".Settings", Elements: []UIElement{
		{Index: 0, Class: "Button", Text: "安全中心", Clickable: true, CenterX: 500, CenterY: 300},
	}}

	hHome, hProfile, warn1 := g.RecordTransition(sHome, "tap_node", ElementTargetKey(sHome.Elements[0]), "我的", sProfile, 2, "")
	if warn1 != "" || hProfile == "" || hProfile == hHome {
		t.Fatalf("unexpected first transition: home=%s profile=%s warn=%s", hHome, hProfile, warn1)
	}
	_, hSettings, _ := g.RecordTransition(sProfile, "tap_node", ElementTargetKey(sProfile.Elements[0]), "设置", sSettings, 1, "")

	// Reload from disk and verify shortest path Home -> Profile -> Settings.
	reloaded := NewScreenGraphStore(path, 7, "com.example.app")
	snap := reloaded.Snapshot()
	if snap.HomeHash != hHome || snap.CurrentHash != hSettings {
		t.Fatalf("persisted hashes mismatch: home=%s cur=%s", snap.HomeHash, snap.CurrentHash)
	}
	if len(snap.Screens[hSettings].ShortestPath) != 2 {
		t.Fatalf("expected shortest path length 2 to Settings, got %d", len(snap.Screens[hSettings].ShortestPath))
	}

	// Trigger 3 consecutive identical screens -> loop warning.
	_, _, w1 := reloaded.RecordTransition(sSettings, "tap", "", "noop", sSettings, 0, "")
	_, _, w2 := reloaded.RecordTransition(sSettings, "tap", "", "noop", sSettings, 0, "")
	if w1 != "" {
		t.Fatalf("did not expect warning after only 2 repeats: %s", w1)
	}
	if w2 == "" || !strings.Contains(w2, "连续 3 步") {
		t.Fatalf("expected 3-step loop warning, got %q", w2)
	}
	sum := reloaded.Summary()
	if sum.TotalScreens != 3 || sum.UnexploredTargets == 0 {
		t.Fatalf("unexpected summary: %+v", sum)
	}
}

func TestActionTraceStoreAppendAndFilter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mobile_state", "action_traces.jsonl")
	st := NewActionTraceStore(path)
	_ = st.Append(ActionTraceRecord{ActionID: "a1", IntentID: 10, Action: "tap_node", ActionSummary: "tap login", TrafficIDs: []string{"ex1"}})
	_ = st.Append(ActionTraceRecord{ActionID: "a2", IntentID: 20, Action: "input_node", ActionSummary: "type phone", TrafficIDs: []string{"ex2"}})
	_ = st.Append(ActionTraceRecord{ActionID: "a3", IntentID: 10, Action: "tap_node", ActionSummary: "tap submit", TrafficIDs: []string{"ex3"}})

	all := st.List(0, 10)
	if len(all) != 3 || all[0].ActionID != "a3" || all[2].ActionID != "a1" {
		t.Fatalf("expected newest-first list, got %+v", all)
	}
	filtered := st.List(10, 10)
	if len(filtered) != 2 || filtered[0].ActionID != "a3" || filtered[1].ActionID != "a1" {
		t.Fatalf("expected intent 10 filter, got %+v", filtered)
	}
}

func TestAnnotateScreenshotWithSoMAndGridFallback(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 240, 360))
	for y := 0; y < 360; y++ {
		for x := 0; x < 240; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 240, G: 240, B: 240, A: 255})
		}
	}
	var raw bytes.Buffer
	if err := png.Encode(&raw, img); err != nil {
		t.Fatalf("encode test png: %v", err)
	}

	// 1) Sparse widgets (< 3) -> draws coordinate grid.
	outGrid, drewGrid, err := AnnotateScreenshotWithSoM(raw.Bytes(), []UIElement{
		{Index: 0, Clickable: true, Bounds: "[10,20][100,80]"},
	})
	if err != nil || !drewGrid || len(outGrid) == 0 {
		t.Fatalf("expected annotated PNG with grid, drewGrid=%v err=%v", drewGrid, err)
	}
	if _, err := png.Decode(bytes.NewReader(outGrid)); err != nil {
		t.Fatalf("annotated PNG invalid: %v", err)
	}

	// 2) Rich widgets (>= 3) -> draws numbered boxes without grid.
	outBoxes, drewGrid2, err := AnnotateScreenshotWithSoM(raw.Bytes(), []UIElement{
		{Index: 0, Clickable: true, Bounds: "[10,20][100,80]"},
		{Index: 1, Editable: true, Bounds: "[10,100][200,150]"},
		{Index: 2, Clickable: true, Bounds: "[10,170][200,220]"},
	})
	if err != nil || drewGrid2 || len(outBoxes) == 0 {
		t.Fatalf("expected SoM boxes without grid, drewGrid=%v err=%v", drewGrid2, err)
	}
}

func TestPerformUIActionTapAndInputNode(t *testing.T) {
	m := NewManager("")
	var cmds []string
	m.runner = func(ctx context.Context, env []string, name string, args ...string) (string, string, int, error) {
		joined := strings.Join(args, " ")
		cmds = append(cmds, joined)
		if strings.Contains(joined, "cat /data/local/tmp/ui_dump.xml") {
			return `<hierarchy><node index="0" class="android.widget.EditText" resource-id="com.demo:id/et_phone" text="手机号" clickable="true" enabled="true" bounds="[100,200][500,300]"/></hierarchy>`, "", 0, nil
		}
		return "ok", "", 0, nil
	}

	msg, err := m.PerformUIAction(context.Background(), "emulator-5554", UIActionRequest{
		Action:     "input_node",
		ResourceID: "et_phone",
		Text:       "13800138000",
	})
	if err != nil {
		t.Fatalf("input_node failed: %v", err)
	}
	if !strings.Contains(msg, "(300,250)") {
		t.Fatalf("expected center tap at (300,250), got %q", msg)
	}
	joinedAll := strings.Join(cmds, "\n")
	if !strings.Contains(joinedAll, "input tap 300 250") || !strings.Contains(joinedAll, "input text 13800138000") {
		t.Fatalf("expected tap + text adb commands, got:\n%s", joinedAll)
	}
}

func TestWithDeviceLockSerializesConcurrentOps(t *testing.T) {
	m := NewManager("")
	var active int32
	var maxConcurrent int32
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := m.WithDeviceLock(context.Background(), "dev-1", func() error {
				cur := atomic.AddInt32(&active, 1)
				for {
					prev := atomic.LoadInt32(&maxConcurrent)
					if cur <= prev || atomic.CompareAndSwapInt32(&maxConcurrent, prev, cur) {
						break
					}
				}
				time.Sleep(15 * time.Millisecond)
				atomic.AddInt32(&active, -1)
				return nil
			})
			if err != nil {
				t.Errorf("WithDeviceLock failed: %v", err)
			}
		}()
	}
	wg.Wait()
	if maxConcurrent != 1 {
		t.Fatalf("expected strict serialization (max=1), got %d", maxConcurrent)
	}
}

func TestSnapshotAVDAndRootSandboxTar(t *testing.T) {
	m := NewManager("")
	var seenCmds []string
	m.runner = func(ctx context.Context, env []string, name string, args ...string) (string, string, int, error) {
		joined := strings.Join(args, " ")
		seenCmds = append(seenCmds, joined)
		if strings.Contains(joined, "emu avd snapshot list") {
			return "List of snapshots present on all disks:\nID TAG VM SIZE DATE VM CLOCK\n1 auth_user_a 128M 2026-12-22 10:00:00 00:01:02\nOK\n", "", 0, nil
		}
		if strings.Contains(joined, "emu avd snapshot") {
			return "OK", "", 0, nil
		}
		if strings.Contains(joined, "sh ") {
			return "4096\n", "", 0, nil
		}
		return "OK", "", 0, nil
	}

	// 1) AVD path
	info, err := m.SaveSnapshot(context.Background(), "emulator-5554", "com.demo.app", "auth_user_a")
	if err != nil || info.Mode != "avd" {
		t.Fatalf("AVD SaveSnapshot failed: info=%+v err=%v", info, err)
	}
	if err := m.ResetSnapshot(context.Background(), "emulator-5554", "com.demo.app", "auth_user_a"); err != nil {
		t.Fatalf("AVD ResetSnapshot failed: %v", err)
	}
	avdList, err := m.ListSnapshots(context.Background(), "emulator-5554", "com.demo.app")
	if err != nil || len(avdList) != 1 || avdList[0].Name != "auth_user_a" {
		t.Fatalf("AVD ListSnapshots unexpected: %+v err=%v", avdList, err)
	}

	// 2) Root physical device sandbox tar fallback
	info2, err := m.SaveSnapshot(context.Background(), "R5CT123456A", "com.demo.app", "baseline_1")
	if err != nil || info2.Mode != "sandbox_tar" || info2.SizeBytes != 4096 {
		t.Fatalf("Root SaveSnapshot failed: info=%+v err=%v", info2, err)
	}
	if err := m.ResetSnapshot(context.Background(), "R5CT123456A", "com.demo.app", "baseline_1"); err != nil {
		t.Fatalf("Root ResetSnapshot failed: %v", err)
	}

	// 3) Reject unsafe snapshot name
	if _, err := m.SaveSnapshot(context.Background(), "emulator-5554", "com.demo.app", "bad;rm -rf /"); err == nil {
		t.Fatalf("expected invalid snapshot name error")
	}
}
