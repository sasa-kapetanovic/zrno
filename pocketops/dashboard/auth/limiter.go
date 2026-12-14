package auth

import (
	"sync"
	"time"
)

// limiter slows password guessing. Per address: 5 wrong passwords within
// 15 minutes lock it for a minute, doubling with each further miss up to
// 15 minutes; a right password clears it. Across all addresses: more than
// 30 misses in a minute pause every password check for a minute (someone
// on the network could change address to dodge the per-address lock).
// Logged-in sessions are never affected.
type limiter struct {
	mu     sync.Mutex
	now    func() time.Time
	ips    map[string]*strikes
	recent []time.Time // misses from anyone, last minute
	pause  time.Time   // global pause until
}

type strikes struct {
	n     int
	first time.Time
	until time.Time
}

const (
	freeMisses  = 5
	missWindow  = 15 * time.Minute
	firstLock   = time.Minute
	maxLock     = 15 * time.Minute
	globalMax   = 30
	globalPause = time.Minute
)

func newLimiter() *limiter {
	return &limiter{now: time.Now, ips: map[string]*strikes{}}
}

// blocked says how long ip must wait before its password is checked.
func (l *limiter) blocked(ip string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	wait := l.pause.Sub(now)
	if s := l.ips[ip]; s != nil {
		wait = max(wait, s.until.Sub(now))
	}
	return max(wait, 0)
}

func (l *limiter) failure(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	s := l.ips[ip]
	if s == nil || now.Sub(s.first) > missWindow && now.After(s.until) {
		s = &strikes{first: now}
		l.ips[ip] = s
	}
	s.n++
	if s.n >= freeMisses {
		lock := firstLock << min(s.n-freeMisses, 4) // 1, 2, 4, 8, 16 min; no overflow
		lock = min(lock, maxLock)
		s.until = now.Add(lock)
	}

	keep := l.recent[:0]
	for _, t := range l.recent {
		if now.Sub(t) < time.Minute {
			keep = append(keep, t)
		}
	}
	l.recent = append(keep, now)
	if len(l.recent) > globalMax {
		l.pause = now.Add(globalPause)
	}
	if len(l.ips) > 1000 { // forget old addresses
		for k, v := range l.ips {
			if now.Sub(v.first) > missWindow && now.After(v.until) {
				delete(l.ips, k)
			}
		}
	}
}

func (l *limiter) success(ip string) {
	l.mu.Lock()
	delete(l.ips, ip)
	l.mu.Unlock()
}
