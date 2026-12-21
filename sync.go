package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const syncRetryDelay = 15 * time.Minute

func (a *App) startSync(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.startSyncLocked(id)
}

func (a *App) startSyncLocked(id string) bool {
	if a.config == nil || a.config.APIKey == "" || a.ctx.Err() != nil {
		return false
	}
	if a.syncState.Running {
		if id != "" {
			a.pending[id] = true
			return true
		}
		return false
	}
	c := *a.config
	msg := "Preparing Steam sync"
	if id == "" && a.db.LastSync == "" {
		msg = "Initial Steam sync: Discovering library"
	} else if id != "" {
		msg = "Syncing " + a.db.Games[id].Name
	}
	a.syncState = SyncState{Running: true, Message: msg, Initial: id == "" && a.db.LastSync == "", Individual: id != ""}
	go a.runSync(c, id)
	return true
}

func (a *App) runSync(c Config, only string) {
	finish := func(msg string, complete bool, warning bool) {
		a.mu.Lock()
		a.syncState.Running = false
		a.syncState.Message = msg
		a.syncState.Warning = warning
		if only == "" {
			a.db.LastSummary = msg
			if complete {
				a.db.LastSync = timestamp(time.Now())
				a.syncRetryAt = time.Time{}
			} else {
				a.syncRetryAt = time.Now().Add(syncRetryDelay)
			}
		}
		if e := a.saveLocked(); e != nil {
			a.syncState.Message = "Could not persist sync, check data volume"
			a.syncState.Warning = true
			log.Print("Save failed: ", e)
		}
		next := ""
		if a.ctx.Err() == nil {
			for id := range a.pending {
				next = id
				delete(a.pending, id)
				break
			}
		}
		if next != "" {
			c := *a.config
			a.syncState = SyncState{Running: true, Message: "Syncing queued game " + a.db.Games[next].Name, Individual: true}
			go a.runSync(c, next)
		}
		a.mu.Unlock()
		a.wakeScheduler()
	}
	if only == "" {
		a.refreshProfile(c)
		owned, e := a.steam.owned(a.ctx, c)
		if e != nil {
			finish("Library sync failed: "+e.Error(), false, true)
			return
		}
		a.mu.Lock()
		for _, o := range owned {
			id := strconv.FormatUint(uint64(o.AppID), 10)
			if !validAppID(id) {
				continue
			}
			g := a.db.Games[id]
			if o.Name != "" && !g.NameOverride && !placeholderName(o.Name, id) {
				g.Name = o.Name
			}
			if g.Discovery == "" {
				g.Discovery = "library"
			}
			if g.Name == "" {
				g.Name = "App " + id
			}
			if validHex(o.Icon, 40) {
				if g.IconHash != o.Icon {
					g.IconAttempt, g.IconError = "", ""
				}
				g.IconHash = o.Icon
			}
			g.HasStats = o.HasStats
			g.Playtime = o.Playtime
			a.db.Games[id] = g
		}
		a.syncState.Message = "Checking previously played applications"
		a.mu.Unlock()
		mergeHistory := func(history []OwnedGame, source string) {
			a.mu.Lock()
			defer a.mu.Unlock()
			for _, o := range history {
				id := strconv.FormatUint(uint64(o.AppID), 10)
				if !validAppID(id) {
					continue
				}
				g, exists := a.db.Games[id]
				if !exists {
					g.Name = "App " + id
					g.Discovery = source
				}
				if placeholderName(g.Name, id) && o.Name != "" && !g.NameOverride {
					g.Name = o.Name
				}
				if g.IconHash == "" && validHex(o.Icon, 40) {
					g.IconHash = o.Icon
				}
				g.Playtime = max(g.Playtime, o.Playtime)
				a.db.Games[id] = g
			}
		}
		if history, err := a.steam.lastPlayed(a.ctx, c); err == nil {
			mergeHistory(history, "play history")
		} else {
			log.Print("Optional play-history discovery unavailable: ", err)
		}
		if recent, err := a.steam.recentlyPlayed(a.ctx, c); err == nil {
			mergeHistory(recent, "recent play history")
		} else {
			log.Print("Optional recent-play discovery unavailable: ", err)
		}
	}
	a.mu.Lock()
	ids := []string{}
	if only != "" {
		g := a.db.Games[only]
		if g.Name == "" {
			g.Name = "App " + only
		}
		a.db.Games[only] = g
		ids = append(ids, only)
	} else {
		for id := range a.db.Games {
			if validAppID(id) {
				ids = append(ids, id)
			}
		}
	}
	sort.Slice(ids, func(i, j int) bool {
		x, y := a.db.Games[ids[i]], a.db.Games[ids[j]]
		if x.Tracked != y.Tracked {
			return x.Tracked
		}
		if x.HasStats != y.HasStats {
			return x.HasStats
		}
		if x.Playtime != y.Playtime {
			return x.Playtime > y.Playtime
		}
		return ids[i] < ids[j]
	})
	a.syncState.Total = len(ids)
	a.syncState.Message = "Checking achievement progress"
	a.mu.Unlock()
	progress, progressErr := a.steam.achievementProgress(a.ctx, c, ids)
	if progressErr != nil {
		log.Print("Optional achievement-progress batch unavailable: ", progressErr)
	}
	a.mu.Lock()
	a.syncState.Message = "Reading achievement data"
	if a.syncState.Initial {
		a.syncState.Message = "Initial Steam sync: Reading achievements"
	}
	a.mu.Unlock()
	denied := 0
	successfulPersonal := false
	for _, id := range ids {
		if a.ctx.Err() != nil {
			finish("Sync interrupted", false, true)
			return
		}
		a.mu.Lock()
		old := a.db.Games[id]
		a.mu.Unlock()
		var hint *AchievementProgress
		if p, ok := progress[id]; ok {
			hint = &p
		}
		g, e := a.steam.achievementStats(a.ctx, c, id, old, hint)
		if placeholderName(g.Name, id) && !g.NameOverride && (g.Tracked || g.GameTotal > 0) {
			if name, err := a.steam.gameName(a.ctx, c, id); err == nil {
				g.Name = name
			}
		}
		a.mu.Lock()
		cur := a.db.Games[id]
		if e != nil {
			cur.Error = e.Error()
			cur.LastChecked = timestamp(time.Now())
			if !cur.Known && g.HasTotal() && (!cur.HasTotal() || g.GameTotal > cur.GameTotal) {
				cur.GameTotal = g.GameTotal
				cur.TotalKnown = true
			}
			if !cur.NameOverride && !old.NameOverride && placeholderName(cur.Name, id) {
				if g.Name != "" {
					cur.Name = g.Name
				}
			}
			g = cur
			a.syncState.Errors++
			if g.HasTotal() && g.GameTotal > 0 {
				a.syncState.PersonalUnavailable++
				if forbidden(e) {
					denied++
				} else {
					denied = 0
				}
			} else {
				a.syncState.SupportUnknown++
			}
		} else {
			g.Tracked = g.Tracked || cur.Tracked
			if cur.NameOverride || (old.NameOverride && !cur.NameOverride) || (placeholderName(g.Name, id) && !placeholderName(cur.Name, id)) {
				g.Name = cur.Name
			}
			g.NameOverride = cur.NameOverride
			g.Discovery = cur.Discovery
			g.Hidden = cur.Hidden
			g.EverCompleted = g.EverCompleted || cur.EverCompleted
			if g.LastCompleted == "" {
				g.LastCompleted = cur.LastCompleted
			}
			if len(g.Sets) == 0 && len(cur.Sets) > 0 {
				g.Sets = cur.Sets
				g.SetsStale = true
			}
			g.IconHash = cur.IconHash
			g.IconAttempt = cur.IconAttempt
			g.IconError = cur.IconError
			g.FirstAchievement = earlierDate(g.FirstAchievement, cur.FirstAchievement)
			if g.GameTotal > 0 && g.Known {
				a.syncState.WithAchievements++
				if g.MyTotal == 0 {
					a.syncState.ZeroUnlocks++
				}
				successfulPersonal = true
				denied = 0
			} else if g.Known && g.GameTotal == 0 {
				a.syncState.NoAchievements++
			} else {
				a.syncState.SupportUnknown++
			}
		}
		g.normalize()
		a.db.Games[id] = g
		a.syncState.Done++
		if a.syncState.Done%20 == 0 {
			if e := a.saveLocked(); e != nil {
				log.Print("Checkpoint failed: ", e)
			}
		}
		a.mu.Unlock()
		if g.Tracked {
			a.queueIcon(id, false)
		}
		if only == "" && !successfulPersonal && denied >= 3 {
			finish(fmt.Sprintf("Sync paused: Personal achievements denied for %d games, %d of %d processed. Test Steam access in Settings.", denied, a.syncSnapshot().Done, len(ids)), false, true)
			return
		}
	}
	st := a.syncSnapshot()
	if only != "" {
		a.mu.Lock()
		g := a.db.Games[only]
		a.mu.Unlock()
		if st.Errors > 0 {
			finish(g.Name+": Achievement sync unavailable", true, true)
		} else {
			finish(fmt.Sprintf("%s: %d / %d achievements", g.Name, g.MyTotal, g.GameTotal), true, false)
		}
		return
	}
	prefix := "Sync finished"
	unknown := st.PersonalUnavailable + st.SupportUnknown
	warning := st.Errors > 0 || unknown > 0
	if warning {
		prefix += " with warnings"
	}
	finish(fmt.Sprintf("%s: %d games · %d with achievements · %d without achievements · %d unknown", prefix, st.Done, st.WithAchievements, st.NoAchievements, unknown), true, warning)
}

