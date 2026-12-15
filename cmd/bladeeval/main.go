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
	eval, err := d.Exploration(*expID).Evaluate()
	if err != nil {
		fmt.Fprintln(os.Stderr, "evaluate:", err)
		os.Exit(1)
	}
	b, _ := json.MarshalIndent(eval, "", "  ")
	fmt.Println(string(b))
}
