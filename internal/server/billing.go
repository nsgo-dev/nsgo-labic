package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
	"github.com/nsgo-dev/nsgo-labic/internal/stripe"
)

const maxPacks = 50

type billingView struct {
	Workspace store.Membership
	Plan      plans.Plan
	// Plans are those that the workspace can have, side by side.
	Plans  []planColumn
	Usage  store.BuildUsage
	Resets time.Time
	// Gauges are what the plan limits, with what is used of it.
	Gauges  []gauge
	Entries []store.CreditEntry
	// Prices holds what is for sale online. It is empty without Stripe.
	Prices      map[string]string
	Live        bool
	CanPay      bool
	PackCredits int
	PackPrice   string
	MaxPacks    int
	CreditTerms string
	Packages    store.PackageUsage
}

// PlanPrice is the price of the plan in the words of the comparison: $19 a month.
func (v *billingView) PlanPrice() string { return strings.Replace(v.Plan.Price(), "/", " a ", 1) }

// Buying reports whether the page has a plan that the person can choose.
func (v *billingView) Buying() bool {
	return slices.ContainsFunc(v.Plans, func(p planColumn) bool { return p.Buyable })
}

// SellsCredits reports whether the person can buy prepaid credits.
func (v *billingView) SellsCredits() bool {
	return len(v.Prices) > 0 && v.Plan.Paid() && v.Plan.Credits >= 0 && v.CanPay
}

// Managed reports whether the person can open the subscription and the invoices at the payment service.
func (v *billingView) Managed() bool {
	return len(v.Prices) > 0 && v.Workspace.StripeCustomer != "" && v.CanPay
}

// gauge is one limit of the plan. Without a limit there is no meter.
type gauge struct {
	Label, Value, Limit string
	// Used, HeldStart and Held are the parts of the meter, as attributes of an SVG.
	Used, HeldStart, Held string
	// Reserved is what the open builds hold of the limit.
	Reserved int64
	// Full is set when nothing more fits.
	Full bool
	Hint string
}

// planGauges measures the month and the stored packages. A team without a plan has no credits and no builds to measure.
func planGauges(plan plans.Plan, usage store.BuildUsage, packages store.PackageUsage, resets time.Time) []gauge {
	number := func(label string, used, reserved, limit int64, hint string) gauge {
		g := gauge{Label: label, Value: commas(used), Reserved: reserved, Hint: hint}
		if limit >= 0 {
			g.Limit, g.Full = commas(limit), used >= limit
			g.Used, g.HeldStart, g.Held = percent(used, limit), percent(used, limit), percent(min(reserved, max(limit-used, 0)), limit)
		}
		return g
	}
	size := func(label string, used, limit int64, hint, full string) gauge {
		g := gauge{Label: label, Value: store.SizeText(used), Limit: store.SizeText(limit), Used: percent(used, limit), Full: used >= limit, Hint: hint}
		if g.Full {
			g.Hint = full
		}
		return g
	}
	gauges, again := []gauge{}, "Starts again on "+resets.Format("2 January")+", UTC"
	if plan.ID != plans.None.ID {
		credits := again
		if usage.PrepaidUsed > 0 {
			credits = commas(usage.PrepaidUsed) + " of them prepaid"
		}
		gauges = append(gauges, number("Credits used", usage.Credits, usage.Reserved, plan.Credits, credits), number("Builds", usage.Builds, 0, plan.Builds, again))
	}
	return append(gauges,
		size("Packages stored", packages.Stored, plan.StorageBytes, "Deleted after "+strconv.Itoa(plan.RetentionDays)+" days", "New packages are refused until older ones expire. You can still download all of them."),
		size("Downloads", packages.Downloaded(), plan.DownloadBytes, again, "New packages are refused until next month. You can still download the ones you have."))
}

// planColumn is a plan in the comparison. It has the rows of the page of prices.
type planColumn struct {
	plans.Plan
	// Amount is the price, and Per says for how long when it is a number.
	Amount, Per string
	Rows        []planRow
	Current     bool
	// Buyable is set when the person can choose the plan here, and First on the first one of those.
	Buyable, First bool
}

