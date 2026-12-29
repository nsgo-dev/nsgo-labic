package cloudapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// LongestLogWait is how long the server holds a request for new log lines.
const LongestLogWait = 20 * time.Second

// LogQuery chooses a part of a log. Set at most one of After, Before and Tail.
type LogQuery struct {
	// After and Before are line ids. After also takes the Next of a page.
	After, Before string
	// Tail asks for the last lines.
	Tail int
	// Wait holds the request until a line arrives or the status changes, in whole seconds up to LongestLogWait.
	Wait time.Duration
}

func (q LogQuery) values() url.Values {
	v := url.Values{}
	if q.After != "" {
		v.Set("after", q.After)
	}
	if q.Before != "" {
		v.Set("before", q.Before)
	}
	if q.Tail > 0 {
		v.Set("tail", strconv.Itoa(q.Tail))
	}
	if q.Wait > 0 {
		v.Set("wait", strconv.Itoa(int(min(q.Wait, LongestLogWait)/time.Second)))
	}
	return v
}

// Logs returns a part of a build's log.
func (c *Client) Logs(ctx context.Context, build string, q LogQuery) (LogPage, error) {
	return send[LogPage](ctx, c, call{method: http.MethodGet, path: path("builds", build, "logs"), query: q.values(), wait: min(q.Wait, LongestLogWait)})
}

// FollowLogs hands each new part of a log after a cursor to onPage until the build is over, ctx ends or the server refuses. A lost connection is reported to onLost, which may be nil, and then retried from the last line, so no line is missing or repeated.
func (c *Client) FollowLogs(ctx context.Context, build, after string, onPage func(LogPage), onLost func(error)) error {
	lost := 0
	for {
		asked, hold := time.Now(), LongestLogWait
		if lost > 0 {
			// The first answer after a loss comes at once, so the caller learns that the connection is back.
			hold = 0
		}
		page, err := send[LogPage](ctx, c, call{
			method: http.MethodGet, path: path("builds", build, "logs"),
			query: LogQuery{After: after, Wait: hold}.values(), wait: hold, once: true,
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			var refused *Error
			if errors.As(err, &refused) && refused.Code != "" && refused.Status < http.StatusInternalServerError && refused.Status != http.StatusTooManyRequests {
				return err
			}
			if onLost != nil {
				onLost(err)
			}
			wait := min(time.Second<<min(lost, 5), 30*time.Second)
			if refused != nil {
				wait = max(wait, refused.RetryAfter)
			}
			lost++
			if err := c.sleep(ctx, wait); err != nil {
				return err
			}
			continue
		}
		lost = 0
		if page.Next != "" {
			after = page.Next
		}
		onPage(page)
		if page.Done {
			return nil
		}
		// A server that does not wait must not be asked in a tight loop.
		if rest := time.Second - time.Since(asked); len(page.Lines) == 0 && rest > 0 {
			if err := c.sleep(ctx, rest); err != nil {
				return err
			}
		}
	}
}
