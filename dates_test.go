package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTimeZoneAsset(t *testing.T) {
	a, err := newApp(context.Background(), t.TempDir(), newSteamClient())
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	a.router().ServeHTTP(w, httptest.NewRequest("GET", "/timezones.json", nil))
	var zones []string
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &zones) != nil || len(zones) < 100 || !strings.Contains(w.Body.String(), "Europe/Amsterdam") {
		t.Fatal("Timezone asset unavailable")
	}
	w = httptest.NewRecorder()
	a.router().ServeHTTP(w, httptest.NewRequest("GET", "/setup", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `data-detect-zone="true"`) || !strings.Contains(w.Body.String(), `id="copy-domain"`) {
		t.Fatal("Setup timezone or domain fields unavailable")
	}
}

func TestLocalizedDates(t *testing.T) {
	tz, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Fatal(err)
	}
	if displayDate("2025-12-31T23:00:00Z", tz) != "01/01/2026" || displayTime("2025-12-31T23:00:00Z", tz) != "01/01/2026 00:00:00" || formatDate("2025-12-31T23:00:00Z", tz) != "2026-01-01" || displayDate("2026-01-01", tz) != "01/01/2026" {
		t.Fatal("Incorrect localized date")
	}
}
