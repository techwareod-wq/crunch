package aisearch

import (
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	apperrors "github.com/atharva-ng/crunch/internal/errors"
	"github.com/atharva-ng/crunch/internal/middleware"
	"github.com/atharva-ng/crunch/internal/models"
	"github.com/atharva-ng/crunch/internal/ratelimit"
	"github.com/atharva-ng/crunch/internal/util/log"
)

// Limits on POST /v1/public/search/ai (each call can spend LLM tokens), in
// memory, per instance. Staff are exempt.
//
// Signed-in visitors, keyed by Clerk user id:
//
//	AISEARCH_USER_PER_MIN         requests per minute (default 10; also the burst)
//	AISEARCH_USER_PER_DAY         requests per rolling 24 hours (default 30)
//
// Anonymous visitors, keyed by client IP (ratelimit.Resolver: the frontend
// proxy's X-WH-Client-IP when it sends PROXY_SHARED_SECRET, else
// CF-Connecting-IP / X-Forwarded-For only with TRUST_PROXY_HEADERS, else the
// connection address):
//
//	AISEARCH_ANON_PER_WINDOW      requests per window (default 5; also the burst)
//	AISEARCH_ANON_WINDOW_MIN      window length in minutes (default 10)
//	AISEARCH_ANON_PER_DAY         requests per rolling 24 hours per IP (default 20)
//	AISEARCH_ANON_GLOBAL_PER_DAY  all anonymous requests together per calendar
//	                              day, IST (default 500). Past it the request is
//	                              refused before any LLM call ("ai_busy").

const (
	defaultUserPerMin       = 10
	defaultUserPerDay       = 30
	defaultAnonPerWindow    = 5
	defaultAnonWindowMin    = 10
	defaultAnonPerDay       = 20
	defaultAnonGlobalPerDay = 500

	day = 24 * time.Hour
	// sweepEvery is how often finished windows are dropped; maxClients bounds
	// memory per map (new clients are refused past it until a sweep frees room).
	sweepEvery = time.Minute
	maxClients = 100_000
)

// ist is the zone of the global cap's calendar day (fixed offset: no tzdata).
var ist = time.FixedZone("IST", 5*3600+1800)

// Error codes, so the frontend can show the right message.
const (
	codeMinuteLimit = "ai_rate_limited"
	codeDailyLimit  = "ai_daily_limit"
	codeBusy        = "ai_busy"
)

// quota is one client's budget: a token bucket of burst refilled over
// window, plus a count per rolling 24 hours.
type quota struct {
	burst  int
	window time.Duration
	perDay int
}

func (q quota) ratePerSec() float64 { return float64(q.burst) / q.window.Seconds() }

type usage struct {
	tokens   float64
	last     time.Time
	dayStart time.Time
	dayCount int
}

type limitSettings struct {
	user, anon       quota
	anonGlobalPerDay int
}

type limiter struct {
	settings limitSettings
	key      ratelimit.KeyFunc // anonymous bucket key (client IP)
	now      func() time.Time

	mu        sync.Mutex
	users     map[string]*usage
	ips       map[string]*usage
	globalDay time.Time // start (IST midnight) of the global counter's day
	global    int       // anonymous requests served in globalDay
	lastSweep time.Time
}

func newLimiter(s limitSettings, key ratelimit.KeyFunc) *limiter {
	return &limiter{settings: s, key: key, now: time.Now,
		users: map[string]*usage{}, ips: map[string]*usage{}}
}

// settingsFromEnv reads the AISEARCH_USER_* / AISEARCH_ANON_* variables;
// unset or invalid uses the default.
func settingsFromEnv() limitSettings {
	userPerMin := envPositiveInt("AISEARCH_USER_PER_MIN", defaultUserPerMin)
	anonWindow := envPositiveInt("AISEARCH_ANON_WINDOW_MIN", defaultAnonWindowMin)
	return limitSettings{
		user: quota{burst: userPerMin, window: time.Minute, perDay: envPositiveInt("AISEARCH_USER_PER_DAY", defaultUserPerDay)},
		anon: quota{burst: envPositiveInt("AISEARCH_ANON_PER_WINDOW", defaultAnonPerWindow),
			window: time.Duration(anonWindow) * time.Minute,
			perDay: envPositiveInt("AISEARCH_ANON_PER_DAY", defaultAnonPerDay)},
		anonGlobalPerDay: envPositiveInt("AISEARCH_ANON_GLOBAL_PER_DAY", defaultAnonGlobalPerDay),
	}
}

func limiterFromEnv(res ratelimit.Resolver) *limiter {
	return newLimiter(settingsFromEnv(), res.Key)
}

func envPositiveInt(name string, def int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		log.Warn("aisearch: ignoring invalid limit setting", "name", name, "value", raw)
		return def
	}
	return n
}

