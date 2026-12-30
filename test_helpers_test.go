package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testAPIKey = "0123456789abcdef0123456789abcdef"
const testPassword = "SAT-test-password-2026"

func testCookie(t *testing.T, w *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("Missing cookie %s", name)
	return nil
}

func testFormRequest(path string, values url.Values, cookies ...*http.Cookie) *http.Request {
	req := httptest.NewRequest("POST", path, strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	return req
}

func setupTestApp(t *testing.T) (*App, http.Handler, *http.Cookie) {
	t.Helper()
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	steam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ISteamUser/GetPlayerSummaries/v2/":
			fmt.Fprint(w, `{"response":{"players":[{"steamid":"76561198000000000","personaname":"Test Account"}]}}`)
		case "/IPlayerService/GetOwnedGames/v1/":
			fmt.Fprint(w, `{"response":{"game_count":0,"games":[]}}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(steam.Close)
	t.Cleanup(cancel)
	a, e := newApp(ctx, dir, &SteamClient{base: steam.URL, client: steam.Client()})
	if e != nil {
		t.Fatal(e)
	}
	h := a.router()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 303 || w.Header().Get("Location") != "/setup" {
		t.Fatal(w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/setup", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Validate and initialize SAT") {
		t.Fatal(w.Code, w.Body.String())
	}
	fc := testCookie(t, w, "sat_form")
	v := url.Values{"csrf": {fc.Value}, "api_key": {strings.Repeat("a", 32)}, "profile": {"76561198000000000"}, "timezone": {"UTC"}, "password": {"test-password-123"}, "confirm": {"test-password-123"}}
	req := testFormRequest("/setup", v, fc)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	sc := testCookie(t, w, "sat_session")
	waitForTestSync(t, a)
	return a, h, sc
}

func waitForTestSync(t *testing.T, a *App) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		a.mu.Lock()
		running := a.syncState.Running
		lastSync := a.db.LastSync
		a.mu.Unlock()
		if !running {
			if lastSync == "" {
				t.Fatal("Initial sync did not finish")
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("Initial sync did not finish")
}

func testJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	var result bytes.Buffer
	if err := jpeg.Encode(&result, image.NewRGBA(image.Rect(0, 0, width, height)), nil); err != nil {
		t.Fatal(err)
	}
	return result.Bytes()
}

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testResponse(r *http.Request, code int, data []byte) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(data)), Request: r}
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("Timed out waiting for condition")
}

func credentialFixture(t *testing.T, dir string, legacy bool) Config {
	t.Helper()
	hours := 8
	c := Config{Version: configSchema, SteamID: "76561198000000000", SteamName: "Old account name", APIKey: testAPIKey, TimeZone: "Europe/Amsterdam", SyncInterval: &hours}
	setPassword(&c, testPassword)
	if legacy {
		c.Version = 1
		if err := writeJSON(filepath.Join(dir, "config.json"), diskConfig{Config: c, LegacyAPIKey: c.APIKey}, false); err != nil {
			t.Fatal(err)
		}
	} else if err := saveConfig(dir, &c, true); err != nil {
		t.Fatal(err)
	}
	return c
}

func newRouteTestApp(t *testing.T) (*App, http.Handler, *http.Cookie) {
	t.Helper()
	transport := testTransport(func(r *http.Request) (*http.Response, error) {
		t.Errorf("Unexpected request to %s", r.URL.Path)
		return testResponse(r, http.StatusBadRequest, nil), nil
	})
	a, err := newApp(context.Background(), t.TempDir(), &SteamClient{client: &http.Client{Transport: transport}})
	if err != nil {
		t.Fatal(err)
	}
	a.config = &Config{SteamID: "76561198000000000", TimeZone: "UTC", APIKey: testAPIKey}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	return a, a.router(), &http.Cookie{Name: "sat_session", Value: "test"}
}

func fixtureSteamClient(f map[string]string) *SteamClient {
	return &SteamClient{base: "https://example.test", client: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		p := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/")+"/", "/", 3)[1]
		if raw, ok := f[p]; ok {
			return testResponse(r, http.StatusOK, []byte(raw)), nil
		}
		return testResponse(r, http.StatusNotFound, nil), nil
	})}}
}
