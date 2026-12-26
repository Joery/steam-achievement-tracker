package main

type SyncCounts struct {
	Unreleased          int `json:"unreleased,omitempty"`
	Unavailable         int `json:"unavailable,omitempty"`
	PersonalUnavailable int `json:"personal_unavailable"`
	Done                int `json:"done"`
	Total               int `json:"total"`
	WithAchievements    int `json:"with_achievements"`
	NoAchievements      int `json:"no_achievements"`
	Warnings            int `json:"warnings"`
	Errors              int `json:"errors"`
	ZeroUnlocks         int `json:"zero_unlocks"`
}

func (c SyncCounts) Successful() int {
	return c.WithAchievements + c.NoAchievements
}

func (c *SyncCounts) record(g Game, failed bool) {
	c.Done++
	switch {
	case failed:
		c.Errors++
	case g.Availability == unreleased:
		c.Unreleased++
		c.NoAchievements++
	case g.Availability == appUnavailable:
		c.Unavailable++
		c.NoAchievements++
	case !g.Known || g.Warning != "":
		c.Warnings++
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
