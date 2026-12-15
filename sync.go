package main

import (
	"fmt"
	"log"
	"sort"
	"strconv"
	"sync"
	"time"
)

func (a *App) startSync(id string) bool {
	a.mu.Lock()
	if a.config == nil || a.syncState.Running {
		a.mu.Unlock()
		return false
	}
	c := *a.config
	a.syncState = SyncState{Running: true, Message: "Preparing Steam sync", LastSync: a.db.LastSync}
	a.mu.Unlock()
	go a.runSync(c, id)
	return true
}

func (a *App) runSync(c Config, only string) {
	finish := func(msg string, complete bool) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.syncState.Running = false
		a.syncState.Message = msg
		if complete && only == "" {
			a.db.LastSync = timestamp(time.Now())
			a.syncState.LastSync = a.db.LastSync
		}
		if e := a.saveLocked(); e != nil {
			a.syncState.Message = "Could not persist sync, check data volume"
			log.Print("save failed: ", e)
		}
	}
	if only == "" {
		owned, e := a.steam.owned(a.ctx, c)
		if e != nil {
			finish("Library sync failed: "+e.Error(), false)
			return
		}
		a.mu.Lock()
		for _, o := range owned {
			id := strconv.FormatUint(uint64(o.AppID), 10)
			if !validAppID(id) {
				continue
			}
			g := a.db.Games[id]
			if o.Name != "" {
				g.Name = o.Name
			}
			if g.Name == "" {
				g.Name = "App " + id
			}
			if validHex(o.Icon, 40) {
				g.IconHash = o.Icon
			}
			g.HasStats = o.HasStats
			g.Playtime = o.Playtime
			a.db.Games[id] = g
		}
		a.mu.Unlock()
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
		a, b := a.db.Games[ids[i]], a.db.Games[ids[j]]
		if a.Tracked != b.Tracked {
			return a.Tracked
		}
		return ids[i] < ids[j]
	})
	a.syncState.Total = len(ids)
	a.syncState.Message = "Reading achievement data"
	a.mu.Unlock()
	modern := false
	probeID := ""
	var probeResult Game
	for _, id := range ids {
		a.mu.Lock()
		g := a.db.Games[id]
		a.mu.Unlock()
		if only == "" && g.GameTotal <= 0 && !g.HasStats {
			continue
		}
		if result, err := a.steam.modernStats(a.ctx, c, id, g); err == nil {
			modern, probeID, probeResult = true, id, result
		}
		break
	}
	jobs := make(chan string)
	var workers sync.WaitGroup
	for i := 0; i < 4; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for id := range jobs {
				if a.ctx.Err() != nil {
					return
				}
				a.mu.Lock()
				old := a.db.Games[id]
				a.mu.Unlock()
				var g Game
				var e error
				if id == probeID {
					g = probeResult
				} else {
					g, e = a.steam.preferredStats(a.ctx, c, id, old, modern)
				}
				a.mu.Lock()
				current := a.db.Games[id]
				if e != nil {
					current.Error = e.Error()
					if !current.HasTotal() && g.HasTotal() {
						current.GameTotal = g.GameTotal
						current.TotalKnown = true
					}
					if current.Name == "" || current.Name == "App "+id {
						if g.Name != "" {
							current.Name = g.Name
						}
					}
					g = current
					a.syncState.Errors++
				} else {
					g.Tracked = g.Tracked || current.Tracked
					g.EverCompleted = g.EverCompleted || current.EverCompleted
					if g.LastCompleted == "" {
						g.LastCompleted = current.LastCompleted
					}
					if len(g.Sets) == 0 {
						g.Sets = current.Sets
						g.SetsStale = true
					}
				}
				a.db.Games[id] = g
				a.syncState.Done++
				if a.syncState.Done%20 == 0 {
					if e := a.saveLocked(); e != nil {
						log.Print("Checkpoint failed: ", e)
					}
				}
				a.mu.Unlock()
				if g.Tracked && g.IconHash != "" {
					a.steam.icon(a.ctx, a.dir, id, g.IconHash)
				}
			}
		}()
	}
	for _, id := range ids {
		select {
		case <-a.ctx.Done():
			close(jobs)
			workers.Wait()
			finish("Sync interrupted", false)
			return
		case jobs <- id:
		}
	}
	close(jobs)
	workers.Wait()
	if a.ctx.Err() != nil {
		finish("Sync interrupted", false)
		return
	}
	a.mu.Lock()
	errs := a.syncState.Errors
	a.mu.Unlock()
	finish(fmt.Sprintf("Sync finished: %d checked, %d unavailable", len(ids), errs), true)
}

func (a *App) schedule() {
	if a.configured() {
		a.startSync("")
	}
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-ticker.C:
			a.mu.Lock()
			last := a.db.LastSync
			ready := a.config != nil
			a.mu.Unlock()
			t, e := time.Parse(time.RFC3339, last)
			if ready && (e != nil || time.Since(t) >= 24*time.Hour) {
				a.startSync("")
			}
		}
	}
}
