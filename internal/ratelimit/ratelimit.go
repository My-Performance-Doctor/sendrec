package ratelimit

import (
	"net/http"
	"sync"
	"time"

	"github.com/sendrec/sendrec/internal/httputil"
)

// Enabled gates all rate limiting. It's a deployment-wide switch set once at
// startup (from RATE_LIMIT_ENABLED) before any request is served. Default on;
// turned off only in test/e2e stacks, where the whole suite shares one IP and
// would otherwise throttle itself.
var Enabled = true

type visitor struct {
	tokens   float64
	lastSeen time.Time
}

type Limiter struct {
	mu       sync.Mutex
	visitors map[string]*visitor
	rate     float64
	burst    float64
}

func NewLimiter(requestsPerSecond float64, burst int) *Limiter {
	l := &Limiter{
		visitors: make(map[string]*visitor),
		rate:     requestsPerSecond,
		burst:    float64(burst),
	}
	go l.cleanup()
	return l
}

func (l *Limiter) allow(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	v, exists := l.visitors[ip]
	if !exists {
		l.visitors[ip] = &visitor{tokens: l.burst - 1, lastSeen: time.Now()}
		return true
	}

	elapsed := time.Since(v.lastSeen).Seconds()
	v.lastSeen = time.Now()
	v.tokens += elapsed * l.rate
	if v.tokens > l.burst {
		v.tokens = l.burst
	}

	if v.tokens < 1 {
		return false
	}

	v.tokens--
	return true
}

// Allow spends one token from key's bucket, creating the bucket on first use, and
// reports whether there was one to spend. It is the bucket Middleware uses, keyed
// by the caller instead of by client address.
func (l *Limiter) Allow(key string) bool { return l.allow(key) }

// Exhausted reports whether key's bucket holds less than one token. It spends
// nothing, changes no bucket and creates none: a key never seen has a full bucket.
func (l *Limiter) Exhausted(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	v, exists := l.visitors[key]
	if !exists {
		return false
	}
	return min(v.tokens+time.Since(v.lastSeen).Seconds()*l.rate, l.burst) < 1
}

func (l *Limiter) cleanup() {
	for {
		time.Sleep(5 * time.Minute)
		l.mu.Lock()
		for ip, v := range l.visitors {
			if time.Since(v.lastSeen) > 10*time.Minute {
				delete(l.visitors, ip)
			}
		}
		l.mu.Unlock()
	}
}

func (l *Limiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !Enabled {
			next.ServeHTTP(w, r)
			return
		}
		if !l.allow(httputil.ClientIP(r)) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "10")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"too many requests"}`))
			return
		}

		next.ServeHTTP(w, r)
	})
}
