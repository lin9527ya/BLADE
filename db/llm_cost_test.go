package db

import (
	"fmt"
	"math"
	"testing"
	"time"
)

func TestCostSummaryAndBudget(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer d.Close()

	model := "cost-test-model"
	unpriced := "cost-test-unpriced"
	profile := "cost-test-profile"
	cleanup := func() {
		_, _ = d.Exec(`DELETE FROM llm_usage WHERE model = ANY($1::text[])`, []string{model, unpriced})
		_, _ = d.Exec(`DELETE FROM llm_prices WHERE model = ANY($1::text[])`, []string{model, "default"})
	}
	cleanup()
	defer cleanup()

	// Preserve operator settings if the test DB happens to have them.
	oldBudget, hadBudget, _ := d.GetSetting(settingLLMMonthlyBudget)
	oldAlert, hadAlert, _ := d.GetSetting(settingLLMBudgetAlert)
	defer func() {
		if hadBudget {
			_ = d.SetSetting(settingLLMMonthlyBudget, oldBudget)
		} else {
			_, _ = d.Exec(`DELETE FROM settings WHERE key=$1`, settingLLMMonthlyBudget)
		}
		if hadAlert {
			_ = d.SetSetting(settingLLMBudgetAlert, oldAlert)
		} else {
			_, _ = d.Exec(`DELETE FROM settings WHERE key=$1`, settingLLMBudgetAlert)
		}
	}()

	if err := d.InsertLLMUsage(&LLMUsage{TaskID: "cost-test-task", Worker: "worker", Model: model, ProfileName: profile,
		InputTokens: 1_000_000, OutputTokens: 500_000, CacheRead: 200_000}); err != nil {
		t.Fatal(err)
	}
	if err := d.InsertLLMUsage(&LLMUsage{TaskID: "cost-test-task", Worker: "worker", Model: unpriced, ProfileName: profile,
		InputTokens: 100_000, OutputTokens: 50_000}); err != nil {
		t.Fatal(err)
	}
	if err := d.ReplaceLLMPrices([]LLMPrice{{Model: model, InputPerMillion: 10, OutputPerMillion: 20, CacheReadPerMillion: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := d.SetSetting(settingLLMMonthlyBudget, "10"); err != nil {
		t.Fatal(err)
	}
	if err := d.SetSetting(settingLLMBudgetAlert, "80"); err != nil {
		t.Fatal(err)
	}

	summary, err := d.CostSummary(30)
	if err != nil {
		t.Fatal(err)
	}
	// (800k*10 + 200k*1 + 500k*20)/1e6 = 18.2
	if math.Abs(summary.Total.CostUSD-18.2) > 0.0001 {
		t.Fatalf("cost = %v, want 18.2: %+v", summary.Total.CostUSD, summary.Total)
	}
	if summary.Total.UnpricedTokens < 150_000 {
		t.Fatalf("unpriced tokens = %d, want at least 150000", summary.Total.UnpricedTokens)
	}
	if summary.BudgetStatus != "exceeded" {
		t.Fatalf("budget status = %q, want exceeded", summary.BudgetStatus)
	}
	if len(summary.ByModel) == 0 || len(summary.Daily) == 0 {
		t.Fatalf("summary empty: %+v", summary)
	}
	items, err := d.ListInboxItems(100)
	if err != nil {
		t.Fatal(err)
	}
	sawBudget := false
	for _, item := range items {
		if item.Kind == "budget" {
			sawBudget = true
		}
	}
	if !sawBudget {
		t.Fatalf("inbox missing budget alert: %+v", items)
	}
}

func TestCostSummaryOffpeakWindow(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer d.Close()

	model := "cost-test-offpeak-model"
	peakWorker := "cost-test-peak"
	offpeakWorker := "cost-test-offpeak"
	cleanup := func() {
		_, _ = d.Exec(`DELETE FROM llm_usage WHERE model=$1`, model)
		_, _ = d.Exec(`DELETE FROM llm_prices WHERE model=$1`, model)
	}
	cleanup()
	defer cleanup()

	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	// Beijing 10:00 (peak) and 03:00 (offpeak), with an offpeak window 00:30–08:30.
	peakAt := costTestAt(loc, 10, 0)
	offpeakAt := costTestAt(loc, 3, 0)
	for _, item := range []struct {
		worker string
		at     time.Time
	}{
		{peakWorker, peakAt},
		{offpeakWorker, offpeakAt},
	} {
		if err := d.InsertLLMUsage(&LLMUsage{TaskID: "cost-test-offpeak-task", Worker: item.worker, Model: model,
			ProfileName: "cost-test-offpeak-profile", InputTokens: 1_000_000, OutputTokens: 500_000, CacheRead: 200_000}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(`UPDATE llm_usage SET ts=$1 WHERE model=$2 AND worker=$3`, item.at, model, item.worker); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.ReplaceLLMPrices([]LLMPrice{{
		Model: model, InputPerMillion: 10, OutputPerMillion: 20, CacheReadPerMillion: 1,
		OffpeakWindows: []LLMOffpeakWindow{{Start: "00:30", End: "08:30"}}, OffpeakTimezone: "Asia/Shanghai",
		OffpeakInputPerMillion: 4, OffpeakOutputPerMillion: 8, OffpeakCacheReadPerMillion: 0.5,
	}}); err != nil {
		t.Fatal(err)
	}
	summary, err := d.CostSummary(30)
	if err != nil {
		t.Fatal(err)
	}
	var row *CostModel
	for _, m := range summary.ByModel {
		if m.Model == model {
			row = &m
			break
		}
	}
	if row == nil {
		t.Fatalf("model %s missing from summary: %+v", model, summary.ByModel)
	}
	// Peak: (800k*10 + 200k*1 + 500k*20)/1e6 = 18.2
	// Offpeak: (800k*4 + 200k*0.5 + 500k*8)/1e6 = 7.3
	if math.Abs(row.PeakCostUSD-18.2) > 0.0001 || math.Abs(row.OffpeakCostUSD-7.3) > 0.0001 {
		t.Fatalf("peak/offpeak = %.4f/%.4f, want 18.2/7.3 (%+v)", row.PeakCostUSD, row.OffpeakCostUSD, row)
	}
	if math.Abs(row.CostUSD-25.5) > 0.0001 {
		t.Fatalf("total cost = %.4f, want 25.5", row.CostUSD)
	}
}

func TestCostSummaryOffpeakCrossMidnight(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer d.Close()

	model := "cost-test-offpeak-midnight"
	peakWorker := "cost-test-midnight-peak"
	offpeakWorker := "cost-test-midnight-offpeak"
	cleanup := func() {
		_, _ = d.Exec(`DELETE FROM llm_usage WHERE model=$1`, model)
		_, _ = d.Exec(`DELETE FROM llm_prices WHERE model=$1`, model)
	}
	cleanup()
	defer cleanup()

	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	// Beijing 12:00 (peak) and 23:00 (offpeak) with a 22:30–08:30 window.
	peakAt := costTestAt(loc, 12, 0)
	offpeakAt := costTestAt(loc, 23, 0)
	for _, item := range []struct {
		worker string
		at     time.Time
	}{
		{peakWorker, peakAt},
		{offpeakWorker, offpeakAt},
	} {
		if err := d.InsertLLMUsage(&LLMUsage{TaskID: "cost-test-offpeak-midnight-task", Worker: item.worker, Model: model,
			ProfileName: "cost-test-offpeak-midnight-profile", InputTokens: 1_000_000, OutputTokens: 500_000, CacheRead: 200_000}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(`UPDATE llm_usage SET ts=$1 WHERE model=$2 AND worker=$3`, item.at, model, item.worker); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.ReplaceLLMPrices([]LLMPrice{{
		Model: model, InputPerMillion: 10, OutputPerMillion: 20, CacheReadPerMillion: 1,
		OffpeakWindows: []LLMOffpeakWindow{{Start: "22:30", End: "08:30"}}, OffpeakTimezone: "Asia/Shanghai",
		OffpeakInputPerMillion: 4, OffpeakOutputPerMillion: 8, OffpeakCacheReadPerMillion: 0.5,
	}}); err != nil {
		t.Fatal(err)
	}
	summary, err := d.CostSummary(30)
	if err != nil {
		t.Fatal(err)
	}
	var row *CostModel
	for _, m := range summary.ByModel {
		if m.Model == model {
			row = &m
			break
		}
	}
	if row == nil {
		t.Fatalf("model %s missing from summary: %+v", model, summary.ByModel)
	}
	if math.Abs(row.PeakCostUSD-18.2) > 0.0001 || math.Abs(row.OffpeakCostUSD-7.3) > 0.0001 {
		t.Fatalf("cross-midnight peak/offpeak = %.4f/%.4f, want 18.2/7.3 (%+v)", row.PeakCostUSD, row.OffpeakCostUSD, row)
	}
}

func TestNormalizeLLMPriceOffpeakValidation(t *testing.T) {
	valid := LLMPrice{Model: "deepseek-chat", InputPerMillion: 1, OffpeakWindows: []LLMOffpeakWindow{{Start: "22:30", End: "08:30"}}, OffpeakTimezone: "Asia/Shanghai"}
	if _, err := normalizeLLMPrice(valid); err != nil {
		t.Fatalf("valid cross-midnight window rejected: %v", err)
	}
	noWindow := LLMPrice{Model: "plain", InputPerMillion: 1}
	if got, err := normalizeLLMPrice(noWindow); err != nil || got.OffpeakTimezone != "Asia/Shanghai" {
		t.Fatalf("default timezone = %q, err=%v", got.OffpeakTimezone, err)
	}
	for name, item := range map[string]LLMPrice{
		"start only":     {Model: "m", OffpeakWindows: []LLMOffpeakWindow{{Start: "22:30"}}},
		"end only":       {Model: "m", OffpeakWindows: []LLMOffpeakWindow{{End: "08:30"}}},
		"equal":          {Model: "m", OffpeakWindows: []LLMOffpeakWindow{{Start: "08:30", End: "08:30"}}},
		"bad format":     {Model: "m", OffpeakWindows: []LLMOffpeakWindow{{Start: "8:30", End: "09:30"}}},
		"bad timezone":   {Model: "m", OffpeakWindows: []LLMOffpeakWindow{{Start: "22:30", End: "08:30"}}, OffpeakTimezone: "Mars/Olympus"},
		"duplicate":      {Model: "m", OffpeakWindows: []LLMOffpeakWindow{{Start: "00:30", End: "08:30"}, {Start: "00:30", End: "08:30"}}},
		"negative price": {Model: "m", OffpeakInputPerMillion: -1},
	} {
		if _, err := normalizeLLMPrice(item); err == nil {
			t.Errorf("%s: expected validation error", name)
		}
	}
}

func TestCostSummaryMultipleOffpeakWindows(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer d.Close()

	model := "cost-test-multi-offpeak"
	workers := []string{"cost-test-multi-peak", "cost-test-multi-night", "cost-test-multi-noon"}
	cleanup := func() {
		_, _ = d.Exec(`DELETE FROM llm_usage WHERE model=$1`, model)
		_, _ = d.Exec(`DELETE FROM llm_prices WHERE model=$1`, model)
	}
	cleanup()
	defer cleanup()

	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	// Two off-peak windows: 00:30–08:30 and 12:00–14:00.
	times := []time.Time{
		costTestAt(loc, 10, 0),
		costTestAt(loc, 3, 0),
		costTestAt(loc, 13, 0),
	}
	for i, worker := range workers {
		if err := d.InsertLLMUsage(&LLMUsage{TaskID: "cost-test-multi-offpeak-task", Worker: worker, Model: model,
			ProfileName: "cost-test-multi-offpeak-profile", InputTokens: 1_000_000, OutputTokens: 500_000}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(`UPDATE llm_usage SET ts=$1 WHERE model=$2 AND worker=$3`, times[i], model, worker); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.ReplaceLLMPrices([]LLMPrice{{
		Model: model, InputPerMillion: 10, OutputPerMillion: 20,
		OffpeakWindows:  []LLMOffpeakWindow{{Start: "00:30", End: "08:30"}, {Start: "12:00", End: "14:00"}},
		OffpeakTimezone: "Asia/Shanghai", OffpeakInputPerMillion: 4, OffpeakOutputPerMillion: 8,
	}}); err != nil {
		t.Fatal(err)
	}
	summary, err := d.CostSummary(30)
	if err != nil {
		t.Fatal(err)
	}
	var row *CostModel
	for _, m := range summary.ByModel {
		if m.Model == model {
			row = &m
			break
		}
	}
	if row == nil {
		t.Fatalf("model %s missing from summary: %+v", model, summary.ByModel)
	}
	// Peak: 1M*10 + 0.5M*20 = 20.
	// Each off-peak window: 1M*4 + 0.5M*8 = 8; two windows = 16.
	if math.Abs(row.PeakCostUSD-20) > 0.0001 || math.Abs(row.OffpeakCostUSD-16) > 0.0001 {
		t.Fatalf("multi-window peak/offpeak = %.4f/%.4f, want 20/16 (%+v)", row.PeakCostUSD, row.OffpeakCostUSD, row)
	}
}

func TestTokenByModelIncludesCostAndUnpriced(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer d.Close()

	taskID := "cost-test-by-model-task"
	pricedModel := "cost-test-by-model-priced"
	unpricedModel := "cost-test-by-model-unpriced"
	cleanup := func() {
		_, _ = d.Exec(`DELETE FROM llm_usage WHERE task_id=$1`, taskID)
		_, _ = d.Exec(`DELETE FROM llm_prices WHERE model = ANY($1::text[])`, []string{pricedModel, "default"})
	}
	cleanup()
	defer cleanup()

	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	peakAt := costTestAt(loc, 10, 0)
	offpeakAt := costTestAt(loc, 3, 0)

	for _, entry := range []struct {
		worker string
		model  string
		inTok  int
		outTok int
		crTok  int
		at     time.Time
	}{
		{"w-peak", pricedModel, 1_000_000, 500_000, 200_000, peakAt},
		{"w-offpeak", pricedModel, 1_000_000, 500_000, 0, offpeakAt},
		{"w-unpriced", unpricedModel, 200_000, 100_000, 0, peakAt},
	} {
		if err := d.InsertLLMUsage(&LLMUsage{
			TaskID: taskID, Worker: entry.worker, Model: entry.model,
			InputTokens: entry.inTok, OutputTokens: entry.outTok, CacheRead: entry.crTok,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(`UPDATE llm_usage SET ts=$1 WHERE task_id=$2 AND worker=$3`, entry.at, taskID, entry.worker); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.ReplaceLLMPrices([]LLMPrice{{
		Model: pricedModel, InputPerMillion: 10, OutputPerMillion: 20, CacheReadPerMillion: 1,
		OffpeakWindows:  []LLMOffpeakWindow{{Start: "00:30", End: "08:30"}},
		OffpeakTimezone: "Asia/Shanghai", OffpeakInputPerMillion: 4, OffpeakOutputPerMillion: 8,
	}}); err != nil {
		t.Fatal(err)
	}

	got, err := d.TokenByModel(taskID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("len(TokenByModel) = %d, want 2 (%+v)", len(got), got)
	}
	// Peak: (800k*10 + 200k*1 + 500k*20)/1e6 = 18.2; Offpeak: (1M*4 + 500k*8)/1e6 = 8.0 => total 26.2.
	if got[0].Model != pricedModel || got[0].Calls != 2 || !got[0].Priced || math.Abs(got[0].CostUSD-26.2) > 0.0001 {
		t.Fatalf("priced row = %+v, want model=%s calls=2 priced=true cost=26.2", got[0], pricedModel)
	}
	if got[1].Model != unpricedModel || got[1].Calls != 1 || got[1].Priced || got[1].CostUSD != 0 {
		t.Fatalf("unpriced row = %+v, want model=%s calls=1 priced=false cost=0", got[1], unpricedModel)
	}
}

func TestCNHolidaySeedValidity(t *testing.T) {
	entries := builtinCNHolidayEntries()
	if len(entries) < 70 {
		t.Fatalf("expected 2025-2027 holiday+workday entries, got %d", len(entries))
	}
	seen := map[string]string{}
	for _, e := range entries {
		dt, err := time.Parse("2006-01-02", e.Day)
		if err != nil {
			t.Fatalf("bad seeded date %q: %v", e.Day, err)
		}
		if prev, dup := seen[e.Day]; dup {
			t.Fatalf("duplicate calendar date %s (%s vs %s)", e.Day, prev, e.Kind)
		}
		seen[e.Day] = e.Kind
		if e.Kind == "workday" && dt.Weekday() != time.Saturday && dt.Weekday() != time.Sunday {
			t.Fatalf("seeded makeup workday %s (%s) falls on %s, want Saturday/Sunday", e.Day, e.Name, dt.Weekday())
		}
	}
	for _, mustHoliday := range []string{"2025-01-28", "2026-02-16", "2026-10-05", "2027-02-05", "2027-06-09"} {
		if seen[mustHoliday] != "holiday" {
			t.Fatalf("expected %s to be seeded holiday, got %q", mustHoliday, seen[mustHoliday])
		}
	}
	for _, mustWorkday := range []string{"2025-01-26", "2026-02-14", "2026-10-10", "2027-01-31", "2027-10-09"} {
		if seen[mustWorkday] != "workday" {
			t.Fatalf("expected %s to be seeded workday, got %q", mustWorkday, seen[mustWorkday])
		}
	}
}

func TestCostSummaryWeekendsAndCNHolidays(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer d.Close()

	model := "cost-test-deepseek-calendar"
	taskID := "cost-test-deepseek-calendar-task"
	cleanup := func() {
		_, _ = d.Exec(`DELETE FROM llm_usage WHERE model=$1`, model)
		_, _ = d.Exec(`DELETE FROM llm_prices WHERE model=$1`, model)
		_, _ = d.Exec(`DELETE FROM llm_holiday_calendar WHERE day='2026-11-25'::date`)
	}
	cleanup()
	defer cleanup()

	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	// Each call uses 1M input / 500k output:
	//   Peak price:    1M*10 + 0.5M*20 = 20
	//   Offpeak price: 1M*4  + 0.5M*8  = 8
	// Dates chosen relative to "now" (all within recent 3660-day CostSummary window):
	//  - 2026-11-26 14:00 (Thu normal workday daytime)      -> peak
	//  - 2026-11-29 14:00 (Sun normal weekend daytime)      -> offpeak (weekend)
	//  - 2026-02-16 14:00 (Mon Spring Festival holiday)     -> offpeak (CN holiday)
	//  - 2026-02-14 14:00 (Sat makeup workday daytime)      -> peak by default, offpeak if workdays_as_weekend=true
	//  - 2026-02-14 03:00 (Sat makeup workday night window) -> offpeak (00:30-08:30 window)
	entries := []struct {
		worker string
		at     time.Time
	}{
		{"w-weekday-day", time.Date(2026, 11, 26, 14, 0, 0, 0, loc).UTC()},
		{"w-weekend-day", time.Date(2026, 11, 29, 14, 0, 0, 0, loc).UTC()},
		{"w-holiday-mon-day", time.Date(2026, 2, 16, 14, 0, 0, 0, loc).UTC()},
		{"w-makeup-sat-day", time.Date(2026, 2, 14, 14, 0, 0, 0, loc).UTC()},
		{"w-makeup-sat-night", time.Date(2026, 2, 14, 3, 0, 0, 0, loc).UTC()},
	}
	for _, e := range entries {
		if err := d.InsertLLMUsage(&LLMUsage{
			TaskID: taskID, Worker: e.worker, Model: model, ProfileName: "ds-test",
			InputTokens: 1_000_000, OutputTokens: 500_000,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(`UPDATE llm_usage SET ts=$1 WHERE model=$2 AND worker=$3`, e.at, model, e.worker); err != nil {
			t.Fatal(err)
		}
	}

	// 1) Weekends + CN holidays + daily night window (makeup Sat treated as workday by default)
	if err := d.ReplaceLLMPrices([]LLMPrice{{
		Model: model, InputPerMillion: 10, OutputPerMillion: 20,
		OffpeakWindows:         []LLMOffpeakWindow{{Start: "00:30", End: "08:30"}},
		OffpeakTimezone:        "Asia/Shanghai",
		OffpeakWeekends:        true,
		OffpeakCNHolidays:      true,
		OffpeakInputPerMillion: 4, OffpeakOutputPerMillion: 8,
	}}); err != nil {
		t.Fatal(err)
	}
	sum, err := d.CostSummary(3650)
	if err != nil {
		t.Fatal(err)
	}
	var row *CostModel
	for i := range sum.ByModel {
		if sum.ByModel[i].Model == model {
			row = &sum.ByModel[i]
			break
		}
	}
	if row == nil {
		t.Fatalf("model missing from summary")
	}
	// Peak: Thu day + Makeup Sat day = 2 * 20 = 40
	// Offpeak: Sun day + Mon holiday + Makeup Sat night = 3 * 8 = 24
	if math.Abs(row.PeakCostUSD-40) > 0.0001 || math.Abs(row.OffpeakCostUSD-24) > 0.0001 {
		t.Fatalf("calendar mode peak/offpeak = %.2f/%.2f, want 40/24", row.PeakCostUSD, row.OffpeakCostUSD)
	}
	byTask, err := d.TokenByModel(taskID)
	if err != nil || len(byTask) != 1 || math.Abs(byTask[0].CostUSD-64) > 0.0001 {
		t.Fatalf("TokenByModel = %+v (err=%v), want cost=64", byTask, err)
	}

	// 2) Setting offpeak_cn_workdays_as_weekend=true turns Makeup Sat daytime into offpeak too.
	if err := d.ReplaceLLMPrices([]LLMPrice{{
		Model: model, InputPerMillion: 10, OutputPerMillion: 20,
		OffpeakWindows:             []LLMOffpeakWindow{{Start: "00:30", End: "08:30"}},
		OffpeakTimezone:            "Asia/Shanghai",
		OffpeakWeekends:            true,
		OffpeakCNHolidays:          true,
		OffpeakCNWorkdaysAsWeekend: true,
		OffpeakInputPerMillion:     4, OffpeakOutputPerMillion: 8,
	}}); err != nil {
		t.Fatal(err)
	}
	sum, err = d.CostSummary(3650)
	if err != nil {
		t.Fatal(err)
	}
	row = nil
	for i := range sum.ByModel {
		if sum.ByModel[i].Model == model {
			row = &sum.ByModel[i]
			break
		}
	}
	if math.Abs(row.PeakCostUSD-20) > 0.0001 || math.Abs(row.OffpeakCostUSD-32) > 0.0001 {
		t.Fatalf("workdays-as-weekend peak/offpeak = %.2f/%.2f, want 20/32", row.PeakCostUSD, row.OffpeakCostUSD)
	}

	// 3) Weekend/Holiday-only pricing WITHOUT daily windows must still apply offpeak prices!
	if err := d.ReplaceLLMPrices([]LLMPrice{{
		Model: model, InputPerMillion: 10, OutputPerMillion: 20,
		OffpeakTimezone:        "Asia/Shanghai",
		OffpeakWeekends:        true,
		OffpeakCNHolidays:      true,
		OffpeakInputPerMillion: 4, OffpeakOutputPerMillion: 8,
	}}); err != nil {
		t.Fatal(err)
	}
	// Custom holiday added on 2026-11-25 (Wednesday) should make a call on 2026-11-25 14:00 offpeak.
	if err := d.UpsertHolidayCalendarEntry(HolidayCalendarEntry{Day: "2026-11-25", Kind: "holiday", Name: "公司调休测试"}); err != nil {
		t.Fatal(err)
	}
	if err := d.InsertLLMUsage(&LLMUsage{
		TaskID: taskID, Worker: "w-custom-holiday", Model: model, ProfileName: "ds-test",
		InputTokens: 1_000_000, OutputTokens: 500_000,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE llm_usage SET ts=$1 WHERE model=$2 AND worker='w-custom-holiday'`,
		time.Date(2026, 11, 25, 14, 0, 0, 0, loc).UTC(), model); err != nil {
		t.Fatal(err)
	}
	byTask, err = d.TokenByModel(taskID)
	if err != nil || len(byTask) != 1 {
		t.Fatalf("TokenByModel err=%v rows=%+v", err, byTask)
	}
	// Without daily windows:
	//  Peak: Thu day + Makeup Sat day + Makeup Sat night = 3 * 20 = 60
	//  Offpeak: Sun day + Mon holiday + Custom Wed holiday = 3 * 8 = 24
	//  Total = 84
	if math.Abs(byTask[0].CostUSD-84) > 0.0001 {
		t.Fatalf("weekend/holiday-only without daily windows = %.2f, want 84", byTask[0].CostUSD)
	}
}

func TestSessionAndConversationTokensByModel(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer d.Close()

	oldPrices, err := d.ListLLMPrices()
	if err != nil {
		t.Fatal(err)
	}
	restorePrices := make([]LLMPrice, 0, len(oldPrices))
	for _, p := range oldPrices {
		restorePrices = append(restorePrices, *p)
	}

	taskID := "session-conv-cost-task"
	model := "session-cost-model"
	conv, err := d.CreateConversation("assistant", "cost-test", nil)
	if err != nil {
		t.Fatal(err)
	}
	cleanup := func() {
		_, _ = d.Exec(`DELETE FROM llm_usage WHERE task_id=$1 OR session_id=$2`, taskID, fmt.Sprintf("conv-%d", conv.ID))
		_ = d.DeleteConversation(conv.ID)
		_ = d.ReplaceLLMPrices(restorePrices)
	}
	_, _ = d.Exec(`DELETE FROM llm_usage WHERE task_id=$1 OR model=$2`, taskID, model)
	defer cleanup()

	if err := d.ReplaceLLMPrices([]LLMPrice{{
		Model: model, InputPerMillion: 10, OutputPerMillion: 20, CacheReadPerMillion: 1,
	}}); err != nil {
		t.Fatal(err)
	}

	loc, _ := time.LoadLocation("Asia/Shanghai")
	ts := time.Date(2026, 11, 26, 14, 0, 0, 0, loc).UTC()
	rows := []LLMUsage{
		{TaskID: taskID, ExplorationID: 77, Worker: "goals", SessionID: "exp77-goals", Model: model, InputTokens: 1_000_000},
		{TaskID: taskID, ExplorationID: 77, Worker: "planner", SessionID: "exp77-planner", Model: model, InputTokens: 2_000_000},
		{TaskID: taskID, ExplorationID: 77, Worker: "verify_evidence", SessionID: "exp77-planner-s1", Model: model, InputTokens: 500_000},
		{TaskID: taskID, ExplorationID: 77, Worker: "main", SessionID: "exp77-main", Model: model, InputTokens: 1_000_000},
		{TaskID: taskID, ExplorationID: 77, Worker: "main", SessionID: "exp77-main-s1", Model: model, OutputTokens: 500_000},
		{TaskID: taskID, ExplorationID: 77, Worker: "worker", SessionID: "exp77-worker-i9", Model: model, InputTokens: 4_000_000},
		{Worker: "assistant", SessionID: fmt.Sprintf("conv-%d", conv.ID), Model: model, OutputTokens: 1_000_000},
	}
	for i := range rows {
		if err := d.InsertLLMUsage(&rows[i]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`UPDATE llm_usage SET ts=$1 WHERE task_id=$2 OR session_id=$3`, ts, taskID, fmt.Sprintf("conv-%d", conv.ID)); err != nil {
		t.Fatal(err)
	}

	planStats, err := d.SessionTokensByModel(taskID, 77, "plan")
	if err != nil || len(planStats) != 1 || math.Abs(planStats[0].CostUSD-35) > 0.0001 {
		t.Fatalf("plan cost = %+v (err=%v), want $35", planStats, err)
	}
	main0Stats, err := d.SessionTokensByModel(taskID, 77, "main:0")
	if err != nil || len(main0Stats) != 1 || math.Abs(main0Stats[0].CostUSD-10) > 0.0001 {
		t.Fatalf("main:0 cost = %+v (err=%v), want $10", main0Stats, err)
	}
	main1Stats, err := d.SessionTokensByModel(taskID, 77, "main:1")
	if err != nil || len(main1Stats) != 1 || math.Abs(main1Stats[0].CostUSD-10) > 0.0001 {
		t.Fatalf("main:1 cost = %+v (err=%v), want $10", main1Stats, err)
	}
	workerStats, err := d.SessionTokensByModel(taskID, 77, "intent:9")
	if err != nil || len(workerStats) != 0 {
		t.Fatalf("worker session query should return empty, got %+v (err=%v)", workerStats, err)
	}
	convStats, err := d.ConversationTokensByModel(conv.ID)
	if err != nil || len(convStats) != 1 || math.Abs(convStats[0].CostUSD-20) > 0.0001 {
		t.Fatalf("conversation cost = %+v (err=%v), want $20", convStats, err)
	}
}

// costTestAt builds a recent timestamp in loc so the 30-day CostSummary window
// does not rot as wall-clock time advances past hardcoded fixture dates.
func costTestAt(loc *time.Location, hour, minute int) time.Time {
	d := time.Now().In(loc).AddDate(0, 0, -1)
	return time.Date(d.Year(), d.Month(), d.Day(), hour, minute, 0, 0, loc).UTC()
}
