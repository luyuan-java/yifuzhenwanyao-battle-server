package httpapi

import (
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

type tokenBucket struct {
	tokens   float64
	lastTime time.Time
}

// GuardLimiter 为战斗服提供 IP/账号令牌桶限流与单 IP 最大 WebSocket 并发连接数硬限制。
type GuardLimiter struct {
	mu           sync.Mutex
	rps          float64
	burst        float64
	maxWSPerIP   int
	buckets      map[string]*tokenBucket
	wsConnsPerIP map[string]int
}

func NewGuardLimiter(rps, burst float64, maxWSPerIP int) *GuardLimiter {
	if rps <= 0 {
		rps = 60
	}
	if burst < 1 {
		burst = 120
	}
	if maxWSPerIP <= 0 {
		maxWSPerIP = 32
	}
	return &GuardLimiter{
		rps:          rps,
		burst:        burst,
		maxWSPerIP:   maxWSPerIP,
		buckets:      make(map[string]*tokenBucket),
		wsConnsPerIP: make(map[string]int),
	}
}

func NewGuardLimiterFromEnv() *GuardLimiter {
	rps := envFloat("YIFU_BATTLE_RATE_RPS", 80)
	burst := envFloat("YIFU_BATTLE_RATE_BURST", 160)
	maxWS := envInt("YIFU_WS_MAX_CONNS_PER_IP", 32)
	return NewGuardLimiter(rps, burst, maxWS)
}

func (g *GuardLimiter) Allow(key string, now time.Time) bool {
	if g == nil || key == "" {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.buckets) > 4096 {
		cutoff := now.Add(-5 * time.Minute)
		for k, b := range g.buckets {
			if b.lastTime.Before(cutoff) {
				delete(g.buckets, k)
			}
		}
	}
	b, ok := g.buckets[key]
	if !ok {
		b = &tokenBucket{tokens: g.burst, lastTime: now}
		g.buckets[key] = b
	}
	elapsed := now.Sub(b.lastTime).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * g.rps
		if b.tokens > g.burst {
			b.tokens = g.burst
		}
		b.lastTime = now
	}
	if b.tokens < 1.0 {
		return false
	}
	b.tokens -= 1.0
	return true
}

func (g *GuardLimiter) AcquireWS(ip string) bool {
	if g == nil || ip == "" {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.wsConnsPerIP[ip] >= g.maxWSPerIP {
		return false
	}
	g.wsConnsPerIP[ip]++
	return true
}

func (g *GuardLimiter) ReleaseWS(ip string) {
	if g == nil || ip == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.wsConnsPerIP[ip] <= 1 {
		delete(g.wsConnsPerIP, ip)
	} else {
		g.wsConnsPerIP[ip]--
	}
}

func (g *GuardLimiter) ActiveWSCount(ip string) int {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.wsConnsPerIP[ip]
}

func clientIP(r *http.Request) string {
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		parts := strings.Split(xff, ",")
		if first := strings.TrimSpace(parts[0]); first != "" {
			return first
		}
	}
	if xr := strings.TrimSpace(r.Header.Get("X-Real-IP")); xr != "" {
		return xr
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func envInt(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}

func envFloat(key string, fallback float64) float64 {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
			return f
		}
	}
	return fallback
}
