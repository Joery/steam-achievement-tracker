package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestReleaseVersionComparison(t *testing.T) {
	tests := []struct {
		candidate, current string
		want               bool
	}{
		{"v0.2.0", "0.1.0", true},
		{"v0.2.0", "0.2.0", false},
		{"v0.3.0", "0.3.1", false},
		{"1.0.0", "1.0.0-beta.1", true},
		{"1.0.0-beta.1", "1.0.0", false},
		{"1.1.0-beta.1", "1.0.0", true},
		{"1.0.0-" + strings.Repeat("x", 122), "0.0.0", true},
		{"1.0.0-" + strings.Repeat("x", 123), "0.0.0", false},
	}
	for _, tt := range tests {
		t.Run("Compare_"+tt.candidate+"_vs_"+tt.current, func(t *testing.T) {
			if got := newerVersion(tt.candidate, tt.current); got != tt.want {
				t.Fatalf("Unexpected result from newerVersion(%q, %q) = %t, want %t", tt.candidate, tt.current, got, tt.want)
			}
		})
	}
}

func TestUpdateChannel(t *testing.T) {
	tests := []struct {
		current, built, configured, want string
	}{
		{"0.2.0", "", "", "latest"},
		{"0.2.0", "latest", "", "latest"},
		{"0.2.0", "beta", "", "beta"},
		{"1.0.0-beta.1", "", "", "beta"},
		{"1.0.0-beta.1", "beta", "", "beta"},
		{"1.0.0-beta.1", "beta", "latest", "latest"},
		{"1.0.0", "latest", "disabled", "disabled"},
	}
	for _, tt := range tests {
		if got := resolveUpdateChannel(tt.current, tt.built, tt.configured); got != tt.want {
			t.Errorf("Unexpected result from resolveUpdateChannel(%q, %q, %q) = %q, want %q", tt.current, tt.built, tt.configured, got, tt.want)
		}
	}
}

func TestStableReleaseCheck(t *testing.T) {
	tests := []struct {
		name, current, body, latest string
		status                      int
		available, failed           bool
	}{
		{"Newer", "0.2.0", `{"tag_name":"v0.3.0"}`, "0.3.0", 200, true, false},
		{"Same", "0.2.0", `{"tag_name":"v0.2.0"}`, "0.2.0", 200, false, false},
		{"Older", "1.0.0-beta.1", `{"tag_name":"v0.4.1"}`, "0.4.1", 200, false, false},
		{"StableAfterBeta", "1.0.0-beta.1", `{"tag_name":"v1.0.0"}`, "1.0.0", 200, true, false},
		{"PrereleaseFlag", "0.2.0", `{"tag_name":"v1.0.0","prerelease":true}`, "", 200, false, true},
		{"PrereleaseSuffix", "0.2.0", `{"tag_name":"v1.0.0-beta.1"}`, "", 200, false, true},
		{"Draft", "0.2.0", `{"tag_name":"v1.0.0","draft":true}`, "", 200, false, true},
		{"NoStableRelease", "0.2.0", `{}`, "", 404, false, true},
		{"BadResponse", "0.2.0", `not JSON`, "", 200, false, true},
		{"RateLimit", "0.2.0", `{}`, "", 429, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/releases/latest" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "" {
					t.Errorf("Unexpected request: %s %s", r.Method, r.URL)
				}
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			}))
			defer server.Close()
			u := checkRelease(context.Background(), server.Client(), server.URL+"/releases", tt.current, "latest")
			if u.Error != tt.failed || u.Available != tt.available || u.Latest != tt.latest || u.Checked == "" {
				t.Fatal(u)
			}
		})
	}
}

func TestBetaReleaseCheck(t *testing.T) {
	tests := []struct {
		name, current, body, latest string
		available, failed           bool
	}{
		{"StableCatchesUp", "0.1.0", `[{"tag_name":"v0.1.0","prerelease":true},{"tag_name":"v0.2.0"}]`, "0.2.0", true, false},
		{"KeepFutureBeta", "1.0.0-beta.1", `[{"tag_name":"v0.4.1"},{"tag_name":"v1.0.0-beta.1","prerelease":true}]`, "1.0.0-beta.1", false, false},
		{"StableSupersedesBeta", "1.0.0-beta.1", `[{"tag_name":"v1.0.0"},{"tag_name":"v1.0.0-beta.2","prerelease":true}]`, "1.0.0", true, false},
		{"HigherBeta", "1.0.0-beta.2", `[{"tag_name":"v1.0.0-beta.2","prerelease":true},{"tag_name":"v0.4.1"},{"tag_name":"v1.0.0-beta.3","prerelease":true}]`, "1.0.0-beta.3", true, false},
		{"NumericPrerelease", "0.2.0", `[{"tag_name":"v0.3.0","prerelease":true}]`, "0.3.0", true, false},
		{"NoReleases", "0.2.0", `[]`, "", false, true},
		{"InvalidResponse", "0.2.0", `null`, "", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/releases" || r.URL.Query().Get("page") != "1" || r.URL.Query().Get("per_page") != "100" || r.Header.Get("Authorization") != "" {
					t.Errorf("Unexpected request: %s %s", r.Method, r.URL)
				}
				fmt.Fprint(w, tt.body)
			}))
			defer server.Close()
			u := checkRelease(context.Background(), server.Client(), server.URL+"/releases", tt.current, "beta")
			if u.Error != tt.failed || u.Available != tt.available || u.Latest != tt.latest || u.Checked == "" {
				t.Fatal(u)
			}
		})
	}
}

