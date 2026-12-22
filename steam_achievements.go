package main

import (
	"context"
	"fmt"
	"strings"
)

func (s *SteamClient) achievementStats(ctx context.Context, c Config, id string, old Game, progress *AchievementProgress) (Game, error) {
	g, modernErr := s.modernAchievementStats(ctx, c, id, old, progress)
	if modernErr != nil {
		detail := strings.ToLower(modernErr.Error())
		if strings.Contains(detail, "schema") && strings.Contains(detail, "mismatch") && ctx.Err() == nil {
			g, modernErr = s.modernAchievementStats(ctx, c, id, old, progress)
		}
	}
	if modernErr == nil {
		return g, nil
	}
	if g.HasTotal() && (!old.HasTotal() || g.GameTotal > old.GameTotal) {
		old.GameTotal = g.GameTotal
		old.TotalKnown = true
	}
	fallback, fallbackErr := s.fallbackAchievementStats(ctx, c, id, old)
	if fallbackErr == nil {
		if fallback.MyTotal == 0 && ((progress != nil && progress.Unlocked > 0) || (old.HasUnlocked() && old.MyTotal > 0)) {
			return old, fmt.Errorf("Modern: %w; Fallback: Zero would contradict known unlocks", modernErr)
		}
		return fallback, nil
	}
	return fallback, fmt.Errorf("Modern: %w; Fallback: %w", modernErr, fallbackErr)
}
