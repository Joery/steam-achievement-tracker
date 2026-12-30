package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type SteamClient struct {
	base      string
	storeBase string
	client    *http.Client
	mu        sync.Mutex
	next      time.Time
	interval  time.Duration
}

func newSteamClient() *SteamClient {
	return &SteamClient{base: "https://api.steampowered.com", storeBase: "https://store.steampowered.com", client: &http.Client{Timeout: 25 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, interval: 200 * time.Millisecond}
}

func (s *SteamClient) pace(ctx context.Context) error {
	s.mu.Lock()
	now := time.Now()
	when := s.next
	if when.Before(now) {
		when = now
	}
	s.next = when.Add(s.interval)
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Until(when)):
		return nil
	}
}

func (s *SteamClient) deferRequests(wait time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := time.Now().Add(wait); t.After(s.next) {
		s.next = t
	}
}

type steamError struct {
	Code   int
	Path   string
	Detail string
}

func (e *steamError) Error() string {
	return fmt.Sprintf("%s: Steam HTTP %d%s", e.Path, e.Code, func() string {
		if e.Detail != "" {
			return " — " + e.Detail
		}
		return ""
	}())
}

func forbidden(e error) bool {
	if e == nil {
		return false
	}
	if se, ok := e.(*steamError); ok {
		return se.Code == http.StatusForbidden || se.Code == http.StatusUnauthorized
	}
	if joined, ok := e.(interface{ Unwrap() []error }); ok {
		for _, child := range joined.Unwrap() {
			if forbidden(child) {
				return true
			}
		}
		return false
	}
	return forbidden(errors.Unwrap(e))
}

var htmlTags = regexp.MustCompile(`<[^>]*>`)
var secretPattern = regexp.MustCompile(`(?i)[a-f0-9]{32,}|(?:https?://[^\s]+)|(?:[0-9]{17})`)

func safeDetail(raw, key string) string {
	if key != "" {
		raw = strings.ReplaceAll(raw, key, "[redacted]")
	}
	raw = html.UnescapeString(htmlTags.ReplaceAllString(raw, " "))
	raw = secretPattern.ReplaceAllString(raw, "[redacted]")
	raw = strings.Join(strings.Fields(raw), " ")
	r := []rune(raw)
	if len(r) > 220 {
		raw = string(r[:220]) + "…"
	}
	return raw
}

func (s *SteamClient) get(ctx context.Context, path string, q url.Values, dst any) error {
	return s.request(ctx, http.MethodGet, path, q, dst)
}

func (s *SteamClient) request(ctx context.Context, method, path string, q url.Values, dst any) error {
	var last error
	q.Set("format", "json")
	q.Set("cachebuster", strconv.FormatInt(time.Now().UnixNano(), 10))
	address := s.base + path
	encoded := q.Encode()
	if method == http.MethodGet {
		address += "?" + encoded
	}
	for i := 0; i < 3; i++ {
		if e := s.pace(ctx); e != nil {
			return e
		}
		var body io.Reader
		if method == http.MethodPost {
			body = strings.NewReader(encoded)
		}
		req, e := http.NewRequestWithContext(ctx, method, address, body)
		if e != nil {
			return errors.New("Could not create Steam request")
		}
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "SteamAchievementTracker/"+version)
		req.Header.Set("Cache-Control", "no-cache")
		resp, e := s.client.Do(req)
		if e != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			last = errors.New("Steam request failed or timed out")
		} else {
			if resp.StatusCode == http.StatusOK {
				b, e := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
				resp.Body.Close()
				if e != nil {
					return errors.New("Could not read Steam response")
				}
				if e = json.Unmarshal(b, dst); e != nil {
					return errors.New("Steam returned invalid or unexpected JSON")
				}
				return nil
			}
			code := resp.StatusCode
			retryAfter := resp.Header.Get("Retry-After")
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
			resp.Body.Close()
			last = &steamError{Code: code, Path: path, Detail: safeDetail(string(raw), q.Get("key"))}
			if code != http.StatusTooManyRequests && code != http.StatusRequestTimeout && code < http.StatusInternalServerError {
				return last
			}
			if code == http.StatusTooManyRequests {
				wait := time.Duration(5*(i+1)) * time.Second
				if n, e := strconv.Atoi(retryAfter); e == nil && n > 0 {
					wait = min(time.Duration(n)*time.Second, 2*time.Minute)
				} else if t, e := http.ParseTime(retryAfter); e == nil && time.Until(t) > 0 {
					wait = min(time.Until(t), 2*time.Minute)
				}
				s.deferRequests(wait)
			}
		}
		if i < 2 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(i+1) * time.Second):
			}
		}
	}
	return last
}

var errNoResponse = errors.New("Response unavailable")

func (s *SteamClient) service(ctx context.Context, c Config, method string, args map[string]any, dst any) error {
	payload, e := json.Marshal(args)
	if e != nil {
		return e
	}
	var raw struct {
		Response json.RawMessage `json:"response"`
	}
	verb := http.MethodGet
	if method == "GetAchievementsProgress" {
		verb = http.MethodPost
	}
	if e = s.request(ctx, verb, "/IPlayerService/"+method+"/v1/", url.Values{"key": {c.APIKey}, "input_json": {string(payload)}}, &raw); e != nil {
		return e
	}
	if len(raw.Response) == 0 || string(raw.Response) == "null" || string(raw.Response) == "{}" {
		return fmt.Errorf("%s: %w", method, errNoResponse)
	}
	if e = json.Unmarshal(raw.Response, dst); e != nil {
		return fmt.Errorf("%s: Unsupported response format", method)
	}
	return nil
}
