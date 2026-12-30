package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPasswordVector(t *testing.T) {
	got := hex.EncodeToString(passwordDigest("password", []byte("salt"), 1))
	if got != "120fb6cffcf8b32c43e7225256c4f837a86548c92ccc35480805987cb70be17b" {
		t.Fatal(got)
	}
}

func TestSetupAndAuthentication(t *testing.T) {
	a, h, sc := setupTestApp(t)
	if persisted, legacy, err := loadConfig(a.dir); err != nil || legacy || persisted.Version != configSchema || persisted.APIKey != strings.Repeat("a", 32) {
		t.Fatal("Setup did not persist encrypted credentials", err)
	}
	configBytes, err := os.ReadFile(filepath.Join(a.dir, "config.json"))
	if err != nil || bytes.Contains(configBytes, []byte(`"steam_api_key"`)) || bytes.Contains(configBytes, []byte(strings.Repeat("a", 32))) {
		t.Fatal("Setup persisted plaintext credentials", err)
	}
	req := httptest.NewRequest("GET", "/settings", nil)
	req.AddCookie(sc)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Test Account") || !strings.Contains(w.Body.String(), "GitHub") {
		t.Fatal(w.Code, w.Body.String())
	}
	req = httptest.NewRequest("POST", "/logout", strings.NewReader("csrf=wrong"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(sc)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatal("Expected CSRF rejection", w.Code)
	}
}

func TestProtectedRoutes(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{SteamID: "76561198000000000", SteamName: "Example", TimeZone: "UTC", APIKey: testAPIKey}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	a.sessions["expired"] = Session{CSRF: "expired", Expires: time.Now().Add(-time.Hour)}
	const privateData = "Private test fixture"
	for _, name := range []string{"config.json", "config.json.bak", "games.json", "games.json.bak", "secret.key"} {
		if err := os.WriteFile(filepath.Join(a.dir, name), []byte(privateData), 0600); err != nil {
			t.Fatal(err)
		}
	}
	icon := testJPEG(t, 32, 32)
	for _, name := range []string{"icons/101.jpg", "avatar.jpg"} {
		if err := os.WriteFile(filepath.Join(a.dir, name), icon, 0600); err != nil {
			t.Fatal(err)
		}
	}
	h := a.router()
	get := func(path, session string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		if session != "" {
			req.AddCookie(&http.Cookie{Name: "sat_session", Value: session})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	privatePaths := []string{
		"/config.json",
		"/config.json.bak",
		"/games.json",
		"/games.json.bak",
		"/secret.key",
		"/data/config.json",
		"/data/games.json",
		"/data/secret.key",
		"/web/dashboard.html",
		"/shared.html",
		"/svg/favicon.svg",
		"/data/timezones.json",
	}
	for _, path := range privatePaths {
		for _, session := range []string{"", "test"} {
			w := get(path, session)
			if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), privateData) {
				t.Errorf("Private or obsolete path accessible: %s (%d)", path, w.Code)
			}
		}
	}
	for _, path := range []string{"/", "/settings", "/api/sync", "/export", "/icons/101.jpg", "/avatar.jpg"} {
		w := get(path, "")
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("Unauthenticated route was not protected: %s (%d)", path, w.Code)
		}
	}
	if w := get("/", "expired"); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
		t.Fatal("Expired session accepted", w.Code)
	}
	if _, ok := a.sessions["expired"]; ok {
		t.Fatal("Expired session was not removed")
	}
	for _, path := range []string{"/icons/101.jpg", "/avatar.jpg"} {
		w := get(path, "test")
		if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), icon) || w.Header().Get("Cache-Control") != "private, no-cache" {
			t.Errorf("Authenticated icon unavailable: %s (%d)", path, w.Code)
		}
	}
	if w := get("/icons/not-a-game.jpg", "test"); w.Code != http.StatusNotFound {
		t.Fatal("Invalid icon path accepted", w.Code)
	}
	postPaths := []string{
		"/settings",
		"/logout",
		"/sync",
		"/track",
		"/diagnostics",
		"/hide",
		"/rename",
		"/import",
	}
	for _, path := range postPaths {
		req := httptest.NewRequest("POST", path, strings.NewReader("csrf=invalid"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("Invalid CSRF accepted: %s (%d)", path, w.Code)
		}
	}
}

func TestLoginSessionLifecycle(t *testing.T) {
	dir := t.TempDir()
	credentialFixture(t, dir, false)
	a, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	h := a.router()
	login := func(password string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("GET", "/login", nil)
		req.Header.Set("X-Forwarded-Proto", "https")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatal("Login page unavailable", w.Code)
		}
		form := testCookie(t, w, "sat_form")
		if !form.Secure || !form.HttpOnly || form.SameSite != http.SameSiteLaxMode {
			t.Fatal("Missing or insecure login form cookie")
		}
		values := url.Values{"csrf": {form.Value}, "password": {password}}
		req = testFormRequest("/login", values, form)
		req.Header.Set("X-Forwarded-Proto", "https")
		w = httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	if w := login("Incorrect password"); w.Code != http.StatusUnauthorized || len(a.sessions) != 0 {
		t.Fatal("Incorrect password accepted", w.Code)
	}
	w := login(testPassword)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Fatal("Correct password rejected", w.Code)
	}
	session := testCookie(t, w, "sat_session")
	if !session.HttpOnly || !session.Secure || session.SameSite != http.SameSiteLaxMode || session.MaxAge != 86400 {
		t.Fatal("Missing or insecure session cookie")
	}
	s, ok := a.sessions[session.Value]
	if !ok || s.CSRF == "" {
		t.Fatal("Session was not created")
	}
	req := testFormRequest("/logout", url.Values{"csrf": {s.CSRF}}, session)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" || len(a.sessions) != 0 {
		t.Fatal("Logout did not invalidate session", w.Code)
	}
	req = httptest.NewRequest("GET", "/", nil)
	req.AddCookie(session)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
		t.Fatal("Logged-out session was reusable", w.Code)
	}
}

