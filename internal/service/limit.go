package service

import "github.com/SSTalha/dataleaf/core"

// limiter cuts a read to Request.Limit rows. It marks the read truncated only when
// the source had at least one more row, so a table of exactly Limit rows is complete.
type limiter struct {
	max       int
	sent      int
	truncated bool
}

func newLimiter(max int) *limiter { return &limiter{max: max} }

func (l *limiter) enabled() bool { return l.max > 0 }

// reached reports that Limit rows were emitted.
func (l *limiter) reached() bool { return l.enabled() && l.sent >= l.max }

// apply keeps rows up to the limit and notes any row beyond it.
func (l *limiter) apply(page core.Page) core.Page {
	room := l.max - l.sent
	if len(page.Rows) > room {
		page.Rows = page.Rows[:room]
		l.truncated = true
	} else if l.reached() && len(page.Rows) > 0 {
		l.truncated = true
		page.Rows = page.Rows[:0]
	}
	l.sent += len(page.Rows)
	return page
}
