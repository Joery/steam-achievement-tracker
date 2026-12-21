package main

import (
	"time"
)

func timestamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func formatDate(value string, tz *time.Location) string {
	if value == "" {
		return "-"
	}
	if t, e := time.Parse(time.RFC3339, value); e == nil {
		return t.In(tz).Format("2006-01-02")
	}
	if _, e := time.Parse("2006-01-02", value); e == nil {
		return value
	}
	return "-"
}

func yearOf(value string, tz *time.Location) int {
	if t, e := time.Parse("2006-01-02", value); e == nil {
		return t.Year()
	}
	if t, e := time.Parse(time.RFC3339, value); e == nil {
		return t.In(tz).Year()
	}
	return 0
}

func displayDate(value string, tz *time.Location) string {
	if t, e := time.Parse("2006-01-02", formatDate(value, tz)); e == nil {
		return t.Format("02/01/2006")
	}
	return "—"
}

func displayTime(value string, tz *time.Location) string {
	if t, e := time.Parse(time.RFC3339, value); e == nil {
		return t.In(tz).Format("02/01/2006 15:04:05")
	}
	return ""
}

func earlierDate(a, b string) string {
	parse := func(v string) time.Time {
		if t, e := time.Parse(time.RFC3339, v); e == nil {
			return t
		}
		if t, e := time.Parse("2006-01-02", v); e == nil {
			return t
		}
		return time.Time{}
	}
	x, y := parse(a), parse(b)
	if y.IsZero() {
		return a
	}
	if x.IsZero() || y.Before(x) {
		return b
	}
	return a
}
