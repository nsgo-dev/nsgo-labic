package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
	"github.com/nsgo-dev/nsgo-labic/internal/stripe"
)

// UseStripe turns on self-service plans in Stripe test mode.
func (s *Server) UseStripe(client *stripe.Client) { s.stripe = client }

// allowStripeRedirect lets forms on this page lead to Stripe's hosted pages,
// because form-action also covers redirects.
func allowStripeRedirect(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Security-Policy", strings.Replace(h.Get("Content-Security-Policy"), "form-action 'self'",
		"form-action 'self' https://checkout.stripe.com https://billing.stripe.com", 1))
}

func (s *Server) handlePlanCheckout(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	price := s.cfg.Builds.StripePrices[r.PostFormValue("plan")]
	if price == "" {
		s.fail(w, r, http.StatusBadRequest, "That plan is not for sale online.")
		return
	}
	ctx, cancel := contextWithTimeout(r, 20*time.Second)
	defer cancel()
	current, err := s.accountPlan(ctx, user.ID)
	if err != nil {
		s.buildFailure(w, r, "Could not load your plan.", err)
		return
	}
	// A second subscription would charge twice. Changes go through the portal.
	if current.ID != plans.All[0].ID {
		s.fail(w, r, http.StatusConflict, "You already have a paid plan. Use Manage subscription to change it.")
		return
	}
	customer, err := s.store.StripeCustomer(ctx, user.ID)
	if errors.Is(err, store.ErrNotFound) {
		if customer, err = s.stripe.CreateCustomer(ctx, user.ID, user.Login); err == nil {
			err = s.store.SetStripeCustomer(ctx, user.ID, customer)
		}
	}
	if err != nil {
		s.stripeFailure(w, r, err)
		return
	}
	target, err := s.stripe.Checkout(ctx, customer, price, s.cfg.BaseURL+"/builds")
	if err != nil {
		s.stripeFailure(w, r, err)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) handlePlanPortal(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	ctx, cancel := contextWithTimeout(r, 20*time.Second)
	defer cancel()
	customer, err := s.store.StripeCustomer(ctx, user.ID)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "You have no subscription to manage.")
		return
	}
	target := ""
	if err == nil {
		target, err = s.stripe.Portal(ctx, customer, s.cfg.BaseURL+"/builds")
	}
	if err != nil {
		s.stripeFailure(w, r, err)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) stripeFailure(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("stripe request failed", "error", err)
	s.fail(w, r, http.StatusBadGateway, "The payment service did not answer. Try again.")
}

func (s *Server) handleStripeWebhook(w http.ResponseWriter, r *http.Request) {
	payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid body")
		return
	}
	event, err := s.stripe.ParseEvent(payload, r.Header.Get("Stripe-Signature"), s.now())
	if err != nil || event.Live {
		writeJSONError(w, http.StatusBadRequest, "event refused")
		return
	}
	relevant := event.Type == "checkout.session.completed" || event.Type == "checkout.session.async_payment_succeeded" ||
		strings.HasPrefix(event.Type, "customer.subscription.")
	if relevant && event.Customer != "" {
		// An error makes Stripe send the event again.
		if err := s.syncStripePlan(r.Context(), event.Customer); err != nil {
			slog.Error("apply stripe event failed", "event", event.ID, "type", event.Type, "error", err)
			writeJSONError(w, http.StatusInternalServerError, "could not apply the event")
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// syncStripePlan sets an account's plan to what its subscriptions pay for now.
func (s *Server) syncStripePlan(ctx context.Context, customer string) error {
	userID, err := s.store.UserByStripeCustomer(ctx, customer)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	current, err := s.accountPlan(ctx, userID)
	if err != nil {
		return err
	}
	// Enterprise follows a contract, so Stripe events never change it.
	if current.ID == "enterprise" {
		return nil
	}
	prices, err := s.stripe.ActivePrices(ctx, customer)
	if err != nil {
		return err
	}
	next := plans.All[0]
	for _, plan := range plans.All {
		for _, price := range prices {
			if s.cfg.Builds.StripePrices[plan.ID] == price {
				next = plan
			}
		}
	}
	if next.ID == current.ID {
		return nil
	}
	if err := s.store.SetAccountPlan(ctx, userID, next.ID, s.now()); err != nil {
		return err
	}
	s.auditBuild(ctx, userID, "plan_changed", next.ID+" by subscription")
	return nil
}
