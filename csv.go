package main

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

type ImportRow struct {
	ID, Name, Date string
	My, Total      int
	Known          bool
	MyKnown        bool
	TotalKnown     bool
}

func normalizeHeader(v string) string {
	v = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(v, "\ufeff")))
	v = strings.NewReplacer("_", " ", "-", " ").Replace(v)
	return strings.Join(strings.Fields(v), " ")
}

func parseCSV(r io.Reader) ([]ImportRow, error) {
	const maxCSV = 10 << 20
	b, e := io.ReadAll(io.LimitReader(r, maxCSV+1))
	if e != nil {
		return nil, e
	}
	if len(b) > maxCSV {
		return nil, errors.New("CSV exceeds 10 MB")
	}
	text := strings.TrimPrefix(string(b), "\ufeff")
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("CSV is empty")
	}
	cr := csv.NewReader(strings.NewReader(text))
	first := strings.SplitN(text, "\n", 2)[0]
	if strings.Count(first, ";") > strings.Count(first, ",") {
		cr.Comma = ';'
	}
	cr.TrimLeadingSpace = true
	h, e := cr.Read()
	if e != nil {
		return nil, errors.New("Could not read CSV header")
	}
	columns := map[string]int{}
	for i, v := range h {
		columns[normalizeHeader(v)] = i
	}
	find := func(names ...string) int {
		for _, n := range names {
			if i, ok := columns[n]; ok {
				return i
			}
		}
		return -1
	}
	ni := find("name", "title", "game", "game name")
	ii := find("id", "appid", "app id", "steam app id")
	mi := find("my total", "my achievements", "achievements unlocked")
	ti := find("game total", "total achievements", "achievements total")
	di := find("date of last achievement", "date", "last achievement", "last unlock")
	if ni < 0 || ii < 0 || mi < 0 {
		return nil, errors.New("CSV needs Game, App ID and My total columns")
	}
	rows := []ImportRow{}
	seen := map[string]bool{}
	line := 1
	for {
		line++
		row, e := cr.Read()
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, fmt.Errorf("Invalid CSV near row %d", line)
		}
		get := func(i int) string {
			if i < 0 || i >= len(row) {
				return ""
			}
			return strings.TrimSpace(row[i])
		}
		id := get(ii)
		if !validAppID(id) {
			return nil, fmt.Errorf("Row %d: Invalid Steam App ID", line)
		}
		if seen[id] {
			return nil, fmt.Errorf("Row %d: Duplicate App ID %s", line, id)
		}
		seen[id] = true
		name := get(ni)
		if strings.HasPrefix(name, "'") && unsafeCSV(name[1:]) {
			name = name[1:]
		}
		if name == "" {
			name = "App " + id
		}
		my := 0
		myKnown := false
		if v := get(mi); v != "" {
			my, e = strconv.Atoi(v)
			if e != nil || my < 0 || my > 10000000 {
				return nil, fmt.Errorf("Row %d: Invalid My total", line)
			}
			myKnown = true
		}
		total := 0
		known := false
		if v := get(ti); v != "" {
			total, e = strconv.Atoi(v)
			if e != nil || total < my || total > 10000000 {
				return nil, fmt.Errorf("Row %d: Invalid Game total", line)
			}
			known = true
		}
		date := get(di)
		if date != "" {
			if _, e = time.Parse("2006-01-02", date); e != nil {
				if t, e := time.Parse(time.RFC3339, date); e == nil {
					date = timestamp(t)
				} else {
					return nil, fmt.Errorf("Row %d: Last achievement must be YYYY-MM-DD or an ISO timestamp", line)
				}
			}
		}
		rows = append(rows, ImportRow{ID: id, Name: name, Date: date, My: my, Total: total, Known: myKnown && known, MyKnown: myKnown, TotalKnown: known})
		if len(rows) > 50000 {
			return nil, errors.New("CSV exceeds 50,000 games")
		}
	}
	return rows, nil
}

func unsafeCSV(s string) bool { return len(s) > 0 && strings.ContainsRune("=+-@\t\r\n", rune(s[0])) }

func csvSafe(s string) string {
	if unsafeCSV(s) {
		return "'" + s
	}
	return s
}

