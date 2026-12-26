package main

import (
	"fmt"
	"strconv"
	"strings"
)

type SyncBanner struct {
	WithoutHint string     `json:"without_hint"`
	UnlockNote  string     `json:"unlock_note"`
	ErrorNote   string     `json:"error_note"`
	Title       string     `json:"title"`
	Subtitle    string     `json:"subtitle"`
	Percent     string     `json:"percent"`
	Counts      SyncCounts `json:"counts"`
	Previous    bool       `json:"previous"`
	Preparing   bool       `json:"preparing"`
	Tone        string     `json:"tone"`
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
			b.Previous = s.Individual || s.Message != b.Counts.completionMessage()
		} else if s.Individual {
			b.Counts = SyncCounts{}
			b.Subtitle = s.FullSummary
		}
	}
	c := b.Counts
	b.WithoutHint = c.WithoutHint()
	b.UnlockNote, b.ErrorNote = c.UnlockNote(), c.ErrorNote()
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

func gameCount(n int, adjective string) string {
	if n == 1 {
		return "1 " + adjective + "game"
	}
	return groupedNumber(n) + " " + adjective + "games"
}

func (c SyncCounts) WithoutHint() string {
	var parts []string
	if c.Unreleased > 0 {
		parts = append(parts, gameCount(c.Unreleased, "unreleased "))
	}
	if c.Unavailable > 0 {
		parts = append(parts, gameCount(c.Unavailable, "unavailable "))
	}
	if len(parts) == 0 {
		return ""
	}
	return "Includes " + strings.Join(parts, " and ")
}

func (c SyncCounts) UnlockNote() string {
	if c.WithAchievements == 0 {
		return ""
	}
	if c.WithAchievements == 1 {
		if c.ZeroUnlocks == 1 {
			return "No achievements unlocked yet in this game."
		}
		return "This game has unlocked achievements."
	}
	if c.ZeroUnlocks == 1 {
		return fmt.Sprintf("1 of the %s games with achievements has no unlocks yet.", groupedNumber(c.WithAchievements))
	}
	return fmt.Sprintf("%s of the %s games with achievements have no unlocks yet.", groupedNumber(c.ZeroUnlocks), groupedNumber(c.WithAchievements))
}

func (c SyncCounts) ErrorNote() string {
	if c.Errors == 0 {
		return ""
	}
	games := func(n int) string {
		if n == 1 {
			return "1 game"
		}
		return groupedNumber(n) + " games"
	}
	var parts []string
	if n := c.PersonalUnavailable; n > 0 {
		parts = append(parts, "Steam did not return progress for "+games(n)+".")
	}
	if n := c.Errors - c.PersonalUnavailable; n > 0 {
		parts = append(parts, "Could not verify achievements for "+games(n)+".")
	}
	return strings.Join(parts, " ") + " Check Steam access in Settings."
}
