// bladeeval prints an offline quality report for one task/exploration. It is a
// read-only regression helper for comparing prompt/projection/evidence changes.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/lin9527ya/blade/db"
)

func main() {
	dsn := flag.String("dsn", os.Getenv("BLADE_PG_DSN"), "PostgreSQL DSN (default: BLADE_PG_DSN)")
	expID := flag.Int64("exploration", 0, "exploration id")
	taskID := flag.Int64("task", 0, "task id (resolves its exploration)")
	timeline := flag.Bool("timeline", false, "print merged blackboard/activity timeline instead of metrics")
	events := flag.Bool("events", false, "print normalized execution events/tool pairs/handles for an intent")
	project := flag.Bool("project", false, "consume one Observer/Projector batch from the persisted watermark")
	stream := flag.String("stream", "cli", "observer stream name for -project")
	batchLimit := flag.Int("batch-limit", 100, "max events for -project")
	intentID := flag.Int64("intent", 0, "intent id for -events")
	timelineLimit := flag.Int("timeline-limit", 200, "max timeline rows")
	flag.Parse()
	if *dsn == "" {
		if v, _, err := db.DSN(); err == nil {
			*dsn = v
		}
	}
	if *dsn == "" {
		fmt.Fprintln(os.Stderr, "dsn required: -dsn or BLADE_PG_DSN")
		os.Exit(2)
	}
	d, err := db.Open(*dsn)
	if err != nil {
		fmt.Fprintln(os.Stderr, "open:", err)
		os.Exit(1)
	}
	defer d.Close()
	if *expID == 0 && *taskID > 0 {
		if err := d.QueryRow(`SELECT exploration_id FROM tasks WHERE id=$1 AND deleted_at IS NULL`, *taskID).Scan(expID); err != nil {
			fmt.Fprintln(os.Stderr, "resolve task:", err)
			os.Exit(1)
		}
	}
	if *expID <= 0 {
		fmt.Fprintln(os.Stderr, "exploration or task id required")
		os.Exit(2)
	}
	store := d.Exploration(*expID)
	if *project {
		batch, err := store.ObserverBatch(*stream, *batchLimit)
		if err != nil {
			fmt.Fprintln(os.Stderr, "project:", err)
			os.Exit(1)
		}
		wm, _ := store.ObserverWatermark(*stream)
		b, _ := json.MarshalIndent(map[string]any{"stream": *stream, "watermark": wm, "events": batch}, "", "  ")
		fmt.Println(string(b))
		return
	}
	if *events {
		if *intentID <= 0 {
			fmt.Fprintln(os.Stderr, "-events requires -intent")
			os.Exit(2)
		}
		ev, err := store.ExecutionEvents(*intentID, 0, 200)
		if err != nil {
			fmt.Fprintln(os.Stderr, "events:", err)
			os.Exit(1)
		}
		pairs, _ := store.ToolPairs(*intentID, 100)
		handles, _ := store.ExecutionHandles(*intentID, 100)
		signals, _ := store.IntentLoopSignals(*intentID)
		usage, _ := store.IntentBudgetUsage(*intentID)
		b, _ := json.MarshalIndent(map[string]any{
			"events": ev, "tool_pairs": pairs, "executions": handles,
			"loop_signals": signals, "budget_usage": usage,
		}, "", "  ")
		fmt.Println(string(b))
		return
	}
	if *timeline {
		rows, err := store.Timeline(*timelineLimit)
		if err != nil {
			fmt.Fprintln(os.Stderr, "timeline:", err)
			os.Exit(1)
		}
		b, _ := json.MarshalIndent(rows, "", "  ")
		fmt.Println(string(b))
		return
	}
	eval, err := store.Evaluate()
	if err != nil {
		fmt.Fprintln(os.Stderr, "evaluate:", err)
		os.Exit(1)
	}
	b, _ := json.MarshalIndent(eval, "", "  ")
	fmt.Println(string(b))
}
