package aisearch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/atharva-ng/crunch/internal/middleware"
	"github.com/atharva-ng/crunch/internal/models"
	"github.com/atharva-ng/crunch/internal/ratelimit"
	"github.com/atharva-ng/crunch/internal/services/aiSearchService"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }

func defaultSettings() limitSettings {
	return limitSettings{
		user:             quota{burst: defaultUserPerMin, window: time.Minute, perDay: defaultUserPerDay},
		anon:             quota{burst: defaultAnonPerWindow, window: defaultAnonWindowMin * time.Minute, perDay: defaultAnonPerDay},
		anonGlobalPerDay: defaultAnonGlobalPerDay,
	}
}

const testSecret = "0123456789abcdef0123456789abcdef"

// testLimiter starts at 09:00 IST, keyed like production with a proxy secret.
func testLimiter(s limitSettings) (*limiter, *clock) {
	c := &clock{t: time.Date(2026, 1, 1, 9, 0, 0, 0, ist)}
	l := newLimiter(s, ratelimit.Resolver{ProxySecret: testSecret}.Key)
	l.now = c.now
	return l, c
}

func TestUserLimiterMinute(t *testing.T) {
	l, c := testLimiter(defaultSettings())
	for i := range 10 {
		if ok, _, _ := l.allowUser("user_a"); !ok {
			t.Fatalf("request %d refused", i+1)
		}
	}
	ok, wait, code := l.allowUser("user_a")
	if ok || code != codeMinuteLimit || wait <= 0 || wait > 6*time.Second {
		t.Fatalf("11th: ok=%t wait=%v code=%q", ok, wait, code)
	}
	if ok, _, _ := l.allowUser("user_b"); !ok {
		t.Error("another user has their own limit")
	}
	c.add(wait)
	if ok, _, _ := l.allowUser("user_a"); !ok {
		t.Error("served again after Retry-After")
	}
}

func TestUserLimiterDay(t *testing.T) {
	l, c := testLimiter(defaultSettings())
	served := 0
	for range 10 { // 10 per minute over 10 minutes
		for range 10 {
			if ok, _, _ := l.allowUser("u"); ok {
				served++
			}
		}
		c.add(time.Minute)
	}
	if served != 30 {
		t.Fatalf("served %d in the day, want 30", served)
	}
	ok, wait, code := l.allowUser("u")
	if ok || code != codeDailyLimit || wait <= 0 || wait > day {
		t.Fatalf("over the day: ok=%t wait=%v code=%q", ok, wait, code)
	}
	c.add(wait)
	if ok, _, _ := l.allowUser("u"); !ok {
		t.Error("a new day window serves again")
	}
}

func TestAnonWindow(t *testing.T) {
	l, c := testLimiter(defaultSettings())
	for i := range 5 {
		if ok, _, _ := l.allowAnon("1.2.3.4"); !ok {
			t.Fatalf("request %d refused", i+1)
		}
	}
	ok, wait, code := l.allowAnon("1.2.3.4")
	if ok || code != codeMinuteLimit || wait != 2*time.Minute {
		t.Fatalf("6th: ok=%t wait=%v code=%q (want 2m: 5 per 10 min)", ok, wait, code)
	}
	if ok, _, _ := l.allowAnon("5.6.7.8"); !ok {
		t.Error("another IP has its own limit")
	}
	c.add(time.Minute)
	if ok, _, _ := l.allowAnon("1.2.3.4"); ok {
		t.Error("served before a token refilled")
	}
	c.add(time.Minute)
	if ok, _, _ := l.allowAnon("1.2.3.4"); !ok {
		t.Error("served again after Retry-After")
	}
	if _, ips := l.size(); ips != 2 {
		t.Errorf("tracked %d IPs, want 2", ips)
	}
}

func TestAnonDay(t *testing.T) {
	l, c := testLimiter(defaultSettings())
	served := 0
	for range 30 { // a full bucket every 10 minutes for 5 hours
		for range 5 {
			if ok, _, _ := l.allowAnon("1.2.3.4"); ok {
				served++
			}
		}
		c.add(10 * time.Minute)
	}
	if served != 20 {
		t.Fatalf("served %d in the day, want 20", served)
	}
	ok, wait, code := l.allowAnon("1.2.3.4")
	if ok || code != codeDailyLimit || wait <= 0 || wait > day {
		t.Fatalf("over the day: ok=%t wait=%v code=%q", ok, wait, code)
	}
	c.add(wait)
	if ok, _, _ := l.allowAnon("1.2.3.4"); !ok {
		t.Error("a new day window serves again")
	}
}