func TestLoginRateLimit(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		if !a.loginLimit.allow() {
			t.Fatal("Rate limit rejected a permitted attempt", i+1)
		}
	}
	if a.loginLimit.allow() {
		t.Fatal("Ninth attempt was not limited")
	}
	a.loginLimit.window = time.Now().Add(-time.Minute - time.Second)
	if !a.loginLimit.allow() || a.loginLimit.attempts != 1 {
		t.Fatal("Rate limit did not reset after one minute")
	}
}

func TestSetupValidation(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	h := a.router()
	tests := []struct {
		name, field, value, message string
		code                        int
	}{
		{"Invalid CSRF", "csrf", "invalid", "Invalid setup form", http.StatusForbidden},
		{"Invalid key", "api_key", "invalid", "Enter a valid 32-character Steam Web API key.", http.StatusBadRequest},
		{"Short password", "password", "short", "Use a password of at least 12 characters.", http.StatusBadRequest},
		{"Mismatched passwords", "confirm", "Different password", "Passwords do not match.", http.StatusBadRequest},
		{"Invalid time zone", "timezone", "Invalid/Zone", "Use a valid time zone", http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page := httptest.NewRecorder()
			h.ServeHTTP(page, httptest.NewRequest("GET", "/setup", nil))
			form := testCookie(t, page, "sat_form")
			values := url.Values{
				"csrf": {form.Value}, "api_key": {testAPIKey}, "profile": {"76561198000000000"},
				"timezone": {"UTC"}, "password": {testPassword}, "confirm": {testPassword},
			}
			values.Set(tt.field, tt.value)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, testFormRequest("/setup", values, form))
			if w.Code != tt.code || !strings.Contains(w.Body.String(), tt.message) || a.configured() {
				t.Fatalf("Invalid setup was not rejected: %d %s", w.Code, w.Body.String())
			}
			if _, err := os.Stat(filepath.Join(a.dir, "config.json")); !os.IsNotExist(err) {
				t.Fatal("Invalid setup persisted a configuration", err)
			}
		})
	}
}

func TestSettingsPasswordChange(t *testing.T) {
	dir := t.TempDir()
	original := credentialFixture(t, dir, false)
	a, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	a.sessions["other"] = Session{CSRF: "other-csrf", Expires: time.Now().Add(time.Hour)}
	oldSession := &http.Cookie{Name: "sat_session", Value: "test"}
	h := a.router()
	const newPassword = "SAT-new-password-2026"
	form := url.Values{"csrf": {"csrf"}, "timezone": {"UTC"}, "current_password": {testPassword}, "password": {newPassword}, "confirm": {"Mismatch"}}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, testFormRequest("/settings", form, oldSession))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Use matching passwords") || a.config.PasswordHash != original.PasswordHash || len(a.sessions) != 2 {
		t.Fatal("Mismatched password change modified credentials or sessions", w.Code)
	}
	form.Set("confirm", newPassword)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, testFormRequest("/settings", form, oldSession))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Fatal("Password change failed", w.Code)
	}
	current := testCookie(t, w, "sat_session")
	if _, ok := a.sessions[current.Value]; !ok || len(a.sessions) != 1 {
		t.Fatal("Password change did not replace previous sessions")
	}
	c, _, err := loadConfig(dir)
	if err != nil || c.APIKey != original.APIKey || c.EncryptedAPIKey != original.EncryptedAPIKey || !verifyPassword(c, newPassword) || verifyPassword(c, testPassword) {
		t.Fatal("Password change was not persisted or modified Steam credentials", err)
	}
	for _, old := range []string{"test", "other"} {
		req := httptest.NewRequest("GET", "/", nil)
		req.AddCookie(&http.Cookie{Name: "sat_session", Value: old})
		w = httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
			t.Fatal("Old session remained valid", old)
		}
	}
}

func TestSetupAndLoginRedirects(t *testing.T) {
	a, h, cookie := newRouteTestApp(t)
	tests := []struct {
		name, method, path, location string
		configured, signedIn         bool
	}{
		{"LoginBeforeSetup", "GET", "/login", "/setup", false, false},
		{"SubmitBeforeSetup", "POST", "/login", "/setup", false, false},
		{"SetupAfterConfiguration", "GET", "/setup", "/", true, false},
		{"RepeatSetup", "POST", "/setup", "/", true, false},
		{"AlreadySignedIn", "GET", "/login", "/", true, true},
	}
	config := a.config
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a.config = config
			if !tt.configured {
				a.config = nil
			}
			req := httptest.NewRequest(tt.method, tt.path, nil)
			if tt.signedIn {
				req.AddCookie(cookie)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusSeeOther || w.Header().Get("Location") != tt.location {
				t.Fatalf("Expected redirect to %s, got %d %q", tt.location, w.Code, w.Header().Get("Location"))
			}
		})
	}
}