// planColumns are the plans for the workspace. The free one is for one person, so a team does not see it.
func (s *Server) planColumns(workspace store.Membership, current plans.Plan) []planColumn {
	columns, buyable := []planColumn{}, false
	for _, plan := range plans.All {
		if !plan.Paid() && !workspace.Personal() {
			continue
		}
		column := planColumn{Plan: plan, Current: plan.ID == current.ID, Rows: planRows(plan, s.cfg.Builds.Apple, s.macRate())}
		column.Amount, column.Per, _ = strings.Cut(plan.Price(), "/")
		column.Buyable = s.cfg.Builds.StripePrices[plan.ID] != "" && !current.Paid() && workspace.Role == store.RoleOwner
		column.First = column.Buyable && !buyable
		buyable = buyable || column.Buyable
		columns = append(columns, column)
	}
	return columns
}

// creditTerms says what happens to prepaid credits without a paid plan. The page and Checkout show it before the payment.
func creditTerms(workspace store.Workspace) string {
	if workspace.Personal() {
		return "Prepaid credits do not expire. Without a paid plan, they only pay for what the Free plan builds: public repositories, without signing. The rest waits until you have a paid plan again."
	}
	return "Prepaid credits do not expire. They need a paid plan: when this workspace has none, they wait until it has one again."
}

func (s *Server) handleBillingPage(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.leavingUser(w, r, store.RoleAdmin)
	if !ok {
		return
	}
	period := buildPeriodStart(s.now())
	view := &billingView{
		Workspace: workspace, Plan: plans.ForWorkspace(workspace.Workspace), Resets: period.AddDate(0, 1, 0),
		Prices: s.cfg.Builds.StripePrices, Live: s.cfg.Builds.StripeLive, CanPay: workspace.Role == store.RoleOwner,
		PackCredits: plans.PackCredits, PackPrice: plans.Dollars(plans.PackCents), MaxPacks: maxPacks, CreditTerms: creditTerms(workspace.Workspace),
	}
	view.Plans = s.planColumns(workspace, view.Plan)
	var err error
	if view.Usage, err = s.store.BuildUsage(r.Context(), workspace.ID, period); err != nil {
		s.buildFailure(w, r, "Could not load your usage.", err)
		return
	}
	if view.Packages, err = s.store.PackageUsage(r.Context(), workspace.ID, period); err != nil {
		s.buildFailure(w, r, "Could not load your usage.", err)
		return
	}
	view.Gauges = planGauges(view.Plan, view.Usage, view.Packages, view.Resets)
	if view.Entries, err = s.store.BuildCreditEntries(r.Context(), workspace.ID, 50); err != nil {
		s.buildFailure(w, r, "Could not load your credits.", err)
		return
	}
	if s.stripe != nil {
		allowFormRedirect(w, "https://checkout.stripe.com https://billing.stripe.com")
	}
	s.render(w, r, "billing", pageData{
		Status: http.StatusOK, User: &user, ActiveNav: "billing", CSRF: s.ensureCSRF(w, r), BillingPage: view, BuildPause: s.buildPause(r.Context()),
	})
}

// UseStripe turns on self-service plans and credits.
func (s *Server) UseStripe(client *stripe.Client) { s.stripe = client }

// allowFormRedirect lets forms on this page lead to other origins, because
// form-action also covers redirects.
func allowFormRedirect(w http.ResponseWriter, origins string) {
	h := w.Header()
	h.Set("Content-Security-Policy", strings.Replace(h.Get("Content-Security-Policy"), "form-action 'self'",
		"form-action 'self' "+origins, 1))
}

