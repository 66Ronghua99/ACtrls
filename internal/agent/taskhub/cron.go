package taskhub

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

type CronSchedule struct {
	minutes  [60]bool
	hours    [24]bool
	dom      [32]bool // 1..31
	months   [13]bool // 1..12
	dow      [7]bool  // 0..6 (0=Sunday)
	domStar  bool
	dowStar  bool
}

// ParseCron parses a standard 5-field cron expression ("min hour dom month dow")
// or common aliases (@hourly, @daily, @weekdays, @weekly).
func ParseCron(expr string) (*CronSchedule, error) {
	expr = strings.TrimSpace(expr)
	switch strings.ToLower(expr) {
	case "@hourly":
		expr = "0 * * * *"
	case "@daily":
		expr = "0 0 * * *"
	case "@weekdays":
		expr = "0 9 * * 1-5"
	case "@weekly":
		expr = "0 0 * * 0"
	}
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return nil, fmt.Errorf("expected 5 cron fields, got %d (%q)", len(fields), expr)
	}
	cs := &CronSchedule{
		domStar: fields[2] == "*",
		dowStar: fields[4] == "*",
	}
	if err := parseCronField(fields[0], 0, 59, cs.minutes[:]); err != nil {
		return nil, fmt.Errorf("minute: %w", err)
	}
	if err := parseCronField(fields[1], 0, 23, cs.hours[:]); err != nil {
		return nil, fmt.Errorf("hour: %w", err)
	}
	if err := parseCronField(fields[2], 1, 31, cs.dom[:]); err != nil {
		return nil, fmt.Errorf("day-of-month: %w", err)
	}
	if err := parseCronField(fields[3], 1, 12, cs.months[:]); err != nil {
		return nil, fmt.Errorf("month: %w", err)
	}
	if err := parseCronDOWField(fields[4], cs.dow[:]); err != nil {
		return nil, fmt.Errorf("day-of-week: %w", err)
	}
	return cs, nil
}

func parseCronDOWField(raw string, bits []bool) error {
	// Support 7 as Sunday alias by normalizing into 0..6.
	tmp := make([]bool, 8)
	if err := parseCronField(raw, 0, 7, tmp); err != nil {
		return err
	}
	for i := 0; i <= 6; i++ {
		bits[i] = tmp[i]
	}
	if tmp[7] {
		bits[0] = true
	}
	return nil
}

func parseCronField(raw string, minVal, maxVal int, bits []bool) error {
	parts := strings.Split(raw, ",")
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return fmt.Errorf("empty token in %q", raw)
		}
		step := 1
		rangePart := part
		if strings.Contains(part, "/") {
			sp := strings.Split(part, "/")
			if len(sp) != 2 {
				return fmt.Errorf("invalid step syntax %q", part)
			}
			rangePart = sp[0]
			s, err := strconv.Atoi(sp[1])
			if err != nil || s <= 0 {
				return fmt.Errorf("invalid step %q", sp[1])
			}
			step = s
		}
		start, end := minVal, maxVal
		if rangePart == "*" {
			// full range
		} else if strings.Contains(rangePart, "-") {
			rp := strings.Split(rangePart, "-")
			if len(rp) != 2 {
				return fmt.Errorf("invalid range %q", rangePart)
			}
			a, err1 := strconv.Atoi(rp[0])
			b, err2 := strconv.Atoi(rp[1])
			if err1 != nil || err2 != nil || a < minVal || b > maxVal || a > b {
				return fmt.Errorf("range %q out of bounds [%d,%d]", rangePart, minVal, maxVal)
			}
			start, end = a, b
		} else {
			v, err := strconv.Atoi(rangePart)
			if err != nil || v < minVal || v > maxVal {
				return fmt.Errorf("value %q out of bounds [%d,%d]", rangePart, minVal, maxVal)
			}
			start = v
			if strings.Contains(part, "/") {
				end = maxVal
			} else {
				end = v
			}
		}
		for v := start; v <= end; v += step {
			bits[v] = true
		}
	}
	return nil
}

func (c *CronSchedule) Matches(t time.Time) bool {
	if !c.minutes[t.Minute()] || !c.hours[t.Hour()] || !c.months[int(t.Month())] {
		return false
	}
	domMatch := c.dom[t.Day()]
	dowMatch := c.dow[int(t.Weekday())]
	if c.domStar && c.dowStar {
		return true
	}
	if c.domStar {
		return dowMatch
	}
	if c.dowStar {
		return domMatch
	}
	return domMatch || dowMatch
}

// IsDue returns true if the current minute matches the schedule and has not yet fired
// since the start of that minute (based on lastFiredUnix).
func (c *CronSchedule) IsDue(lastFiredUnix int64, now time.Time, tz string) (bool, time.Time, error) {
	loc := now.Location()
	if strings.TrimSpace(tz) != "" {
		loaded, err := time.LoadLocation(strings.TrimSpace(tz))
		if err != nil {
			return false, time.Time{}, fmt.Errorf("load timezone %q: %w", tz, err)
		}
		loc = loaded
	}
	localNow := now.In(loc).Truncate(time.Minute)
	if !c.Matches(localNow) {
		return false, localNow, nil
	}
	if lastFiredUnix >= localNow.Unix() {
		return false, localNow, nil
	}
	return true, localNow, nil
}
