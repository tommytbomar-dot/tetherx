package budget

import "time"

// clampDay keeps a reset day within 1..31 (0 or out of range = 1).
func clampDay(d int) int {
	if d < 1 || d > 31 {
		return 1
	}
	return d
}

func daysIn(y int, m time.Month, loc *time.Location) int {
	return time.Date(y, m+1, 0, 0, 0, 0, 0, loc).Day()
}

// resetDate is the reset instant in month m of year y: day resetDay, clamped to
// the month's last day (reset_day 31 in February resets on the 28th/29th).
func resetDate(y int, m time.Month, resetDay int, loc *time.Location) time.Time {
	// Normalise month overflow first so daysIn sees a real month.
	n := time.Date(y, m, 1, 0, 0, 0, 0, loc)
	d := clampDay(resetDay)
	if last := daysIn(n.Year(), n.Month(), loc); d > last {
		d = last
	}
	return time.Date(n.Year(), n.Month(), d, 0, 0, 0, 0, loc)
}

// CycleBounds returns the [start, end) of the monthly cycle containing now.
func CycleBounds(now time.Time, resetDay int) (time.Time, time.Time) {
	loc := now.Location()
	start := resetDate(now.Year(), now.Month(), resetDay, loc)
	if now.Before(start) {
		start = resetDate(now.Year(), now.Month()-1, resetDay, loc)
	}
	end := resetDate(start.Year(), start.Month()+1, resetDay, loc)
	return start, end
}

func dayKey(t time.Time) string { return t.Format("2006-01-02") }
