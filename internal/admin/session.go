package admin

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"sync"
	"time"
)

const (
	sessionCookieName = "webhook_admin_session"
	sessionTTL        = 12 * time.Hour
	loginWindow       = time.Minute
	loginMaxFailures  = 5
)

type session struct {
	Username  string
	CreatedAt time.Time
	CSRFToken string
}

type sessionStore struct {
	mu       sync.Mutex
	sessions map[string]session
	ttl      time.Duration
	now      func() time.Time
}

func newSessionStore(ttl time.Duration, now func() time.Time) *sessionStore {
	if ttl <= 0 {
		ttl = sessionTTL
	}
	if now == nil {
		now = time.Now
	}
	return &sessionStore{sessions: map[string]session{}, ttl: ttl, now: now}
}

func randomToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func (s *sessionStore) cleanupLocked() {
	now := s.now()
	for token, sess := range s.sessions {
		if now.Sub(sess.CreatedAt) >= s.ttl {
			delete(s.sessions, token)
		}
	}
}

func (s *sessionStore) create(username string) (string, session, error) {
	token, err := randomToken()
	if err != nil {
		return "", session{}, err
	}
	csrf, err := randomToken()
	if err != nil {
		return "", session{}, err
	}
	sess := session{Username: username, CreatedAt: s.now(), CSRFToken: csrf}
	s.mu.Lock()
	s.cleanupLocked()
	s.sessions[token] = sess
	s.mu.Unlock()
	return token, sess, nil
}

func (s *sessionStore) get(token string) (session, bool) {
	if token == "" {
		return session{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[token]
	if !ok {
		return session{}, false
	}
	if s.now().Sub(sess.CreatedAt) >= s.ttl {
		delete(s.sessions, token)
		return session{}, false
	}
	return sess, true
}

func (s *sessionStore) delete(token string) {
	s.mu.Lock()
	delete(s.sessions, token)
	s.mu.Unlock()
}

func secureEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

type loginRateLimiter struct {
	mu        sync.Mutex
	failures  map[string][]time.Time
	now       func() time.Time
	window    time.Duration
	limit     int
	lastSweep time.Time
}

func newLoginRateLimiter(limit int, window time.Duration, now func() time.Time) *loginRateLimiter {
	if limit <= 0 {
		limit = loginMaxFailures
	}
	if window <= 0 {
		window = loginWindow
	}
	if now == nil {
		now = time.Now
	}
	return &loginRateLimiter{
		failures:  map[string][]time.Time{},
		now:       now,
		window:    window,
		limit:     limit,
		lastSweep: now(),
	}
}

func pruneAttempts(attempts []time.Time, cutoff time.Time) []time.Time {
	kept := attempts[:0]
	for _, at := range attempts {
		if at.After(cutoff) {
			kept = append(kept, at)
		}
	}
	return kept
}

func (l *loginRateLimiter) sweepLocked(now time.Time) {
	cutoff := now.Add(-l.window)
	for ip, attempts := range l.failures {
		kept := pruneAttempts(attempts, cutoff)
		if len(kept) == 0 {
			delete(l.failures, ip)
			continue
		}
		l.failures[ip] = kept
	}
	l.lastSweep = now
}

// TryAcquire атомарно проверяет лимит и резервирует попытку для IP.
// При успешном входе вызывается Reset, сбрасывающий зарезервированные попытки.
func (l *loginRateLimiter) TryAcquire(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if l.lastSweep.IsZero() || now.Before(l.lastSweep) || now.Sub(l.lastSweep) >= l.window {
		l.sweepLocked(now)
	}
	attempts := pruneAttempts(l.failures[ip], now.Add(-l.window))
	if len(attempts) == 0 {
		delete(l.failures, ip)
		attempts = nil
	} else {
		l.failures[ip] = attempts
	}
	if len(attempts) >= l.limit {
		return false
	}
	l.failures[ip] = append(attempts, now)
	return true
}

func (l *loginRateLimiter) Reset(ip string) {
	l.mu.Lock()
	delete(l.failures, ip)
	l.mu.Unlock()
}
