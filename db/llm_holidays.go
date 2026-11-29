package db

import (
	"fmt"
	"strings"
	"time"
)

// HolidayCalendarEntry marks one local calendar date for all-day off-peak or
// makeup-workday override rules.
type HolidayCalendarEntry struct {
	Day     string `json:"day"`  // YYYY-MM-DD
	Kind    string `json:"kind"` // holiday | workday
	Name    string `json:"name"`
	Builtin bool   `json:"builtin"`
}

const settingCNHolidayCalendarV1 = "cn_holiday_calendar_2025_2027_v1"

// builtinCNHolidayEntries returns the official State Council holiday & makeup
// workday schedules for 2025 (国办发明电〔2024〕12号), 2026 (〔2025〕7号), and
// 2027 (〔2026〕10号).
func builtinCNHolidayEntries() []HolidayCalendarEntry {
	type span struct {
		start, end, name string
	}
	holidays := []span{
		// 2025
		{"2025-01-01", "2025-01-01", "2025 元旦"},
		{"2025-01-28", "2025-02-04", "2025 春节"},
		{"2025-04-04", "2025-04-06", "2025 清明节"},
		{"2025-05-01", "2025-05-05", "2025 劳动节"},
		{"2025-05-31", "2025-06-02", "2025 端午节"},
		{"2025-10-01", "2025-10-08", "2025 国庆节/中秋节"},
		// 2026
		{"2026-01-01", "2026-01-03", "2026 元旦"},
		{"2026-02-15", "2026-02-23", "2026 春节"},
		{"2026-04-04", "2026-04-06", "2026 清明节"},
		{"2026-05-01", "2026-05-05", "2026 劳动节"},
		{"2026-06-19", "2026-06-21", "2026 端午节"},
		{"2026-09-25", "2026-09-27", "2026 中秋节"},
		{"2026-10-01", "2026-10-07", "2026 国庆节"},
		// 2027
		{"2027-01-01", "2027-01-03", "2027 元旦"},
		{"2027-02-05", "2027-02-13", "2027 春节"},
		{"2027-04-03", "2027-04-05", "2027 清明节"},
		{"2027-05-01", "2027-05-05", "2027 劳动节"},
		{"2027-06-09", "2027-06-09", "2027 端午节"},
		{"2027-09-15", "2027-09-15", "2027 中秋节"},
		{"2027-10-01", "2027-10-07", "2027 国庆节"},
	}
	workdays := []struct {
		day, name string
	}{
		// 2025
		{"2025-01-26", "2025 春节调休补班"},
		{"2025-02-08", "2025 春节调休补班"},
		{"2025-04-27", "2025 劳动节调休补班"},
		{"2025-09-28", "2025 国庆节调休补班"},
		{"2025-10-11", "2025 国庆节调休补班"},
		// 2026
		{"2026-01-04", "2026 元旦调休补班"},
		{"2026-02-14", "2026 春节调休补班"},
		{"2026-02-28", "2026 春节调休补班"},
		{"2026-05-09", "2026 劳动节调休补班"},
		{"2026-09-20", "2026 国庆节调休补班"},
		{"2026-10-10", "2026 国庆节调休补班"},
		// 2027
		{"2027-01-31", "2027 春节调休补班"},
		{"2027-02-14", "2027 春节调休补班"},
		{"2027-05-08", "2027 劳动节调休补班"},
		{"2027-09-26", "2027 国庆节调休补班"},
		{"2027-10-09", "2027 国庆节调休补班"},
	}
	var out []HolidayCalendarEntry
	for _, s := range holidays {
		cur, _ := time.Parse("2006-01-02", s.start)
		end, _ := time.Parse("2006-01-02", s.end)
		for !cur.After(end) {
			out = append(out, HolidayCalendarEntry{
				Day:     cur.Format("2006-01-02"),
				Kind:    "holiday",
				Name:    s.name,
				Builtin: true,
			})
			cur = cur.AddDate(0, 0, 1)
		}
	}
	for _, w := range workdays {
		out = append(out, HolidayCalendarEntry{
			Day:     w.day,
			Kind:    "workday",
			Name:    w.name,
			Builtin: true,
		})
	}
	return out
}

