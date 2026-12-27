package main

import (
	"fmt"
	"strconv"
	"strings"
)

type SyncBanner struct {
	WithoutHint string     `json:"without_hint"`
	UnlockNote  string     `json:"unlock_note"`
	Notes       []syncNote `json:"notes"`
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
	b.UnlockNote, b.Notes = c.UnlockNote(), c.notes()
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

type syncNote struct {
	Text string       `json:"text"`
	Apps syncExamples `json:"apps"`
	More string       `json:"more"`
}

func (c SyncCounts) notes() []syncNote {
	var notes []syncNote
	add := func(n int, text string, apps syncExamples) {
		if n <= 0 {
			return
		}
		note := syncNote{Text: text}
		for _, app := range apps {
			note.Apps = note.Apps.include(app.ID, app.Name)
		}
		if left := n - len(note.Apps); len(note.Apps) > 0 && left > 0 {
			note.More = "and " + groupedNumber(left) + " others"
			if left == 1 {
				note.More = "and 1 other"
			}
		}
		notes = append(notes, note)
	}
	upcoming := gameCount(c.Unreleased, "") + " have not been released yet."
	missing := "1 application is unavailable on Steam."
	if c.Unreleased == 1 {
		upcoming = "1 game has not been released yet."
	}
	if c.Unavailable > 1 {
		missing = groupedNumber(c.Unavailable) + " applications are unavailable on Steam."
	}
	add(c.Unreleased, upcoming, c.UpcomingApps)
	add(c.Unavailable, missing, c.MissingApps)
	add(c.Warnings, "Incomplete data or unknown achievement support.", c.WarningApps)
	add(c.PersonalUnavailable, "Steam did not return progress for "+gameCount(c.PersonalUnavailable, "")+".", c.ProgressErrors)
	unknown := c.Errors - c.PersonalUnavailable
	add(unknown, "Could not verify achievements for "+gameCount(unknown, "")+".", c.SupportErrors)
	return notes
}
