package main

import (
	"sort"
	"strings"
)

type syncExample struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type syncExamples []syncExample

func (items syncExamples) include(id, name string) syncExamples {
	if !validAppID(id) {
		return items
	}
	i := sort.Search(len(items), func(i int) bool {
		other := items[i].ID
		return len(other) > len(id) || len(other) == len(id) && other >= id
	})
	if i >= 7 || i < len(items) && items[i].ID == id {
		return items
	}
	if strings.TrimSpace(name) == "" {
		name = "App " + id
	}
	next := make(syncExamples, min(7, len(items)+1))
	copy(next, items[:i])
	next[i] = syncExample{ID: id, Name: name}
	copy(next[i+1:], items[i:])
	return next
}

type SyncCounts struct {
	UpcomingApps        syncExamples `json:"upcoming_apps,omitempty"`
	MissingApps         syncExamples `json:"missing_apps,omitempty"`
	ProgressErrors      syncExamples `json:"progress_errors,omitempty"`
	SupportErrors       syncExamples `json:"support_errors,omitempty"`
	PendingStoreApps    syncExamples `json:"pending_store_apps,omitempty"`
	PendingStore        int          `json:"pending_store,omitempty"`
	WarningApps         syncExamples `json:"warning_apps,omitempty"`
	Unreleased          int          `json:"unreleased,omitempty"`
	Unavailable         int          `json:"unavailable,omitempty"`
	PersonalUnavailable int          `json:"personal_unavailable"`
	Done                int          `json:"done"`
	Total               int          `json:"total"`
	WithAchievements    int          `json:"with_achievements"`
	NoAchievements      int          `json:"no_achievements"`
	Warnings            int          `json:"warnings"`
	Errors              int          `json:"errors"`
	ZeroUnlocks         int          `json:"zero_unlocks"`
}

func (c SyncCounts) Successful() int {
	return c.WithAchievements + c.NoAchievements
}

func (c *SyncCounts) record(id string, g Game, failed bool) {
	c.Done++
	switch {
	case failed:
		c.Errors++
		if g.HasTotal() && g.GameTotal > 0 {
			c.PersonalUnavailable++
			c.ProgressErrors = c.ProgressErrors.include(id, g.Name)
		} else {
			c.SupportErrors = c.SupportErrors.include(id, g.Name)
		}
	case g.Availability == unreleased:
		c.Unreleased++
		c.UpcomingApps = c.UpcomingApps.include(id, g.Name)
		c.NoAchievements++
	case g.Availability == appUnavailable:
		c.Unavailable++
		c.MissingApps = c.MissingApps.include(id, g.Name)
		c.NoAchievements++
	case !g.Known || g.Warning != "":
		c.Warnings++
		if g.StoreMissing && !g.Known {
			c.PendingStore++
			c.PendingStoreApps = c.PendingStoreApps.include(id, g.Name)
		} else {
			c.WarningApps = c.WarningApps.include(id, g.Name)
		}
	case g.GameTotal == 0:
		c.NoAchievements++
	default:
		c.WithAchievements++
		if g.MyTotal == 0 {
			c.ZeroUnlocks++
		}
	}
}

func (a *App) completeLibrarySyncLocked(when string) {
	counts := a.syncState.SyncCounts
	a.db.LastCounts = &counts
	a.db.LastSync = when
}

func (c SyncCounts) completionMessage() string {
	if c.Errors > 0 {
		return "Sync completed with errors"
	}
	if c.Warnings > 0 {
		return "Sync completed with warnings"
	}
	return "Sync completed"
}