// allowUser counts one request for a signed-in user. When refused it
// returns the wait and the error code.
func (l *limiter) allowUser(id string) (bool, time.Duration, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.begin()
	u, ok := l.get(l.users, id, l.settings.user, now)
	if !ok {
		return false, time.Minute, codeMinuteLimit
	}
	if ok, wait, code := check(u, l.settings.user, now); !ok {
		return false, wait, code
	}
	take(u)
	return true, 0, ""
}

// allowAnon counts one anonymous request from ip against its own quota and
// the global daily cap. A refusal spends neither.
func (l *limiter) allowAnon(ip string) (bool, time.Duration, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.begin()
	u, ok := l.get(l.ips, ip, l.settings.anon, now)
	if !ok {
		return false, time.Minute, codeMinuteLimit
	}
	if ok, wait, code := check(u, l.settings.anon, now); !ok {
		return false, wait, code
	}
	if start := istDayStart(now); !start.Equal(l.globalDay) {
		l.globalDay, l.global = start, 0
	}
	if l.global >= l.settings.anonGlobalPerDay {
		return false, l.globalDay.AddDate(0, 0, 1).Sub(now), codeBusy
	}
	take(u)
	l.global++
	return true, 0, ""
}

// begin returns now, sweeping when due. Called with mu held.
func (l *limiter) begin() time.Time {
	now := l.now()
	if now.Sub(l.lastSweep) >= sweepEvery {
		l.sweep(now)
	}
	return now
}

// get returns key's usage in m, creating it; false when m is full.
func (l *limiter) get(m map[string]*usage, key string, q quota, now time.Time) (*usage, bool) {
	if u, ok := m[key]; ok {
		return u, true
	}
	if len(m) >= maxClients {
		l.sweep(now)
	}
	if len(m) >= maxClients {
		return nil, false
	}
	u := &usage{tokens: float64(q.burst), last: now, dayStart: now}
	m[key] = u
	return u, true
}

// check refills u and reports whether one more request fits q.
func check(u *usage, q quota, now time.Time) (bool, time.Duration, string) {
	if now.Sub(u.dayStart) >= day {
		u.dayStart, u.dayCount = now, 0
	}
	rate := q.ratePerSec()
	u.tokens = math.Min(float64(q.burst), u.tokens+now.Sub(u.last).Seconds()*rate)
	u.last = now
	switch {
	case u.dayCount >= q.perDay:
		return false, u.dayStart.Add(day).Sub(now), codeDailyLimit
	case u.tokens < 1:
		return false, time.Duration((1 - u.tokens) / rate * float64(time.Second)), codeMinuteLimit
	}
	return true, 0, ""
}

func take(u *usage) {
	u.tokens--
	u.dayCount++
}

func istDayStart(t time.Time) time.Time {
	t = t.In(ist)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, ist)
}

// sweep drops clients whose day window ended and whose bucket refilled: they
// are identical to a new client.
func (l *limiter) sweep(now time.Time) {
	l.lastSweep = now
	for _, m := range []struct {
		m map[string]*usage
		q quota
	}{{l.users, l.settings.user}, {l.ips, l.settings.anon}} {
		for k, u := range m.m {
			if now.Sub(u.dayStart) >= day && now.Sub(u.last) >= m.q.window {
				delete(m.m, k)
			}
		}
	}
}

func (l *limiter) size() (users, ips int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.users), len(l.ips)
}

// isStaff matches viewerOf: any role other than a visitor.
func isStaff(u *models.User) bool { return u.Role != "" && u.Role != models.RoleUser }

// userKey is the Clerk user id (the Mongo id when it is missing).
func userKey(u *models.User) string {
	if u.ClerkID != "" {
		return u.ClerkID
	}
	return u.ID.Hex()
}

var limitMessages = map[string]string{
	codeMinuteLimit: "You're searching quickly. Please wait a moment and try again.",
	codeDailyLimit:  "You've reached today's AI search limit. Try again later or use the filters.",
	codeBusy:        "AI search is busy right now. Please use the filters, or sign in to keep using AI search.",
}

// middleware answers 429 with Retry-After once the caller's limit is hit.
// Chain it inside the optional JWT and the query check (so a rejected query
// doesn't spend quota). Signed-in visitors use their user quota; anonymous
// ones their IP quota and the global cap; staff are exempt.
func (l *limiter) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var (
			ok   bool
			wait time.Duration
			code string
		)
		switch u := middleware.GetOptionalUserFromContext(r); {
		case u != nil && isStaff(u):
			ok = true
		case u != nil:
			ok, wait, code = l.allowUser(userKey(u))
		default:
			ok, wait, code = l.allowAnon(l.key(r))
		}
		if !ok {
			w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(wait.Seconds())))))
			middleware.SendJSONError(w, r, &apperrors.Error{Code: http.StatusTooManyRequests,
				Message: limitMessages[code], ErrCode: code})
			return
		}
		next.ServeHTTP(w, r)
	})
}
