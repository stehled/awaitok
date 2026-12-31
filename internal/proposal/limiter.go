package proposal

import (
	"awaitok/internal/catalog"
	"sync"
)

// limiter bounds concurrent work overall and for each principal, so that one
// principal cannot take all the capacity it shares with others.
type limiter struct {
	mu         sync.Mutex
	total      int
	perUser    int
	count      int
	principals map[catalog.Principal]int
}

func newLimiter(total, perUser int) *limiter {
	return &limiter{total: total, perUser: perUser, principals: map[catalog.Principal]int{}}
}

func (l *limiter) acquire(p catalog.Principal) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.count >= l.total || l.principals[p] >= l.perUser {
		return false
	}
	l.count++
	l.principals[p]++
	return true
}

func (l *limiter) release(p catalog.Principal) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.count--
	if l.principals[p]--; l.principals[p] == 0 {
		delete(l.principals, p)
	}
}
