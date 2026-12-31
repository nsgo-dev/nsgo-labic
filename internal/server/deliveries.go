package server

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
)

const (
	// redeliveryWindow is how old an event may be. It is longer than all attempts for one event take together.
	redeliveryWindow = 6 * time.Hour
	// redeliveryPages of a hundred deliveries are read in one pass.
	redeliveryPages    = 10
	redeliveryAttempts = 8
	// redeliveriesPerPass stays below GitHub's limit of 80 changes a minute.
	redeliveriesPerPass = 50
)

// redeliveries is what the maintenance loop, its only user, remembers between passes. What GitHub lists is enough after a restart.
type redeliveries struct {
	// asked has the attempts that GitHub may not list yet.
	asked   map[string]redeliveryAttempt
	refused retryDelay
}

type redeliveryAttempt struct {
	attempts int
	at       time.Time
}

// RedeliverWebhooks asks GitHub to send the job events again that did not arrive or failed here, because it never does so by itself. It returns how many it asked for.
func (s *Server) RedeliverWebhooks(ctx context.Context) (int, error) {
	now := s.now()
	if now.Before(s.redeliveries.refused.until) {
		return 0, nil
	}
	sent, err := s.redeliverFailed(ctx, now)
	if err != nil {
		s.redeliveries.refused = s.redeliveries.refused.after(now)
		return sent, err
	}
	s.redeliveries.refused = retryDelay{}
	return sent, nil
}

func (s *Server) redeliverFailed(ctx context.Context, now time.Time) (int, error) {
	deliveries, err := s.github.WebhookDeliveries(ctx, now.Add(-redeliveryWindow), redeliveryPages)
	if err != nil {
		return 0, err
	}
	type event struct {
		id     int64
		last   time.Time
		tries  int
		first  bool
		worked bool
	}
	events, order := map[string]*event{}, []string{}
	for _, delivery := range deliveries {
		if delivery.Event != "workflow_job" {
			continue
		}
		known := events[delivery.GUID]
		if known == nil {
			known = &event{id: delivery.ID, last: delivery.DeliveredAt}
			events[delivery.GUID] = known
			order = append(order, delivery.GUID)
		}
		known.tries++
		known.first = known.first || !delivery.Redelivery
		known.worked = known.worked || delivery.Worked()
	}
	asked := map[string]redeliveryAttempt{}
	for guid, attempt := range s.redeliveries.asked {
		if now.Sub(attempt.at) < redeliveryWindow {
			asked[guid] = attempt
		}
	}
	s.redeliveries.asked = asked
	sent := 0
	// The newest go first, so the end of a job usually comes before its start and nothing starts for it.
	for _, guid := range order {
		failed := events[guid]
		// Without the first attempt in the list, the event is too old, and the attempts that count are not all there.
		if failed.worked || !failed.first {
			continue
		}
		attempts, last := failed.tries-1, failed.last
		if before := asked[guid]; before.attempts > 0 {
			attempts = max(attempts, before.attempts)
			if before.at.After(last) {
				last = before.at
			}
		}
		if attempts >= redeliveryAttempts || now.Sub(last) < min(time.Minute<<attempts, time.Hour) {
			continue
		}
		if sent == redeliveriesPerPass {
			break
		}
		asked[guid] = redeliveryAttempt{attempts + 1, now}
		if err := s.github.RedeliverWebhook(ctx, failed.id); errors.Is(err, githubclient.ErrGone) {
			slog.WarnContext(ctx, "github cannot send a webhook again", "delivery", guid, "error", err)
			continue
		} else if err != nil {
			return sent, err
		}
		sent++
	}
	return sent, nil
}
