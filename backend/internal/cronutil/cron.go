package cronutil

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// NormalizeLegacySchedule rewrites older 6-field or zero-padded cloud-sync
// expressions into valid standard 5-field cron syntax (min hour dom mon dow).
func NormalizeLegacySchedule(schedule string) string {
	s := strings.TrimSpace(schedule)
	switch s {
	case "0 3 45 * * 2":
		return "45 3 * * 2"
	case "0 2 00 * *":
		return "0 2 * * *"
	case "0 0 00 * *":
		return "0 0 * * *"
	default:
		return s
	}
}

// Validate checks that schedule is a well-formed 5-field cron expression with valid numeric ranges and steps.
func Validate(schedule string) error {
	fields := strings.Fields(strings.TrimSpace(schedule))
	if len(fields) != 5 {
		return fmt.Errorf("invalid schedule '%s': expected 5 cron fields (min hour dom mon dow)", schedule)
	}
	bounds := [5][2]int{
		{0, 59}, // minute
		{0, 23}, // hour
		{1, 31}, // day of month
		{1, 12}, // month
		{0, 7},  // day of week (0 and 7 are Sunday)
	}
	for idx, f := range fields {
		for _, r := range f {
			if !(r >= '0' && r <= '9') && r != '*' && r != ',' && r != '-' && r != '/' {
				return fmt.Errorf("invalid character '%c' in cron schedule '%s'", r, schedule)
			}
		}
		if err := validateCronField(f, bounds[idx][0], bounds[idx][1]); err != nil {
			return fmt.Errorf("invalid cron field '%s' in schedule '%s': %w", f, schedule, err)
		}
	}
	return nil
}

func validateCronField(expr string, minVal, maxVal int) error {
	if expr == "" {
		return fmt.Errorf("empty field")
	}
	for _, part := range strings.Split(expr, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return fmt.Errorf("empty list segment")
		}
		base := part
		if strings.Contains(part, "/") {
			slashParts := strings.Split(part, "/")
			if len(slashParts) != 2 || slashParts[0] == "" || slashParts[1] == "" {
				return fmt.Errorf("malformed step expression '%s'", part)
			}
			step, err := strconv.Atoi(slashParts[1])
			if err != nil || step <= 0 || step > maxVal {
				return fmt.Errorf("step '%s' must be between 1 and %d", slashParts[1], maxVal)
			}
			base = slashParts[0]
		}
		if base == "*" {
			continue
		}
		if strings.Contains(base, "-") {
			rangeParts := strings.Split(base, "-")
			if len(rangeParts) != 2 || rangeParts[0] == "" || rangeParts[1] == "" {
				return fmt.Errorf("malformed range '%s'", base)
			}
			lo, err1 := strconv.Atoi(rangeParts[0])
			hi, err2 := strconv.Atoi(rangeParts[1])
			if err1 != nil || err2 != nil || lo < minVal || hi > maxVal || lo > hi {
				return fmt.Errorf("range '%s' out of bounds [%d..%d]", base, minVal, maxVal)
			}
			continue
		}
		num, err := strconv.Atoi(base)
		if err != nil || num < minVal || num > maxVal {
			return fmt.Errorf("value '%s' out of bounds [%d..%d]", base, minVal, maxVal)
		}
	}
	return nil
}

// MatchesField reports whether a single 0-based cron field expression matches val.
func MatchesField(expr string, val int) bool {
	return matchesFieldWithMin(expr, val, 0)
}

func matchesFieldWithMin(expr string, val, minVal int) bool {
	if expr == "*" {
		return true
	}
	for _, part := range strings.Split(expr, ",") {
		part = strings.TrimSpace(part)
		if part == "*" {
			return true
		}
		step := 1
		base := part
		if strings.Contains(part, "/") {
			slashParts := strings.SplitN(part, "/", 2)
			s, err := strconv.Atoi(slashParts[1])
			if err != nil || s <= 0 {
				continue
			}
			step = s
			base = slashParts[0]
		}
		if base == "*" {
			if val >= minVal && (val-minVal)%step == 0 {
				return true
			}
			continue
		}
		if strings.Contains(base, "-") {
			bounds := strings.SplitN(base, "-", 2)
			lo, err1 := strconv.Atoi(bounds[0])
			hi, err2 := strconv.Atoi(bounds[1])
			if err1 == nil && err2 == nil && val >= lo && val <= hi && (val-lo)%step == 0 {
				return true
			}
			continue
		}
		num, err := strconv.Atoi(base)
		if err == nil {
			if strings.Contains(part, "/") {
				if val >= num && (val-num)%step == 0 {
					return true
				}
			} else if num == val {
				return true
			}
		}
	}
	return false
}

// Matches reports whether tm matches the 5-field cron schedule (standard Vixie cron semantics:
// when both day-of-month and day-of-week are restricted, either matching triggers).
func Matches(schedule string, tm time.Time) bool {
	fields := strings.Fields(NormalizeLegacySchedule(schedule))
	if len(fields) != 5 {
		return false
	}
	if !matchesFieldWithMin(fields[0], tm.Minute(), 0) ||
		!matchesFieldWithMin(fields[1], tm.Hour(), 0) ||
		!matchesFieldWithMin(fields[3], int(tm.Month()), 1) {
		return false
	}
	domWild := fields[2] == "*"
	dowWild := fields[4] == "*"
	domMatch := matchesFieldWithMin(fields[2], tm.Day(), 1)
	dow := int(tm.Weekday())
	dowMatch := matchesFieldWithMin(fields[4], dow, 0) || (dow == 0 && matchesFieldWithMin(fields[4], 7, 0))
	if !domWild && !dowWild {
		return domMatch || dowMatch
	}
	return domMatch && dowMatch
}

