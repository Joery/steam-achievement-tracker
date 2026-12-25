package main

import (
	"fmt"
	"strconv"
)

type SyncBanner struct {
	Title     string     `json:"title"`
	Subtitle  string     `json:"subtitle"`
	Percent   string     `json:"percent"`
	Counts    SyncCounts `json:"counts"`
	Previous  bool       `json:"previous"`
	Preparing bool       `json:"preparing"`
	Tone      string     `json:"tone"`
}

func groupedNumber(n int) string {
	value := strconv.Itoa(n)
	for i := len(value) - 3; i > 0; i -= 3 {
		value = value[:i] + "," + value[i:]
	}
	return value
}

func (s SyncState) Banner() SyncBanner {
	b := SyncBanner{Title: s.Message, Counts: s.SyncCounts}
	if b.Title == "" {
		b.Title = "Ready to sync"
	}
	if s.Running && !s.Individual {
		b.Title = "Syncing library"
		if s.Total <= 0 {
			b.Preparing = true
			b.Subtitle = s.Message
			if b.Subtitle == "" {
				b.Subtitle = "Preparing…"
			}
		}
	} else if s.Individual || s.Total == 0 {
		if s.LastCounts != nil {
			b.Counts = *s.LastCounts
			b.Previous = s.Individual || s.Message != "Sync completed" && s.Message != "Sync completed with warnings" && s.Message != "Sync completed with errors"
		} else if s.Individual {
			b.Counts = SyncCounts{}
			b.Subtitle = s.FullSummary
		}
	}
	c := b.Counts
	if c.Total > 0 {
		noun := "games"
		if c.Total == 1 {
			noun = "game"
		}
		b.Subtitle = fmt.Sprintf("%s of %s %s", groupedNumber(c.Done), groupedNumber(c.Total), noun)
		if b.Previous {
			b.Subtitle = "Last full sync · " + b.Subtitle
		} else {
			b.Percent = fmt.Sprintf("%d%%", 100*c.Done/c.Total)
		}
	}
	if !s.Running {
		switch {
		case s.Errors > 0 || !b.Previous && c.Errors > 0:
			b.Tone = "error"
		case s.Warning || !b.Previous && c.Warnings > 0:
			b.Tone = "warning"
		case c.Total > 0 && c.Done == c.Total:
			b.Tone = "success"
		}
	}
	return b
}
