package main

import (
	"embed"
	"log"
	"net/http"
	"time"
)

//go:embed web/*.html web/partials/*.html web/css/* web/js/* web/img/* web/timezones.json
var webFS embed.FS

func (a *App) render(w http.ResponseWriter, name string, data any) {
	a.mu.Lock()
	switch page := data.(type) {
	case FormPage:
		page.Update = a.update
		page.SyncInterval = defaultSyncInterval
		if page.Settings && a.config != nil {
			page.KeyRequired = a.config.APIKey == ""
			page.SyncInterval = a.config.intervalHours()
			if a.config.SteamName != "" {
				page.SteamName = a.config.SteamName
			}
			tz, err := time.LoadLocation(a.config.TimeZone)
			if err != nil {
				tz = time.UTC
			}
			page.LastSync = displayTime(a.db.LastSync, tz)
			page.NextSync = a.nextSyncDisplayLocked(tz, time.Now())
		}
		data = page
	case Dashboard:
		page.Update = a.update
		data = page
	}
	a.mu.Unlock()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if e := a.templates.ExecuteTemplate(w, name, data); e != nil {
		log.Print("Render error: ", e)
	}
}

type FormPage struct {
	Update                                                    UpdateInfo
	Title, CSRF, Error, Profile, TimeZone, SteamName, SteamID string
	Setup, Settings, KeyRequired                              bool
	Version                                                   string
	Diagnostics                                               *DiagnosticReport
	TestID                                                    string
	SyncInterval                                              int
	LastSync, NextSync                                        string
}
