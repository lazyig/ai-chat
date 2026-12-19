package api

import (
	"container/list"
	"math"
	"sync"
	"time"
)

// tokenBuckets is an approximate per-key rate limiter (design 1.7): one
// token bucket per key in process memory, the least recently used keys
// beyond maxKeys forgotten. Exact limits live in the database; this only
// blunts floods (two pods double it).
type tokenBuckets struct {
	mu      sync.Mutex
	rate    float64 // tokens per second
	burst   float64
	maxKeys int
	keys    map[string]*list.Element
	lru     *list.List
	now     func() time.Time
}

type bucket struct {
	key    string
	tokens float64
	at     time.Time
}

func newTokenBuckets(perPeriod int, period time.Duration, maxKeys int) *tokenBuckets {
	return &tokenBuckets{rate: float64(perPeriod) / period.Seconds(), burst: float64(perPeriod), maxKeys: maxKeys,
		keys: map[string]*list.Element{}, lru: list.New(), now: time.Now}
}

// allow takes one token for key; when none is left it reports how many
// seconds until one is.
func (t *tokenBuckets) allow(key string) (bool, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	var b *bucket
	if e, ok := t.keys[key]; ok {
		b = e.Value.(*bucket)
		t.lru.MoveToFront(e)
		b.tokens = math.Min(t.burst, b.tokens+now.Sub(b.at).Seconds()*t.rate)
		b.at = now
	} else {
		b = &bucket{key: key, tokens: t.burst, at: now}
		t.keys[key] = t.lru.PushFront(b)
		for t.lru.Len() > t.maxKeys {
			old := t.lru.Back()
			t.lru.Remove(old)
			delete(t.keys, old.Value.(*bucket).key)
		}
	}
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	return false, max(1, int(math.Ceil((1-b.tokens)/t.rate)))
}

// guestLimits are the in-app IP limits of the guest API.
type guestLimits struct {
	requests  *tokenBuckets // every /api/guest request
	exchanges *tokenBuckets // POST /session
	sessions  *tokenBuckets // new sessions
}

const limiterKeys = 10_000

func newGuestLimits(o ShareOptions) *guestLimits {
	return &guestLimits{
		requests:  newTokenBuckets(o.IPRequestsPerMinute, time.Minute, limiterKeys),
		exchanges: newTokenBuckets(o.ExchangesPerMinute, time.Minute, limiterKeys),
		sessions:  newTokenBuckets(o.SessionsPerHour, time.Hour, limiterKeys),
	}
}
