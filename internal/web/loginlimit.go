package web

import (
	"strings"
	"sync"
	"time"
)

// Login throttling. Each attempt costs a PBKDF2 run (210k iterations, tens of
// milliseconds of CPU), so unbounded parallel POSTs to /login would both
// guess passwords and saturate the hub. The hub sits behind a proxy and does
// not know the client's address, so the limits are on the account and on the
// whole: at most loginHashers verifications at a time, and an account that
// failed loginMaxFails times within loginWindow is refused until the window
// passes — a guesser then gets a handful of tries per quarter-hour.
const (
	loginHashers  = 2
	loginMaxFails = 10
	loginWindow   = 15 * time.Minute
	loginMaxBody  = 4 << 10
	loginMaxName  = 64 // longer names count as their first 64 bytes
)

type loginLimiter struct {
	hash    chan struct{}
	mu      sync.Mutex
	fails   map[string][]time.Time // per account key, within the window
	refused map[string]bool        // a refusal of this account was already logged
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{hash: make(chan struct{}, loginHashers), fails: map[string][]time.Time{},
		refused: map[string]bool{}}
}

func loginKey(user string) string {
	k := strings.ToLower(user)
	if len(k) > loginMaxName {
		k = k[:loginMaxName]
	}
	return k
}

// blocked reports how long the account stays refused, 0 if it may try, and
// whether this is the first refusal of the block — the one worth logging.
func (l *loginLimiter) blocked(user string, now time.Time) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	k := loginKey(user)
	f := l.recent(k, now)
	if len(f) < loginMaxFails {
		return 0, false
	}
	first := !l.refused[k]
	l.refused[k] = true
	return f[0].Add(loginWindow).Sub(now), first
}

func (l *loginLimiter) failed(user string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	k := loginKey(user)
	l.fails[k] = append(l.recent(k, now), now)
	if len(l.fails) > 10000 { // names an attacker makes up: drop the stale ones
		for k := range l.fails {
			if len(l.recent(k, now)) == 0 {
				delete(l.fails, k)
			}
		}
	}
}

func (l *loginLimiter) succeeded(user string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.fails, loginKey(user))
	delete(l.refused, loginKey(user))
}

// recent keeps the failures still inside the window; callers hold mu.
func (l *loginLimiter) recent(k string, now time.Time) []time.Time {
	f := l.fails[k]
	i := 0
	for i < len(f) && now.Sub(f[i]) > loginWindow {
		i++
	}
	f = f[i:]
	if len(f) == 0 {
		delete(l.fails, k)
		delete(l.refused, k)
		return nil
	}
	l.fails[k] = f
	return f
}