func TestAnonGlobalCap(t *testing.T) {
	s := defaultSettings()
	s.anonGlobalPerDay = 12
	l, c := testLimiter(s)
	ip := func(i int) string { return "10.0." + strconv.Itoa(i/250) + "." + strconv.Itoa(i%250) }
	// IP 0 hits its own limit first: those refusals must not count globally.
	for range 8 {
		l.allowAnon(ip(0))
	}
	for i := 1; i <= 7; i++ {
		if ok, _, code := l.allowAnon(ip(i)); !ok {
			t.Fatalf("ip %d refused (%s) before the cap", i, code)
		}
	}
	if l.global != 12 {
		t.Fatalf("global = %d, want 12 (5 + 7; per-IP refusals not counted)", l.global)
	}
	ok, wait, code := l.allowAnon(ip(100))
	if ok || code != codeBusy {
		t.Fatalf("past the cap: ok=%t code=%q", ok, code)
	}
	if want := 15 * time.Hour; wait != want { // 09:00 IST → midnight IST
		t.Errorf("Retry-After %v, want %v", wait, want)
	}
	// The busy refusal spent none of the new IP's quota.
	if u := l.ips[ip(100)]; u == nil || u.dayCount != 0 || u.tokens != 5 {
		t.Errorf("busy refusal spent IP quota: %+v", u)
	}
	// Signed-in users are not subject to the anonymous cap.
	if ok, _, _ := l.allowUser("user_a"); !ok {
		t.Error("signed-in user refused by the anonymous cap")
	}
	// Midnight IST resets the cap.
	c.add(wait)
	if ok, _, _ := l.allowAnon(ip(100)); !ok {
		t.Error("cap did not reset at midnight IST")
	}
}

func TestLimiterSweep(t *testing.T) {
	l, c := testLimiter(defaultSettings())
	for i := range 500 {
		l.allowUser("u" + strconv.Itoa(i))
		l.allowAnon("10.1." + strconv.Itoa(i/250) + "." + strconv.Itoa(i%250))
	}
	c.add(day)
	l.allowUser("fresh")
	if users, ips := l.size(); users != 1 || ips != 0 {
		t.Errorf("after a day %d users / %d IPs remain, want 1 / 0", users, ips)
	}
}

type envelope struct {
	Success bool   `json:"success"`
	Error   string `json:"error"`
	Code    string `json:"code"`
}

func TestLimiterMiddleware(t *testing.T) {
	s := defaultSettings()
	s.user.burst = 2
	s.anon.burst = 2
	s.anonGlobalPerDay = 3
	l, _ := testLimiter(s)
	reached := 0
	h := l.middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached++
		w.WriteHeader(http.StatusOK)
	}))
	call := func(u *models.User, mutate func(*http.Request)) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/v1/public/search/ai", nil)
		r.RemoteAddr = "203.0.113.9:5555" // the proxy's address
		if u != nil {
			r = r.WithContext(context.WithValue(r.Context(), middleware.UserContextKey, u))
		}
		if mutate != nil {
			mutate(r)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	viaProxy := func(ip string) func(*http.Request) {
		return func(r *http.Request) {
			r.Header.Set(ratelimit.HeaderProxySecret, testSecret)
			r.Header.Set(ratelimit.HeaderClientIP, ip)
		}
	}
	decode := func(rec *httptest.ResponseRecorder) envelope {
		var env envelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("body %q: %v", rec.Body.String(), err)
		}
		return env
	}

	// Anonymous visitors behind the proxy get one bucket each.
	for range 2 {
		if rec := call(nil, viaProxy("198.51.100.1")); rec.Code != http.StatusOK {
			t.Fatalf("visitor 1 within limit: %d", rec.Code)
		}
	}
	rec := call(nil, viaProxy("198.51.100.1"))
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "300" {
		t.Fatalf("visitor 1 over limit: %d Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	if env := decode(rec); env.Success || env.Code != codeMinuteLimit || env.Error == "" {
		t.Errorf("envelope = %+v", env)
	}

	// A spoofed X-Forwarded-For (no trusted proxy) is ignored: the caller is
	// the connection address, a separate bucket from visitor 1.
	if rec := call(nil, func(r *http.Request) { r.Header.Set("X-Forwarded-For", "198.51.100.1") }); rec.Code != http.StatusOK {
		t.Fatalf("direct caller: %d", rec.Code)
	}
	if _, ok := l.ips["203.0.113.9"]; !ok {
		t.Errorf("direct caller keyed by connection address; buckets: %v", keys(l.ips))
	}
	// A wrong secret doesn't make X-WH-Client-IP trusted either.
	call(nil, func(r *http.Request) {
		r.Header.Set(ratelimit.HeaderProxySecret, "wrong")
		r.Header.Set(ratelimit.HeaderClientIP, "198.51.100.77")
	})
	if _, ok := l.ips["198.51.100.77"]; ok {
		t.Error("client IP trusted without the proxy secret")
	}

	// Global cap (3) is now spent: a fresh visitor gets ai_busy.
	reachedBefore := reached
	rec = call(nil, viaProxy("198.51.100.2"))
	if rec.Code != http.StatusTooManyRequests || decode(rec).Code != codeBusy {
		t.Fatalf("past global cap: %d %s", rec.Code, rec.Body.String())
	}
	if reached != reachedBefore {
		t.Error("handler (LLM) reached past the global cap")
	}

	// Signed-in visitors use their user quota, not the IP or global cap.
	visitor := &models.User{ClerkID: "user_visitor", Role: models.RoleUser}
	for range 2 {
		if rec := call(visitor, viaProxy("198.51.100.1")); rec.Code != http.StatusOK {
			t.Fatalf("signed-in within limit: %d", rec.Code)
		}
	}
	if rec := call(visitor, nil); rec.Code != http.StatusTooManyRequests || decode(rec).Code != codeMinuteLimit {
		t.Fatalf("signed-in over limit: %d", rec.Code)
	}

	// Staff are exempt and untracked.
	for _, staff := range []*models.User{{ClerkID: "user_admin", Role: models.RoleAdmin}, {ClerkID: "user_su", Role: models.RoleSuperuser}} {
		for range 5 {
			if rec := call(staff, nil); rec.Code != http.StatusOK {
				t.Errorf("staff %s limited: %d", staff.Role, rec.Code)
			}
		}
	}
	if users, _ := l.size(); users != 1 {
		t.Errorf("staff must not be tracked: %d users", users)
	}
}