func (d *DB) seedCNHolidayCalendar() error {
	if v, _, _ := d.GetSetting(settingCNHolidayCalendarV1); v == "done" {
		return nil
	}
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	for _, e := range builtinCNHolidayEntries() {
		if _, err := tx.Exec(`
INSERT INTO llm_holiday_calendar(day, kind, name, builtin)
VALUES ($1::date, $2, $3, true)
ON CONFLICT (day) DO NOTHING`, e.Day, e.Kind, e.Name); err != nil {
			return fmt.Errorf("seed holiday %s: %w", e.Day, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return d.SetSetting(settingCNHolidayCalendarV1, "done")
}

// ResetBuiltinCNHolidayCalendar restores all built-in official holiday/workday
// entries while keeping any user-added custom dates intact.
func (d *DB) ResetBuiltinCNHolidayCalendar() error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	for _, e := range builtinCNHolidayEntries() {
		if _, err := tx.Exec(`
INSERT INTO llm_holiday_calendar(day, kind, name, builtin)
VALUES ($1::date, $2, $3, true)
ON CONFLICT (day) DO UPDATE
  SET kind = EXCLUDED.kind, name = EXCLUDED.name, builtin = true`,
			e.Day, e.Kind, e.Name); err != nil {
			return fmt.Errorf("reset holiday %s: %w", e.Day, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return d.SetSetting(settingCNHolidayCalendarV1, "done")
}

// ListHolidayCalendar returns calendar entries (optionally filtered by calendar
// year > 0) alongside the sorted list of available years.
func (d *DB) ListHolidayCalendar(year int) ([]HolidayCalendarEntry, []int, error) {
	yRows, err := d.Query(`SELECT DISTINCT EXTRACT(YEAR FROM day)::int FROM llm_holiday_calendar ORDER BY 1 DESC`)
	if err != nil {
		return nil, nil, err
	}
	defer yRows.Close() //nolint:errcheck
	years := []int{}
	for yRows.Next() {
		var y int
		if err := yRows.Scan(&y); err != nil {
			return nil, nil, err
		}
		years = append(years, y)
	}
	if err := yRows.Err(); err != nil {
		return nil, nil, err
	}

	q := `SELECT to_char(day,'YYYY-MM-DD'), kind, name, builtin FROM llm_holiday_calendar`
	var args []any
	if year > 0 {
		q += ` WHERE EXTRACT(YEAR FROM day)::int = $1`
		args = append(args, year)
	}
	q += ` ORDER BY day ASC`
	rows, err := d.Query(q, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close() //nolint:errcheck
	out := []HolidayCalendarEntry{}
	for rows.Next() {
		var e HolidayCalendarEntry
		if err := rows.Scan(&e.Day, &e.Kind, &e.Name, &e.Builtin); err != nil {
			return nil, nil, err
		}
		out = append(out, e)
	}
	return out, years, rows.Err()
}

func validateHolidayDay(day string) (string, error) {
	day = strings.TrimSpace(day)
	t, err := time.Parse("2006-01-02", day)
	if err != nil || t.Format("2006-01-02") != day {
		return "", fmt.Errorf("日期 %q 必须是 YYYY-MM-DD 格式", day)
	}
	return day, nil
}

// UpsertHolidayCalendarEntry creates or updates a custom/overridden date in
// llm_holiday_calendar.
func (d *DB) UpsertHolidayCalendarEntry(e HolidayCalendarEntry) error {
	day, err := validateHolidayDay(e.Day)
	if err != nil {
		return err
	}
	kind := strings.TrimSpace(e.Kind)
	if kind != "holiday" && kind != "workday" {
		return fmt.Errorf("日历类型必须是 holiday 或 workday")
	}
	name := strings.TrimSpace(e.Name)
	_, err = d.Exec(`
INSERT INTO llm_holiday_calendar(day, kind, name, builtin)
VALUES ($1::date, $2, $3, false)
ON CONFLICT (day) DO UPDATE
  SET kind = EXCLUDED.kind, name = EXCLUDED.name, builtin = false`,
		day, kind, name)
	return err
}

// DeleteHolidayCalendarDay removes a single date entry from llm_holiday_calendar.
func (d *DB) DeleteHolidayCalendarDay(day string) error {
	norm, err := validateHolidayDay(day)
	if err != nil {
		return err
	}
	_, err = d.Exec(`DELETE FROM llm_holiday_calendar WHERE day = $1::date`, norm)
	return err
}