func (s *Server) handlePlanCheckout(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleOwner)
	if !ok {
		return
	}
	plan, known := plans.Lookup(r.PostFormValue("plan"))
	price := s.cfg.Builds.StripePrices[plan.ID]
	if !known || price == "" {
		s.fail(w, r, http.StatusBadRequest, "That plan is not for sale online.")
		return
	}
	ctx, cancel := contextWithTimeout(r, 20*time.Second)
	defer cancel()
	// A second subscription would charge twice. Changes go through the portal.
	if plans.ForWorkspace(workspace.Workspace).Paid() {
		s.fail(w, r, http.StatusConflict, "This workspace already has a paid plan. Use Manage subscription to change it.")
		return
	}
	customer, err := s.stripeCustomer(ctx, workspace)
	if err != nil {
		s.stripeFailure(w, r, err)
		return
	}
	// The stored plan is late when a webhook is, so Stripe is asked too.
	current, err := s.stripe.Subscriptions(ctx, customer)
	if err != nil {
		s.stripeFailure(w, r, err)
		return
	}
	if len(current) > 0 {
		s.fail(w, r, http.StatusConflict, "This workspace already has a subscription. Reload the page in a minute.")
		return
	}
	if err := s.acceptAtCheckout(r, user, workspace); err != nil {
		s.buildFailure(w, r, "Could not save your answer. Try again.", err)
		return
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, "checkout_opened", plan.ID)
	target, err := s.stripe.Checkout(ctx, customer, price, s.cfg.BaseURL+"/billing")
	if err != nil {
		s.stripeFailure(w, r, err)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) stripeCustomer(ctx context.Context, workspace store.Membership) (string, error) {
	if s.hasStripeCustomer(workspace.Workspace) {
		return workspace.StripeCustomer, nil
	}
	customer, err := s.stripe.CreateCustomer(ctx, workspace.ID, workspace.Name)
	if err != nil {
		return "", err
	}
	return customer, s.store.SetStripeCustomer(ctx, workspace.ID, customer, s.cfg.Builds.StripeLive)
}

// hasStripeCustomer reports whether the workspace has a customer in the current
// mode. Live and test mode do not know each other's customers.
func (s *Server) hasStripeCustomer(workspace store.Workspace) bool {
	return workspace.StripeCustomer != "" && workspace.StripeLive == s.cfg.Builds.StripeLive
}

// stripePrices returns every price id, sold now or earlier, of a plan or of
// "credits".
func (s *Server) stripePrices(name string) []string {
	prices := []string{}
	if price := s.cfg.Builds.StripePrices[name]; price != "" {
		prices = append(prices, price)
	}
	for price, of := range s.cfg.Builds.StripeOldPrices {
		if of == name {
			prices = append(prices, price)
		}
	}
	return prices
}

