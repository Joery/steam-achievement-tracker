package main

import (
	"io/fs"
	"net/http"
	"strings"
)

func (a *App) router() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("ok\n"))
	})
	for _, dir := range []string{"css", "js", "img"} {
		static, err := fs.Sub(webFS, "web/"+dir)
		if err != nil {
			panic(err)
		}
		prefix := "/" + dir + "/"
		mux.Handle("GET "+prefix, http.StripPrefix(prefix, http.FileServer(http.FS(static))))
	}
	mux.HandleFunc("GET /timezones.json", func(w http.ResponseWriter, r *http.Request) {
		data, err := webFS.ReadFile("web/timezones.json")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	})
	mux.HandleFunc("GET /setup", a.setupPage)
	mux.HandleFunc("POST /setup", a.setupSubmit)
	mux.HandleFunc("GET /login", a.loginPage)
	mux.HandleFunc("POST /login", a.loginSubmit)
	mux.HandleFunc("GET /{$}", a.auth(a.dashboard))
	mux.HandleFunc("GET /settings", a.auth(a.settingsPage))
	mux.HandleFunc("POST /settings", a.auth(a.settingsSubmit))
	mux.HandleFunc("POST /logout", a.auth(a.logout))
	mux.HandleFunc("GET /api/sync", a.auth(a.syncAPI))
	mux.HandleFunc("POST /sync", a.auth(a.refresh))
	mux.HandleFunc("POST /track", a.auth(a.track))
	mux.HandleFunc("GET /icons/{file}", a.auth(a.serveIcon))
	mux.HandleFunc("GET /avatar.jpg", a.auth(a.serveAvatar))
	mux.HandleFunc("GET /export", a.auth(a.export))
	mux.HandleFunc("POST /diagnostics", a.auth(a.diagnostics))
	mux.HandleFunc("POST /hide", a.auth(a.hide))
	mux.HandleFunc("POST /rename", a.auth(a.renameGame))
	mux.HandleFunc("POST /import", a.auth(a.importGames))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		if strings.HasPrefix(r.URL.Path, "/css/") || strings.HasPrefix(r.URL.Path, "/js/") || strings.HasPrefix(r.URL.Path, "/img/") || r.URL.Path == "/timezones.json" {
			w.Header().Set("Cache-Control", "no-cache")
		} else {
			w.Header().Set("Cache-Control", "no-store")
		}
		mux.ServeHTTP(w, r)
	})
}

func (a *App) auth(next func(http.ResponseWriter, *http.Request, Session)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.configured() {
			http.Redirect(w, r, "/setup", http.StatusSeeOther)
			return
		}
		s, ok := a.session(r)
		if !ok {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		if r.Method == "POST" {
			r.Body = http.MaxBytesReader(w, r.Body, 12<<20)
			var e error
			if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
				e = r.ParseMultipartForm(1 << 20)
				if r.MultipartForm != nil {
					defer r.MultipartForm.RemoveAll()
				}
			} else {
				e = r.ParseForm()
			}
			if e != nil {
				http.Error(w, "Invalid or oversized request", http.StatusBadRequest)
				return
			}
			if s.CSRF != r.FormValue("csrf") {
				http.Error(w, "Invalid form token", http.StatusForbidden)
				return
			}
		}
		next(w, r, s)
	}
}
