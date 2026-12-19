package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

const releaseAPI = "https://api.github.com/repos/Joery/steam-achievement-tracker/releases"
const releasePage = "https://github.com/Joery/steam-achievement-tracker/releases"

type UpdateInfo struct {
	Latest    string `json:"latest"`
	Available bool   `json:"available"`
	Checked   string `json:"checked"`
	Error     bool   `json:"error"`
	URL       string `json:"release_url,omitempty"`
}

var releaseVersionPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-([0-9A-Za-z]+([.-][0-9A-Za-z]+)*))?$`)

type releaseVersion struct {
	core [3]string
	pre  []string
}

func parseReleaseVersion(s string) (releaseVersion, bool) {
	var v releaseVersion
	s = strings.TrimPrefix(s, "v")
	if len(s) > 128 {
		return v, false
	}
	m := releaseVersionPattern.FindStringSubmatch(s)
	if m == nil {
		return v, false
	}
	copy(v.core[:], m[1:4])
	if m[5] != "" {
		v.pre = strings.Split(m[5], ".")
	}
	return v, true
}

func numericIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func compareNumeric(a, b string) int {
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return strings.Compare(a, b)
}

func newerVersion(latest, current string) bool {
	a, ok := parseReleaseVersion(latest)
	b, ok2 := parseReleaseVersion(current)
	if !ok || !ok2 {
		return false
	}
	for i := range a.core {
		if c := compareNumeric(a.core[i], b.core[i]); c != 0 {
			return c > 0
		}
	}
	if len(a.pre) == 0 || len(b.pre) == 0 {
		return len(a.pre) == 0 && len(b.pre) != 0
	}
	for i := 0; i < len(a.pre) && i < len(b.pre); i++ {
		x, y := a.pre[i], b.pre[i]
		nx, ny := numericIdentifier(x), numericIdentifier(y)
		var c int
		switch {
		case nx && ny:
			c = compareNumeric(x, y)
		case nx:
			return false
		case ny:
			return true
		default:
			c = strings.Compare(x, y)
		}
		if c != 0 {
			return c > 0
		}
	}
	return len(a.pre) > len(b.pre)
}

func resolveUpdateChannel(current, builtChannel, configured string) string {
	switch strings.ToLower(strings.TrimSpace(configured)) {
	case "latest":
		return "latest"
	case "beta":
		return "beta"
	case "disabled":
		return "disabled"
	case "":
		v, ok := parseReleaseVersion(current)
		if builtChannel == "beta" || (ok && len(v.pre) > 0) {
			return "beta"
		}
		return "latest"
	default:
		return ""
	}
}

type githubRelease struct {
	Tag   string `json:"tag_name"`
	Draft bool   `json:"draft"`
	Pre   bool   `json:"prerelease"`
}

func fetchReleases(ctx context.Context, client *http.Client, endpoint, current string, result any) error {
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if e != nil {
		return e
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "SteamAchievementTracker/"+current)
	r, e := client.Do(req)
	if e != nil {
		return e
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub release check: HTTP %d", r.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(result)
}

func checkRelease(ctx context.Context, client *http.Client, endpoint, current, channel string) UpdateInfo {
	if channel == "disabled" {
		return UpdateInfo{}
	}
	u := UpdateInfo{Checked: timestamp(time.Now()), Error: true}
	if _, ok := parseReleaseVersion(current); !ok {
		return u
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var latest, latestTag string
	switch channel {
	case "latest":
		var r githubRelease
		if e := fetchReleases(ctx, client, endpoint+"/latest", current, &r); e != nil || r.Draft || r.Pre {
			return u
		}
		v, ok := parseReleaseVersion(r.Tag)
		if !ok || len(v.pre) != 0 {
			return u
		}
		latest = strings.TrimPrefix(r.Tag, "v")
		latestTag = r.Tag
	case "beta":
		const pageSize = 100
		for page := 1; ; page++ {
			if page > 100 {
				return u
			}
			var releases []githubRelease
			pageURL := fmt.Sprintf("%s?per_page=%d&page=%d", endpoint, pageSize, page)
			if e := fetchReleases(ctx, client, pageURL, current, &releases); e != nil || releases == nil {
				return u
			}
			for _, r := range releases {
				v, ok := parseReleaseVersion(r.Tag)
				if r.Draft || !ok || (!r.Pre && len(v.pre) != 0) {
					continue
				}
				tag := strings.TrimPrefix(r.Tag, "v")
				if latest == "" || newerVersion(tag, latest) {
					latest = tag
					latestTag = r.Tag
				}
			}
			if len(releases) < pageSize {
				break
			}
		}
	default:
		return u
	}
	if latest == "" {
		return u
	}
	u.Latest = latest
	u.URL = releasePage + "/tag/" + latestTag
	u.Available = newerVersion(latest, current)
	u.Error = false
	return u
}

func (a *App) updateSchedule() {
	channel := resolveUpdateChannel(version, releaseChannel, os.Getenv("UPDATE_CHANNEL"))
	if channel == "" {
		log.Print("Invalid UPDATE_CHANNEL: Release checks disabled (use latest, beta or disabled)")
		return
	}
	if channel == "disabled" {
		return
	}
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	for {
		u := checkRelease(a.ctx, client, releaseAPI, version, channel)
		a.mu.Lock()
		if !u.Error || a.update.Checked == "" {
			a.update = u
		} else {
			a.update.Error = true
		}
		a.mu.Unlock()
		select {
		case <-a.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (u UpdateInfo) ReleaseLink() string {
	if u.URL != "" {
		return u.URL
	}
	return releasePage
}
