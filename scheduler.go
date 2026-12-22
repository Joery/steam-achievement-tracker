package main

import (
	"time"
)

const syncRetryDelay = 15 * time.Minute

func (a *App) schedule() {
	a.mu.Lock()
	ids := []string{}
	for id, g := range a.db.Games {
		if g.Tracked && validAppID(id) {
			ids = append(ids, id)
		}
	}
	var startupProfile *Config
	if a.config != nil {
		due, enabled := a.nextScheduledLocked(time.Now())
		if !enabled || due.After(time.Now()) {
			c := *a.config
			startupProfile = &c
		}
	}
	a.mu.Unlock()
	if startupProfile != nil {
		go a.refreshProfile(*startupProfile)
	}
	for _, id := range ids {
		a.queueIcon(id, false)
	}
	for {
		if a.ctx.Err() != nil {
			return
		}
		a.mu.Lock()
		now := time.Now()
		due, enabled := a.nextScheduledLocked(now)
		if enabled && !a.syncState.Running && !due.After(now) {
			a.startSyncLocked("")
		}
		running := a.syncState.Running
		a.mu.Unlock()
		var timer *time.Timer
		var timerC <-chan time.Time
		if enabled && !running {
			timer = time.NewTimer(max(time.Until(due), time.Millisecond))
			timerC = timer.C
		}
		select {
		case <-a.ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-a.scheduleWake:
		case <-timerC:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func (a *App) wakeScheduler() {
	select {
	case a.scheduleWake <- struct{}{}:
	default:
	}
}

func (a *App) nextScheduledLocked(now time.Time) (time.Time, bool) {
	if a.config == nil || a.config.APIKey == "" || a.config.intervalHours() == 0 {
		return time.Time{}, false
	}
	due := now
	if last, err := time.Parse(time.RFC3339, a.db.LastSync); err == nil {
		due = last.Add(time.Duration(a.config.intervalHours()) * time.Hour)
	}
	if a.syncRetryAt.After(due) {
		due = a.syncRetryAt
	}
	return due, true
}

func (a *App) nextSyncDisplayLocked(tz *time.Location, now time.Time) string {
	if a.config != nil && a.config.APIKey == "" {
		return "API key required"
	}
	due, enabled := a.nextScheduledLocked(now)
	if !enabled {
		return "Disabled"
	}
	if a.syncState.Running && !a.syncState.Individual {
		return "After current sync"
	}
	if !due.After(now) {
		if a.syncState.Running {
			return "After current sync"
		}
		return "Due now"
	}
	return displayTime(timestamp(due), tz)
}