func (a *App) syncSnapshot() SyncState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.syncSnapshotLocked()
}

func (a *App) syncSnapshotLocked() SyncState {
	state := a.syncState
	state.LastSync = a.db.LastSync
	state.FullSummary = a.db.LastSummary
	state.ArtworkRevision = a.artworkRevision
	state.ArtworkPending = len(a.iconPending)
	state.Update = a.update
	return state
}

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

func (a *App) queueIcon(id string, refresh bool) {
	if a.ctx.Err() != nil || !validAppID(id) {
		return
	}
	a.mu.Lock()
	g, exists := a.db.Games[id]
	if !exists || !g.Tracked || a.iconPending[id] {
		a.mu.Unlock()
		return
	}
	path := filepath.Join(a.dir, "icons", id+".jpg")
	if validCachedIcon(path) {
		if !refresh && g.IconError == "" && (g.IconAttempt != "" || g.IconHash == "") {
			a.mu.Unlock()
			return
		}
	} else if _, err := os.Stat(path); err == nil {
		_ = os.Remove(path)
		refresh = true
	}
	if t, e := time.Parse(time.RFC3339, g.IconAttempt); !refresh && e == nil && time.Since(t) < 24*time.Hour {
		a.mu.Unlock()
		return
	}
	a.iconPending[id] = true
	a.mu.Unlock()
	go func() {
		select {
		case a.iconSlots <- struct{}{}:
		case <-a.ctx.Done():
			a.mu.Lock()
			delete(a.iconPending, id)
			a.mu.Unlock()
			return
		}
		defer func() { <-a.iconSlots }()
		ctx, cancel := context.WithTimeout(a.ctx, 50*time.Second)
		defer cancel()
		hash, err := a.steam.fetchIcon(ctx, a.dir, id, g.IconHash, refresh)
		a.mu.Lock()
		cur := a.db.Games[id]
		changed := cur.IconHash != g.IconHash
		if !changed {
			cur.IconAttempt = timestamp(time.Now())
			if err != nil {
				cur.IconError = err.Error()
			} else {
				if cur.IconHash == "" {
					cur.IconHash = hash
				}
				cur.IconError = ""
			}
		}
		a.artworkRevision++
		a.db.Games[id] = cur
		delete(a.iconPending, id)
		if e := a.saveLocked(); e != nil {
			log.Print("Icon checkpoint failed: ", e)
		}
		a.mu.Unlock()
		if changed {
			a.queueIcon(id, false)
		}
	}()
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

var oldAchievementSummary = regexp.MustCompile(`(\d+ with achievements) \(\d+ completed, \d+ not started\)`)
var oldUnknownSummary = regexp.MustCompile(`(\d+) personal data unavailable · (\d+) support unknown`)

func shortSyncMessage(msg string) string {
	msg = strings.ReplaceAll(msg, "Synchronization", "Sync")
	msg = strings.ReplaceAll(msg, "synchronization", "sync")
	msg = oldAchievementSummary.ReplaceAllString(msg, "$1")
	return oldUnknownSummary.ReplaceAllStringFunc(msg, func(value string) string {
		fields := oldUnknownSummary.FindStringSubmatch(value)
		a, _ := strconv.Atoi(fields[1])
		b, _ := strconv.Atoi(fields[2])
		return fmt.Sprintf("%d unknown", a+b)
	})
}
