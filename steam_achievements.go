package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	unreleased     = "Unreleased"
	appUnavailable = "App unavailable"
)

type achievementCheck struct {
	Game
	primaryErr, fallbackErr, err error
}

func absentDefinitions(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range joined.Unwrap() {
			if !absentDefinitions(e) {
				return false
			}
		}
		return true
	}
	var se *steamError
	return err == nil || errors.Is(err, errNoResponse) || errors.Is(err, errNoDefinitions) ||
		errors.Is(err, errNoSchema) || errors.Is(err, errNoGlobal) ||
		(errors.As(err, &se) && se.Code == http.StatusNotFound)
}

func (g Game) canConfirmEmpty() bool {
	return g.GameTotal == 0 && g.MyTotal == 0 && g.LastAchievement == "" && g.LastCompleted == "" &&
		g.FirstAchievement == "" && !g.EverCompleted && len(g.Sets) == 0
}

func (s *SteamClient) achievementStats(ctx context.Context, c Config, id string, old Game, progress *AchievementProgress) (Game, error) {
	result := s.checkAchievements(ctx, c, id, old, progress)
	return result.Game, result.err
}

func (s *SteamClient) checkAchievements(ctx context.Context, c Config, id string, old Game, progress *AchievementProgress) achievementCheck {
	g, schemaTotal, primary := s.modernAchievementStats(ctx, c, id, old, progress)
	if primary != nil {
		detail := strings.ToLower(primary.Error())
		if strings.Contains(detail, "schema") && strings.Contains(detail, "mismatch") && ctx.Err() == nil {
			g, schemaTotal, primary = s.modernAchievementStats(ctx, c, id, old, progress)
		}
	}
	var fallback error
	if primary != nil {
		prior := old
		if g.HasTotal() && (!old.HasTotal() || g.GameTotal > old.GameTotal) {
			prior.GameTotal, prior.TotalKnown = g.GameTotal, true
		}
		g, fallback = s.fallbackAchievementStats(ctx, c, id, prior)
		if f, ok := fallback.(*fallbackFailure); ok && f.emptySchema && f.emptyGlobal() &&
			absentDefinitions(primary) && prior.canConfirmEmpty() &&
			playerErrorIs(f.player, http.StatusBadRequest, "Requested app has no stats") {
			g, fallback = g.withoutAchievements(), nil
		}
		if fallback == nil && g.MyTotal == 0 && ((progress != nil && progress.Unlocked > 0) || old.MyTotal > 0) {
			g, fallback = prior, errors.New("Zero would contradict known unlocks")
		}
		if fallback == nil && g.GameTotal == 0 && (!prior.canConfirmEmpty() || (progress != nil && progress.Total > 0)) {
			g, fallback = prior, errors.New("Empty schema would contradict known achievements")
		}
	}
	if fallback == nil && g.GameTotal > 0 && (schemaTotal > g.GameTotal ||
		(g.Complete() && progress != nil && progress.Total > g.GameTotal)) {
		verified := schemaTotal > g.GameTotal && progress != nil && progress.Total == schemaTotal &&
			progress.Unlocked == g.MyTotal && g.MyTotal >= old.MyTotal
		if verified {
			g.GameTotal = schemaTotal
			g.Tracked, g.EverCompleted, g.LastCompleted = old.Tracked, old.EverCompleted, old.LastCompleted
		} else {
			g = old
			g.UnlockedKnown, g.TotalKnown = old.HasUnlocked(), old.HasTotal()
			g.Known = false
			if schemaTotal > g.GameTotal {
				g.GameTotal, g.TotalKnown = schemaTotal, true
			}
		}
		g.LegacySteamComplete = nil
		g.SetsStale = len(g.Sets) > 0
		g.LastChecked = timestamp(time.Now())
		g.Error = ""
		g.Warning = "Steam sources disagree on the number of achievements"
	}
	result := achievementCheck{Game: g, primaryErr: primary, fallbackErr: fallback}
	result.Availability, result.StoreMissing = "", false
	if fallback != nil {
		result.err = fmt.Errorf("Modern: %w; Fallback: %w", primary, fallback)
	}
	needsName := !g.NameOverride && placeholderName(g.Name, id)
	if g.GameTotal > 0 {
		if needsName {
			if name, err := s.gameName(ctx, c, id); err == nil {
				result.Name = name
			}
		}
		return result
	}
	historical := old.Discovery == "play history" || old.Discovery == "recent play history" || old.Playtime > 0 && placeholderName(old.Name, id)
	if !needsName && result.err == nil && old.Availability == "" && !old.StoreMissing &&
		!historical && (old.Known || old.Playtime > 0) {
		return result
	}
	info, ok := s.storeDetails(ctx, id)
	if !ok {
		if result.err == nil && (old.Availability != "" || old.StoreMissing) {
			result.Game = old
			result.Availability = ""
			result.Warning = "Could not confirm Steam availability"
			result.LastChecked = timestamp(time.Now())
		}
		return result
	}
	if needsName && !placeholderName(info.Name, id) {
		result.Name = info.Name
	}
	if !absentDefinitions(primary) || (progress != nil && progress.Total > 0) ||
		!old.canConfirmEmpty() {
		return result
	}
	if !absentDefinitions(fallback) && !privateProfileFallback(fallback) {
		return result
	}
	switch {
	case info.Release.Upcoming != nil && *info.Release.Upcoming:
		result.Availability = unreleased
	case info.Missing && historical:
		result.StoreMissing = true
		if !old.StoreMissing {
			result.Known, result.TotalKnown = false, false
			result.Warning = "Steam listing unavailable, awaiting confirmation"
			result.Error = ""
			result.err = nil
			result.LastChecked = timestamp(time.Now())
			return result
		}
		result.Availability = appUnavailable
	default:
		if f, ok := fallback.(*fallbackFailure); ok && f.emptySchema && !old.Tracked && info.releasedWithoutAchievements() {
			result.Game = result.Game.withoutAchievements()
			result.err, result.fallbackErr = nil, nil
		}
		return result
	}
	result.Known, result.TotalKnown, result.UnlockedKnown = false, false, false
	result.Warning, result.Error = "", ""
	result.LastChecked = timestamp(time.Now())
	result.err = nil
	return result
}

func lastUnlockDate(previous string, before, now int, latest int64) string {
	if latest > 0 {
		return timestamp(time.Unix(latest, 0))
	}
	if now > 0 && before == now {
		return previous
	}
	return ""
}
