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
	if c.WithAchievements == 0 || c.ZeroUnlocks == 0 {
		return ""
	}
	return groupedNumber(c.ZeroUnlocks) + " not started"
}

type syncNote struct {
	Text string       `json:"text"`
	Apps syncExamples `json:"apps"`
	More string       `json:"more"`
}

func (c SyncCounts) notes() []syncNote {
	var notes []syncNote
	add := func(n int, reason, noun string, apps syncExamples) {
		if n <= 0 {
			return
		}
		if n != 1 {
			noun += "s"
		}
		note := syncNote{Text: reason + " for " + groupedNumber(n) + " " + noun + "."}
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
	add(c.Unreleased, "Release pending", "game", c.UpcomingApps)
	add(c.Unavailable, "Steam Store listing unavailable", "app", c.MissingApps)
	add(c.PendingStore, "Awaiting a second Steam Store check", "app", c.PendingStoreApps)
	add(c.Warnings-c.PendingStore, "Incomplete achievement data", "game", c.WarningApps)
	add(c.PersonalUnavailable, "Could not retrieve personal progress", "game", c.ProgressErrors)
	add(c.Errors-c.PersonalUnavailable, "Could not verify achievements", "game", c.SupportErrors)
	return notes
}