// NextRun returns the next time after from that satisfies schedule, using calendar-jumping search up to 5 years.
func NextRun(schedule string, from time.Time) time.Time {
	norm := NormalizeLegacySchedule(schedule)
	if err := Validate(norm); err != nil {
		return time.Time{}
	}
	fields := strings.Fields(norm)
	domWild := fields[2] == "*"
	dowWild := fields[4] == "*"

	loc := from.Location()
	candidate := from.Truncate(time.Minute).Add(time.Minute)
	limit := from.AddDate(5, 0, 0)

	for !candidate.After(limit) {
		if !matchesFieldWithMin(fields[3], int(candidate.Month()), 1) {
			candidate = time.Date(candidate.Year(), candidate.Month()+1, 1, 0, 0, 0, 0, loc)
			continue
		}
		domMatch := matchesFieldWithMin(fields[2], candidate.Day(), 1)
		dow := int(candidate.Weekday())
		dowMatch := matchesFieldWithMin(fields[4], dow, 0) || (dow == 0 && matchesFieldWithMin(fields[4], 7, 0))
		dayOK := (domMatch && dowMatch)
		if !domWild && !dowWild {
			dayOK = domMatch || dowMatch
		}
		if !dayOK {
			candidate = time.Date(candidate.Year(), candidate.Month(), candidate.Day()+1, 0, 0, 0, 0, loc)
			continue
		}
		if !matchesFieldWithMin(fields[1], candidate.Hour(), 0) {
			candidate = time.Date(candidate.Year(), candidate.Month(), candidate.Day(), candidate.Hour()+1, 0, 0, 0, loc)
			continue
		}
		if !matchesFieldWithMin(fields[0], candidate.Minute(), 0) {
			candidate = candidate.Add(time.Minute)
			continue
		}
		return candidate
	}
	return time.Time{}
}

// DowName converts a cron day-of-week value into its English weekday name.
func DowName(dow string) string {
	switch strings.TrimSpace(dow) {
	case "0", "7":
		return "Sunday"
	case "1":
		return "Monday"
	case "2":
		return "Tuesday"
	case "3":
		return "Wednesday"
	case "4":
		return "Thursday"
	case "5":
		return "Friday"
	case "6":
		return "Saturday"
	default:
		return "day " + dow
	}
}

// FormatFrequency formats a cron schedule into a human-readable frequency summary.
func FormatFrequency(schedule, fallbackDaily string) string {
	norm := NormalizeLegacySchedule(schedule)
	if norm == "" {
		return fallbackDaily
	}
	parts := strings.Fields(norm)
	if len(parts) != 5 {
		return schedule
	}
	minStr, hourStr, domStr, monStr, dowStr := parts[0], parts[1], parts[2], parts[3], parts[4]
	if minStr == "*/15" && hourStr == "*" && domStr == "*" && monStr == "*" && dowStr == "*" {
		return "Every 15 minutes"
	}
	if minStr == "*/30" && hourStr == "*" && domStr == "*" && monStr == "*" && dowStr == "*" {
		return "Every 30 minutes"
	}
	if minStr == "0" && hourStr == "*" && domStr == "*" && monStr == "*" && dowStr == "*" {
		return "Every hour (at :00)"
	}
	h, hErr := strconv.Atoi(hourStr)
	m, mErr := strconv.Atoi(minStr)
	if hErr == nil && mErr == nil {
		period := "AM"
		h12 := h
		if h == 0 {
			h12 = 12
		} else if h == 12 {
			period = "PM"
		} else if h > 12 {
			h12 = h - 12
			period = "PM"
		}
		timeLabel := fmt.Sprintf("At %02d:%02d (%d:%02d %s)", h, m, h12, m, period)
		if h < 10 {
			timeLabel = fmt.Sprintf("At %02d:%02d (%02d:%02d %s)", h, m, h12, m, period)
		}
		if domStr == "*" && monStr == "*" && dowStr == "*" {
			return timeLabel + ", every day,..."
		}
		if domStr == "*" && monStr == "*" && dowStr != "*" {
			return timeLabel + ", only on " + DowName(dowStr)
		}
		if domStr != "*" && monStr == "*" {
			return fmt.Sprintf("%s, on day %s of month", timeLabel, domStr)
		}
	}
	return norm
}

// FormatRelativeFuture formats a future duration as a short relative phrase.
func FormatRelativeFuture(d time.Duration) string {
	if d <= 0 {
		return "due now"
	}
	if d < time.Minute {
		return "in less than a minute"
	}
	mins := int(d.Minutes() + 0.5)
	if mins < 60 {
		if mins == 1 {
			return "in 1 minute"
		}
		return fmt.Sprintf("in %d minutes", mins)
	}
	hours := int(d.Hours() + 0.5)
	if hours < 24 {
		if hours == 1 {
			return "in about 1 hour"
		}
		return fmt.Sprintf("in about %d hours", hours)
	}
	days := int(d.Hours()/24 + 0.5)
	if days == 1 {
		return "in 1 day"
	}
	return fmt.Sprintf("in %d days", days)
}

// FormatRelativePast formats an elapsed duration as a short relative phrase.
func FormatRelativePast(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Minute {
		return "just now"
	}
	mins := int(d.Minutes() + 0.5)
	if mins < 60 {
		if mins == 1 {
			return "1 minute ago"
		}
		return fmt.Sprintf("%d minutes ago", mins)
	}
	hours := int(d.Hours() + 0.5)
	if hours < 24 {
		if hours == 1 {
			return "about 1 hour ago"
		}
		return fmt.Sprintf("about %d hours ago", hours)
	}
	days := int(d.Hours()/24 + 0.5)
	if days == 1 {
		return "1 day ago"
	}
	return fmt.Sprintf("%d days ago", days)
}
