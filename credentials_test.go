package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCredentialEncryptionAndAuthentication(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	a, err := encryptAPIKey(key, testAPIKey)
	if err != nil {
		t.Fatal(err)
	}
	b, err := encryptAPIKey(key, testAPIKey)
	if err != nil || a == b || strings.Contains(a, testAPIKey) {
		t.Fatal("Encryption failed to use fresh nonces", err)
	}
	if decoded, err := decryptAPIKey(key, a); err != nil || decoded != testAPIKey {
		t.Fatal("Round trip failed", err)
	}
	if _, err := decryptAPIKey(bytes.Repeat([]byte{9}, 32), a); err == nil {
		t.Fatal("Wrong key accepted")
	}
	payload, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(a, "v1:"))
	if err != nil {
		t.Fatal(err)
	}
	payload[len(payload)-1] ^= 1
	if _, err := decryptAPIKey(key, "v1:"+base64.RawStdEncoding.EncodeToString(payload)); err == nil {
		t.Fatal("Tampering accepted")
	}
	for _, invalid := range []string{"", "v1:", "v2:example", "v1:!"} {
		if _, err := decryptAPIKey(key, invalid); err == nil {
			t.Fatal("Invalid ciphertext accepted")
		}
	}
}

func TestLostSecretRecoveryThroughAuthenticatedSettings(t *testing.T) {
	dir := t.TempDir()
	old := credentialFixture(t, dir, false)
	oldKey, err := os.ReadFile(filepath.Join(dir, "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "secret.key")); err != nil {
		t.Fatal(err)
	}
	newKey := strings.Repeat("d", 32)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Query().Get("key") != newKey {
			t.Error("Incorrect key sent to Steam")
		}
		if r.URL.Path == "/IPlayerService/GetOwnedGames/v1/" {
			fmt.Fprint(w, `{"response":{"game_count":0,"games":[]}}`)
			return
		}
		w.WriteHeader(404)
	}))
	defer server.Close()
	a, err := newApp(context.Background(), dir, &SteamClient{base: server.URL, client: server.Client()})
	if err != nil || !a.configured() || a.config.APIKey != "" || !verifyPassword(*a.config, testPassword) {
		t.Fatal("Missing secret prevented login", err)
	}
	if _, ok := a.nextScheduledLocked(time.Now()); ok || a.startSync("") {
		t.Fatal("Sync attempted without a key")
	}
	if _, err := os.Stat(filepath.Join(dir, "secret.key")); !os.IsNotExist(err) {
		t.Fatal("Restart silently replaced missing secret")
	}
	a.sessions["test"] = Session{CSRF: "csrf", Expires: time.Now().Add(time.Hour)}
	req := httptest.NewRequest("GET", "/settings", nil)
	req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
	w := httptest.NewRecorder()
	a.router().ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Steam API key unavailable") || !strings.Contains(w.Body.String(), "API key required") {
		t.Fatal("Credential recovery message not displayed", w.Code)
	}
	if report := a.diagnose(context.Background(), *a.config, "101"); len(report.Details) != 1 || report.Details[0].Result != credentialNotice || calls.Load() != 0 {
		t.Fatal("Diagnostics attempted to use missing credentials")
	}
	post := func(password string) *httptest.ResponseRecorder {
		form := url.Values{"csrf": {"csrf"}, "timezone": {"Europe/Amsterdam"}, "current_password": {password}, "api_key": {newKey}, "sync_interval_hours": {"8"}}
		req := httptest.NewRequest("POST", "/settings", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: "sat_session", Value: "test"})
		w := httptest.NewRecorder()
		a.router().ServeHTTP(w, req)
		return w
	}
	if w := post("incorrect"); w.Code != 400 || calls.Load() != 0 {
		t.Fatal("Unauthenticated recovery accepted", w.Code)
	}
	if w := post(testPassword); w.Code != 303 || calls.Load() != 1 {
		t.Fatal("Authenticated recovery failed", w.Code, w.Body.String())
	}
	c, _, err := loadConfig(dir)
	if err != nil || c.APIKey != newKey || c.PasswordHash != old.PasswordHash || !verifyPassword(c, testPassword) {
		t.Fatal("Replacement not persisted", err)
	}
	secret, err := os.ReadFile(filepath.Join(dir, "secret.key"))
	if err != nil || bytes.Equal(secret, oldKey) {
		t.Fatal("New secret not generated", err)
	}
	if _, ok := a.nextScheduledLocked(time.Now()); !ok {
		t.Fatal("Scheduler did not resume")
	}
}

func TestSecretCorruptionDoesNotOverwriteCiphertext(t *testing.T) {
	dir := t.TempDir()
	credentialFixture(t, dir, false)
	path := filepath.Join(dir, "config.json")
	before, _ := os.ReadFile(path)
	if err := os.WriteFile(filepath.Join(dir, "secret.key"), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	a, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil || a.config.APIKey != "" || a.syncState.Message != credentialNotice {
		t.Fatal("Bad key not handled safely", err)
	}
	after, _ := os.ReadFile(path)
	key, _ := os.ReadFile(filepath.Join(dir, "secret.key"))
	if !bytes.Equal(before, after) || string(key) != "invalid" {
		t.Fatal("Recovery altered data before authentication")
	}
}

func TestCredentialMigrationAndPersistentVolume(t *testing.T) {
	dir := t.TempDir()
	original := credentialFixture(t, dir, true)
	a, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil || a.config.APIKey != testAPIKey || a.config.Version != configSchema || a.config.PasswordHash != original.PasswordHash || a.config.PasswordSalt != original.PasswordSalt {
		t.Fatal("Credential migration failed", err)
	}
	for _, name := range []string{"config.json", "secret.key"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("Insecure file mode", name, err)
		}
	}
	configPath := filepath.Join(dir, "config.json")
	before, err := os.ReadFile(configPath)
	if err != nil || bytes.Contains(before, []byte(testAPIKey)) || bytes.Contains(before, []byte(`"steam_api_key"`)) || !bytes.Contains(before, []byte(`"steam_api_key_encrypted"`)) {
		t.Fatal("Plaintext key persisted", err)
	}
	if _, err := os.Stat(configPath + ".bak"); !os.IsNotExist(err) {
		t.Fatal("Migration created plaintext configuration backup", err)
	}
	key, err := os.ReadFile(filepath.Join(dir, "secret.key"))
	if err != nil || len(key) != secretKeySize {
		t.Fatal("Missing persistent secret", err)
	}
	b, err := newApp(context.Background(), dir, newSteamClient())
	if err != nil || b.config.APIKey != testAPIKey || !verifyPassword(*b.config, testPassword) {
		t.Fatal("Volume restart lost credentials", err)
	}
	after, err := os.ReadFile(configPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("Restart unnecessarily rewrote credentials", err)
	}
	key2, err := os.ReadFile(filepath.Join(dir, "secret.key"))
	if err != nil || !bytes.Equal(key, key2) {
		t.Fatal("Restart changed the persistent secret", err)
	}
	c := *b.config
	c.TimeZone = "UTC"
	if err := saveConfig(dir, &c, false); err != nil || c.EncryptedAPIKey != b.config.EncryptedAPIKey {
		t.Fatal("Non-secret setting changed ciphertext", err)
	}
}