func keys(m map[string]*usage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestSettingsFromEnv(t *testing.T) {
	if got := settingsFromEnv(); got != defaultSettings() {
		t.Errorf("defaults: %+v", got)
	}
	t.Setenv("AISEARCH_USER_PER_MIN", "3")
	t.Setenv("AISEARCH_USER_PER_DAY", "40")
	t.Setenv("AISEARCH_ANON_PER_WINDOW", "7")
	t.Setenv("AISEARCH_ANON_WINDOW_MIN", "15")
	t.Setenv("AISEARCH_ANON_PER_DAY", "25")
	t.Setenv("AISEARCH_ANON_GLOBAL_PER_DAY", "900")
	want := limitSettings{
		user:             quota{burst: 3, window: time.Minute, perDay: 40},
		anon:             quota{burst: 7, window: 15 * time.Minute, perDay: 25},
		anonGlobalPerDay: 900,
	}
	if got := settingsFromEnv(); got != want {
		t.Errorf("env: %+v, want %+v", got, want)
	}
	for _, name := range []string{"AISEARCH_USER_PER_MIN", "AISEARCH_USER_PER_DAY", "AISEARCH_ANON_PER_WINDOW",
		"AISEARCH_ANON_WINDOW_MIN", "AISEARCH_ANON_PER_DAY", "AISEARCH_ANON_GLOBAL_PER_DAY"} {
		t.Setenv(name, "0")
	}
	t.Setenv("AISEARCH_USER_PER_DAY", "many")
	if got := settingsFromEnv(); got != defaultSettings() {
		t.Errorf("invalid values fall back: %+v", got)
	}
}

func TestCheckQuery(t *testing.T) {
	reached := false
	h := checkQuery(defaultMaxQueryChars)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	}))
	call := func(q string) (*httptest.ResponseRecorder, bool) {
		reached = false
		r := httptest.NewRequest(http.MethodPost, "/v1/public/search/ai", nil)
		r = r.WithContext(context.WithValue(r.Context(), middleware.DeserializerContextKey, aiSearchService.Request{Q: q}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec, reached
	}
	cases := []struct {
		name string
		q    string
		code int
		err  string
	}{
		{"200 chars", strings.Repeat("a", 200), http.StatusOK, ""},
		{"201 chars", strings.Repeat("a", 201), http.StatusBadRequest, codeQueryTooLong},
		{"200 runes, multibyte", strings.Repeat("गो", 100), http.StatusOK, ""},
		{"escaped ampersand counts once", strings.Repeat("&amp;", 200), http.StatusOK, ""},
		{"padding whitespace ignored", "  " + strings.Repeat("a", 200) + "   \n", http.StatusOK, ""},
		{"empty", "   ", http.StatusBadRequest, "invalid"},
	}
	for _, tc := range cases {
		rec, ok := call(tc.q)
		if rec.Code != tc.code || ok != (tc.code == http.StatusOK) {
			t.Errorf("%s: status %d reached=%t", tc.name, rec.Code, ok)
			continue
		}
		if tc.err != "" {
			var env envelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Code != tc.err {
				t.Errorf("%s: body %s", tc.name, rec.Body.String())
			}
		}
	}

	// No deserialized body is a 400 too.
	r := httptest.NewRequest(http.MethodPost, "/v1/public/search/ai", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("no body: %d", rec.Code)
	}
}

// A rejected query is checked before the limiter, so it spends no quota.
func TestRejectedQuerySpendsNoQuota(t *testing.T) {
	l, _ := testLimiter(defaultSettings())
	h := checkQuery(defaultMaxQueryChars)(l.middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})))
	for range 10 {
		r := httptest.NewRequest(http.MethodPost, "/v1/public/search/ai", nil)
		r = r.WithContext(context.WithValue(r.Context(), middleware.DeserializerContextKey,
			aiSearchService.Request{Q: strings.Repeat("x", 500)}))
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	if _, ips := l.size(); ips != 0 || l.global != 0 {
		t.Errorf("rejected queries spent quota: %d IPs, global %d", ips, l.global)
	}
}
