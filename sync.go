package main

import (
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"
)

type SyncState struct {
	SyncCounts
	LastCounts      *SyncCounts `json:"last_counts,omitempty"`
	LastLabel       string      `json:"last_label"`
	NextLabel       string      `json:"next_label"`
	Update          UpdateInfo  `json:"update"`
	Running         bool        `json:"running"`
	Message         string      `json:"message"`
	LastSync        string      `json:"last_sync"`
	FullSummary     string      `json:"full_summary"`
	Initial         bool        `json:"initial"`
	Individual      bool        `json:"individual"`
	Warning         bool        `json:"warning"`
	SupportUnknown  int         `json:"support_unknown"`
	ArtworkRevision uint64      `json:"artwork_revision"`
	ArtworkPending  int         `json:"artwork_pending"`
	NextSync        string      `json:"next_sync"`
}

func (s SyncState) ProgressText() string {
	if !s.Running {
		return ""
	}
	if s.Total <= 0 {
		return "Preparing…"
	}
	return fmt.Sprintf("%d / %d (%d%%)", s.Done, s.Total, 100*s.Done/s.Total)
}

func (a *App) restoreSyncSummary() {
	message := a.db.LastSummary
	a.syncState.Message = message
	a.syncState.Warning = strings.Contains(message, "errors") || strings.Contains(message, "warnings") ||
		strings.Contains(message, "failed") || strings.Contains(message, "paused") || strings.Contains(message, "interrupted")
}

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
	a.background(func() { a.runSync(c, id) })
	return true
}

func (a *App) runSync(c Config, only string) {
	finish := func(msg string, complete bool, warning bool) {
		a.mu.Lock()
		if a.ctx.Err() != nil {
			msg, complete, warning = "Sync interrupted", false, true
		}
		a.syncState.Running = false
		a.syncState.Message = msg
		a.syncState.Warning = warning
		previous := a.db
		if only == "" {
			a.db.LastSummary = msg
			if complete {
				a.completeLibrarySyncLocked(timestamp(time.Now()))
				a.syncRetryAt = time.Time{}
			} else {
				a.syncRetryAt = time.Now().Add(syncRetryDelay)
			}
		}
		if e := a.saveLocked(); e != nil {
			if only == "" {
				a.db.LastSync = previous.LastSync
				a.db.LastSummary = previous.LastSummary
				a.db.LastCounts = previous.LastCounts
				a.syncRetryAt = time.Now().Add(syncRetryDelay)
			}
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
			a.background(func() { a.runSync(c, next) })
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
	if only == "" {
		a.syncState.Message = "Checking achievement progress"
	}
	a.mu.Unlock()
	progress, progressErr := a.steam.achievementProgress(a.ctx, c, ids)
	if progressErr != nil {
		log.Print("Optional achievement-progress batch unavailable: ", progressErr)
	}
	a.mu.Lock()
	if only == "" {
		a.syncState.Message = "Reading achievement data"
	}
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
		if a.ctx.Err() != nil {
			finish("Sync interrupted", false, true)
			return
		}
		a.mu.Lock()
		cur := a.db.Games[id]
		if e != nil {
			cur.Error = e.Error()
			cur.Availability, cur.StoreMissing = "", false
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
			if g.HasTotal() && g.GameTotal > 0 {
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
				successfulPersonal = true
				denied = 0
			} else if !g.Known && g.Availability == "" {
				a.syncState.SupportUnknown++
			}
		}
		g.normalize()
		a.db.Games[id] = g
		a.syncState.record(id, g, e != nil)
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
			finish(fmt.Sprintf("Sync paused: Personal achievements denied for %d games, %d of %d processed.", denied, a.syncSnapshot().Done, len(ids)), false, true)
			return
		}
	}
	st := a.syncSnapshot()
	if only != "" {
		a.mu.Lock()
		g := a.db.Games[only]
		a.mu.Unlock()
		if g.Availability != "" {
			finish(g.Name+": "+g.Availability, true, false)
		} else if st.Errors > 0 {
			finish(g.Name+": Achievement sync unavailable", true, true)
		} else if st.Warnings > 0 {
			finish(g.Name+": Partial achievement data", true, true)
		} else {
			finish(fmt.Sprintf("%s: %d / %d achievements", g.Name, g.MyTotal, g.GameTotal), true, false)
		}
		return
	}
	finish(st.completionMessage(), true, st.Errors > 0 || st.Warnings > 0)
}

func (a *App) syncSnapshot() SyncState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.syncSnapshotLocked()
}

func (a *App) syncSnapshotLocked() SyncState {
	state := a.syncState
	state.LastSync = a.db.LastSync
	state.LastCounts = a.db.LastCounts
	state.FullSummary = a.db.LastSummary
	state.ArtworkRevision = a.artworkRevision
	state.ArtworkPending = len(a.iconPending)
	state.Update = a.update
	return state
}