func TestBetaReleasePagination(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint("PageError_", fail), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Query().Get("page") {
				case "1":
					releases := make([]githubRelease, 100)
					for i := range releases {
						releases[i].Tag = "0.4.1"
					}
					_ = json.NewEncoder(w).Encode(releases)
				case "2":
					if fail {
						w.WriteHeader(http.StatusTooManyRequests)
					} else {
						fmt.Fprint(w, `[{"tag_name":"v1.0.0-beta.1","prerelease":true}]`)
					}
				default:
					t.Errorf("Unexpected page: %s", r.URL)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer server.Close()
			u := checkRelease(context.Background(), server.Client(), server.URL+"/releases", "0.2.0", "beta")
			if fail {
				if !u.Error || u.Available || u.Latest != "" {
					t.Fatal(u)
				}
			} else if u.Error || !u.Available || u.Latest != "1.0.0-beta.1" {
				t.Fatal(u)
			}
		})
	}
}

func TestDisabledReleaseCheck(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("Disabled or invalid check made a network request")
	}))
	defer server.Close()
	u := checkRelease(context.Background(), server.Client(), server.URL+"/releases", "0.2.0", "disabled")
	if u != (UpdateInfo{}) {
		t.Fatal(u)
	}
	u = checkRelease(context.Background(), server.Client(), server.URL+"/releases", "invalid", "latest")
	if !u.Error || u.Available {
		t.Fatal(u)
	}
}

func TestReleaseLinksAndFooter(t *testing.T) {
	tests := []struct {
		channel, body, tag string
	}{
		{"latest", `{"tag_name":"v1.0.0"}`, "v1.0.0"},
		{"beta", `[{"tag_name":"v1.0.0-beta.1","prerelease":true},{"tag_name":"0.4.1"}]`, "v1.0.0-beta.1"},
		{"beta", `[{"tag_name":"v1.0.0-beta.1","prerelease":true},{"tag_name":"1.0.0"}]`, "1.0.0"},
	}
	for _, tt := range tests {
		t.Run("Channel_"+tt.channel+"_"+tt.tag, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, tt.body)
			}))
			defer server.Close()
			u := checkRelease(context.Background(), server.Client(), server.URL+"/releases", "0.3.1", tt.channel)
			if u.Error || !u.Available || u.ReleaseLink() != releasePage+"/tag/"+tt.tag {
				t.Fatal(u)
			}
		})
	}
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	h := a.router()
	get := func(path string, authenticated bool) string {
		req := httptest.NewRequest("GET", path, nil)
		if authenticated {
			req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("GET %s: %d", path, w.Code)
		}
		return w.Body.String()
	}
	a.update = UpdateInfo{Latest: version, Checked: "2026-01-01T00:00:00Z"}
	check := func(body string) {
		t.Helper()
		footerContent := []string{
			`class="update-current">Up to date`,
			`/img/favicon.svg`,
			"Not affiliated with Valve or Steam.",
			"</html>",
		}
		for _, want := range footerContent {
			if !strings.Contains(body, want) {
				t.Errorf("Missing %q", want)
			}
		}
	}
	check(get("/setup", false))
	a.config = &Config{SteamID: "76561198000000000", TimeZone: "UTC"}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	check(get("/login", false))
	check(get("/settings", true))
	check(get("/", true))
	a.update = UpdateInfo{Latest: "1.0.0", Available: true, Checked: "2026-01-01T00:00:00Z", URL: releasePage + "/tag/v1.0.0"}
	if body := get("/", true); !strings.Contains(body, releasePage+"/tag/v1.0.0") || !strings.Contains(body, `class="update-available">Version 1.0.0 available`) {
		t.Fatal("Missing available release link")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/img/favicon.svg", nil))
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Type"), "image/svg+xml") {
		t.Fatal("Favicon unavailable", w.Code)
	}
}

func TestUpdateScheduleDoesNotStartWithDisabledOrInvalidChannel(t *testing.T) {
	for _, channel := range []string{"disabled", "invalid"} {
		t.Setenv("UPDATE_CHANNEL", channel)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		a := &App{ctx: ctx}
		a.updateSchedule()
		if a.update != (UpdateInfo{}) {
			t.Errorf("Unexpected check for channel %q", channel)
		}
	}
}