func exportFilename(now time.Time, tz *time.Location) string {
	return "sat-games-" + now.In(tz).Format("20060102150405") + ".csv"
}

func exportCSV(w io.Writer, db Database, tz *time.Location) error {
	if _, e := io.WriteString(w, "\ufeff"); e != nil {
		return e
	}
	cw := csv.NewWriter(w)
	cw.UseCRLF = true
	if e := cw.Write([]string{"Game", "App ID", "My total", "Game total", "Last achievement"}); e != nil {
		return e
	}
	ids := []string{}
	for id, g := range db.Games {
		if g.Tracked && !g.Hidden {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool {
		return strings.ToLower(db.Games[ids[i]].Name) < strings.ToLower(db.Games[ids[j]].Name)
	})
	for _, id := range ids {
		g := db.Games[id]
		total := ""
		if g.HasTotal() {
			total = strconv.Itoa(g.GameTotal)
		}
		my := ""
		if g.HasUnlocked() {
			my = strconv.Itoa(g.MyTotal)
		}
		date := formatDate(g.LastAchievement, tz)
		if date == "-" {
			date = ""
		}
		if e := cw.Write([]string{csvSafe(g.Name), id, my, total, date}); e != nil {
			return e
		}
	}
	cw.Flush()
	return cw.Error()
}

func (a *App) export(w http.ResponseWriter, r *http.Request, s Session) {
	a.mu.Lock()
	defer a.mu.Unlock()
	tz, e := time.LoadLocation(a.config.TimeZone)
	if e != nil {
		tz = time.UTC
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, exportFilename(time.Now(), tz)))
	if e = exportCSV(w, a.db, tz); e != nil {
		log.Print("CSV export failed: ", e)
	}
}

func (a *App) importGames(w http.ResponseWriter, r *http.Request, s Session) {
	f, _, e := r.FormFile("csv")
	if e != nil {
		http.Error(w, "Choose a CSV file", http.StatusBadRequest)
		return
	}
	defer f.Close()
	rows, e := parseCSV(f)
	if e != nil {
		http.Error(w, e.Error(), http.StatusBadRequest)
		return
	}
	historical := r.FormValue("historical") == "1"
	updates := make(map[string]Game, len(rows))
	a.mu.Lock()
	for i, row := range rows {
		g, exists := a.db.Games[row.ID]
		g.Tracked = true
		if !exists {
			g.Discovery = "CSV import"
		}
		if !g.NameOverride && (!exists || placeholderName(g.Name, row.ID)) && !placeholderName(row.Name, row.ID) {
			g.Name = row.Name
		}
		if g.Name == "" {
			g.Name = "App " + row.ID
		}
		if !g.Known && g.LastChecked == "" {
			if !g.HasUnlocked() && row.MyKnown {
				g.MyTotal = row.My
				g.UnlockedKnown = true
			}
			if !g.HasTotal() && row.TotalKnown {
				g.GameTotal = row.Total
				g.TotalKnown = true
			}
			g.Known = g.HasUnlocked() && g.HasTotal()
			if g.Known && g.MyTotal > g.GameTotal {
				a.mu.Unlock()
				http.Error(w, fmt.Sprintf("Row %d: Merged My total exceeds Game total for App ID %s", i+2, row.ID), http.StatusBadRequest)
				return
			}
		}
		if g.LastAchievement == "" && row.MyKnown && row.My > 0 && g.MyTotal == row.My && g.HasUnlocked() {
			g.LastAchievement = row.Date
		}
		if row.Known && row.Total > 0 && row.My == row.Total {
			g.EverCompleted = true
			if g.LastCompleted == "" {
				g.LastCompleted = row.Date
			}
		}
		if historical {
			g.EverCompleted = true
		}
		if g.Complete() {
			g.EverCompleted = true
			if g.LastCompleted == "" {
				g.LastCompleted = g.LastAchievement
			}
		}
		updates[row.ID] = g
	}
	e = a.saveGamesLocked(updates)
	a.mu.Unlock()
	if e != nil {
		http.Error(w, "Could not save imported data", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/?message=Imported+%d+games", len(rows)), http.StatusSeeOther)
}