func (s *Server) handleCreditCheckout(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleOwner)
	if !ok {
		return
	}
	packs, err := strconv.Atoi(r.PostFormValue("packs"))
	if err != nil || packs < 1 || packs > maxPacks {
		s.fail(w, r, http.StatusBadRequest, "Choose between 1 and "+strconv.Itoa(maxPacks)+" packs.")
		return
	}
	if plan := plans.ForWorkspace(workspace.Workspace); !plan.Paid() || plan.Credits < 0 {
		s.fail(w, r, http.StatusConflict, "Prepaid credits extend the Starter and Team plans.")
		return
	}
	ctx, cancel := contextWithTimeout(r, 20*time.Second)
	defer cancel()
	customer, err := s.stripeCustomer(ctx, workspace)
	if err != nil {
		s.stripeFailure(w, r, err)
		return
	}
	if err := s.acceptAtCheckout(r, user, workspace); err != nil {
		s.buildFailure(w, r, "Could not save your answer. Try again.", err)
		return
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, "checkout_opened", strconv.Itoa(packs*plans.PackCredits)+" credits")
	target, err := s.stripe.CheckoutPacks(ctx, customer, s.cfg.Builds.StripePrices["credits"], packs, creditTerms(workspace.Workspace), s.cfg.BaseURL+"/billing")
	if err != nil {
		s.stripeFailure(w, r, err)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) handlePlanPortal(w http.ResponseWriter, r *http.Request) {
	_, workspace, ok := s.leavingUser(w, r, store.RoleOwner)
	if !ok {
		return
	}
	ctx, cancel := contextWithTimeout(r, 20*time.Second)
	defer cancel()
	if !s.hasStripeCustomer(workspace.Workspace) {
		s.fail(w, r, http.StatusNotFound, "This workspace has no subscription to manage.")
		return
	}
	target, err := s.stripe.Portal(ctx, workspace.StripeCustomer, s.cfg.BaseURL+"/billing")
	if err != nil {
		s.stripeFailure(w, r, err)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) stripeFailure(w http.ResponseWriter, r *http.Request, err error) {
	slog.ErrorContext(r.Context(), "stripe request failed", "error", err)
	s.fail(w, r, http.StatusBadGateway, "The payment service did not answer. Try again.")
}

func (s *Server) handleStripeWebhook(w http.ResponseWriter, r *http.Request) {
	payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid body")
		return
	}
	event, err := s.stripe.ParseEvent(payload, r.Header.Get("Stripe-Signature"), s.now())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "event refused")
		return
	}
	// An error makes Stripe send the event again.
	if err := s.applyStripeEvent(r.Context(), event); err != nil {
		slog.ErrorContext(r.Context(), "apply stripe event failed", "event", event.ID, "type", event.Type, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not apply the event")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// applyStripeEvent reads the current state of what an event is about. Repeated
// and late events therefore cannot set a wrong state. Events take turns: between
// reading and writing a state, another event could write a newer one.
func (s *Server) applyStripeEvent(ctx context.Context, event stripe.Event) error {
	s.stripeMu.Lock()
	defer s.stripeMu.Unlock()
	switch event.Type {
	case "checkout.session.completed", "checkout.session.async_payment_succeeded":
		if err := s.syncPurchase(ctx, event.ObjectID); err != nil {
			return err
		}
		return s.syncStripePlan(ctx, event.Customer)
	case "charge.refunded", "charge.dispute.created", "charge.dispute.closed":
		return s.syncPayment(ctx, event.PaymentIntent)
	case "radar.early_fraud_warning.created":
		if event.PaymentIntent != "" {
			payment, err := s.stripe.Payment(ctx, event.PaymentIntent)
			if err != nil {
				return err
			}
			if _, err := s.store.WorkspaceByStripeCustomer(ctx, payment.Customer); errors.Is(err, store.ErrNotFound) {
				return nil
			} else if err != nil {
				return err
			}
		}
		// A refund now can prevent a dispute, and a person decides about it.
		slog.WarnContext(ctx, "stripe reports a possibly fraudulent payment", "charge", event.Charge)
		return nil
	case "invoice.paid", "invoice.payment_failed":
		return s.syncStripePlan(ctx, event.Customer)
	}
	if strings.HasPrefix(event.Type, "customer.subscription.") {
		return s.syncStripePlan(ctx, event.Customer)
	}
	return nil
}

// syncPurchase adds the credits of a paid Checkout session once.
func (s *Server) syncPurchase(ctx context.Context, sessionID string) error {
	purchase, err := s.stripe.Purchase(ctx, sessionID, s.stripePrices("credits"))
	if err != nil {
		return err
	}
	if purchase.Packs == 0 {
		if !purchase.Paid {
			return nil
		}
		// Other products of the Stripe account have their own customers.
		if _, err := s.store.WorkspaceByStripeCustomer(ctx, purchase.Customer); err == nil {
			slog.ErrorContext(ctx, "a paid checkout has no known price, so it added no credits", "session", sessionID)
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		return nil
	}
	workspace, err := s.store.WorkspaceByStripeCustomer(ctx, purchase.Customer)
	if errors.Is(err, store.ErrNotFound) {
		slog.ErrorContext(ctx, "credits were paid by an unknown customer", "session", sessionID)
		return nil
	}
	if err != nil {
		return err
	}
	credits := purchase.Packs * plans.PackCredits
	added, err := s.store.SetBuildCredits(ctx, store.CreditEntry{
		WorkspaceID: workspace.ID, Key: "checkout:" + sessionID, Credits: credits, Description: "Purchase",
		PaymentIntent: purchase.PaymentIntent, CreatedAt: s.now(),
	})
	if err != nil {
		return err
	}
	if added && workspace.DeletedAt != nil {
		slog.Error("credits were bought for a deleted workspace; refund them in Stripe", "workspace", workspace.ID, "session", sessionID)
	}
	if added {
		s.auditWorkspace(ctx, workspace.ID, "stripe", "credits_purchased", strconv.FormatInt(credits, 10))
	}
	// A refund that Stripe reported first found no purchase then.
	return s.syncPayment(ctx, purchase.PaymentIntent)
}

// syncPayment takes back the credits of refunded and disputed purchases, and
// records refunds and disputes of plans.
func (s *Server) syncPayment(ctx context.Context, paymentIntent string) error {
	if paymentIntent == "" {
		return nil
	}
	payment, err := s.stripe.Payment(ctx, paymentIntent)
	if err != nil {
		return err
	}
	workspace, err := s.store.WorkspaceByStripeCustomer(ctx, payment.Customer)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	action := ""
	switch {
	case payment.Disputed:
		action = "payment_disputed"
	case payment.Refunded > 0:
		action = "payment_refunded"
	}
	// An operator lifts this after looking at the case.
	if payment.Disputed && workspace.Suspended == "" && workspace.DeletedAt == nil {
		if err := s.store.SuspendWorkspace(ctx, workspace.ID, "A payment is disputed."); err != nil {
			return err
		}
		s.auditWorkspace(ctx, workspace.ID, "stripe", "workspace_suspended", "payment disputed")
	}
	purchase, err := s.store.CreditPurchase(ctx, paymentIntent)
	if errors.Is(err, store.ErrNotFound) {
		if action != "" {
			slog.WarnContext(ctx, "a plan payment was refunded or disputed", "workspace", workspace.ID, "action", action)
			s.auditWorkspace(ctx, workspace.ID, "stripe", action, "plan")
		}
		return nil
	}
	if err != nil {
		return err
	}
	taken := int64(0)
	if payment.Disputed {
		taken = purchase.Credits
	} else if payment.Amount > 0 {
		// Rounded up, so a refund never leaves credits that nobody paid for.
		taken = min((purchase.Credits*payment.Refunded+payment.Amount-1)/payment.Amount, purchase.Credits)
	}
	entry := store.CreditEntry{
		WorkspaceID: workspace.ID, Key: "reversal:" + paymentIntent, Credits: -taken, Description: "Refunded or disputed purchase", CreatedAt: s.now(),
	}
	if taken == 0 && action == "" {
		// Nothing was taken back, unless a dispute that is now won did so.
		entry.Description = "Dispute won"
		entries, err := s.store.BuildCreditEntries(ctx, workspace.ID, 1000)
		if err != nil || !slices.ContainsFunc(entries, func(e store.CreditEntry) bool { return e.Key == entry.Key }) {
			return err
		}
		action = "payment_dispute_won"
	}
	changed, err := s.store.SetBuildCredits(ctx, entry)
	if changed {
		s.auditWorkspace(ctx, workspace.ID, "stripe", action, strconv.FormatInt(taken, 10)+" credits")
	}
	return err
}

// syncStripePlan sets a workspace's plan to what its subscriptions pay for now.
func (s *Server) syncStripePlan(ctx context.Context, customer string) error {
	if customer == "" {
		return nil
	}
	workspace, err := s.store.WorkspaceByStripeCustomer(ctx, customer)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if workspace.DeletedAt != nil {
		return s.closeStripe(ctx, workspace)
	}
	// Enterprise follows a contract, so Stripe events never change it.
	if workspace.Plan == "enterprise" {
		return nil
	}
	subscriptions, err := s.stripe.Subscriptions(ctx, customer)
	if err != nil {
		return err
	}
	next, state := plans.All[0], stripe.Subscription{}
	for _, plan := range plans.All {
		for _, subscription := range subscriptions {
			if slices.ContainsFunc(s.stripePrices(plan.ID), func(price string) bool { return slices.Contains(subscription.Prices, price) }) {
				next, state = plan, subscription
			}
		}
	}
	if !next.Paid() {
		if len(subscriptions) > 0 {
			// The customer pays for something, so nothing is taken away.
			slog.ErrorContext(ctx, "a subscription has no known price", "workspace", workspace.ID)
			return nil
		}
		if !workspace.PlanFromStripe {
			// An operator set the plan. The customer may have bought credits only.
			return nil
		}
	}
	if len(subscriptions) > 1 {
		slog.ErrorContext(ctx, "a customer has several subscriptions", "workspace", workspace.ID)
	}
	failed := state.PastDue && !workspace.PlanPastDue
	if failed {
		// Before the plan, so that Stripe sends the event again when this fails, and the workspace is not past due yet.
		if err := s.queuePaymentMessage(ctx, workspace, next); err != nil {
			return err
		}
	}
	if err := s.store.SetSubscriptionPlan(ctx, workspace.ID, next.ID, state.PastDue, state.EndsAt); err != nil {
		return err
	}
	// The builds that waited for a place may start with the new plan.
	s.scheduleBuilds()
	if next.ID != workspace.Plan {
		s.auditWorkspace(ctx, workspace.ID, "stripe", "plan_changed", next.ID)
	}
	if failed {
		s.auditWorkspace(ctx, workspace.ID, "stripe", "payment_failed", next.ID)
	}
	return nil
}
