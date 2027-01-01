#!/bin/bash
# stripe-setup.sh KEY_FILE BASE_URL: creates the products, prices, customer portal and webhook of NSGo Cloud. Prints ids only. The webhook secret goes to KEY_FILE.whsec. Takes a live key only with LIVE=yes. Every run creates all of them again.
set -euo pipefail; umask 077
K=$(cat "$1"); case "$K" in *_test_*) ;; rk_live_*) [ "${LIVE:-}" = yes ] || { echo "set LIVE=yes for a live key" >&2; exit 1; };; *) echo "not a test key or a restricted live key" >&2; exit 1;; esac
api(){ local p=$1; shift; curl -sS -m 30 -H @<(echo "Authorization: Bearer $K") -H 'Stripe-Version: 2026-12-16.endive' "https://api.stripe.com/v1/$p" "$@"; }
get(){ jq -er "$1 // empty" || { echo "request failed" >&2; exit 1; }; }
product(){ api products -d "name=$1" --data-urlencode "description=$2" -d tax_code=txcd_10103001 -d "metadata[nsgo_cloud]=$3" | get .id; }
price(){ api prices -d product=$1 -d currency=usd -d unit_amount=$2 -d tax_behavior=exclusive -d lookup_key=$3 "${@:4}" | get .id; }
S=$(product "NSGo Cloud Starter" "600 build credits per month, private repositories" starter)
T=$(product "NSGo Cloud Team" "4,000 build credits per month, 25 members" team)
C=$(product "NSGo Cloud build credits" "1,000 prepaid build credits" credits)
PS=$(price $S 1900 nsgo_cloud_starter -d 'recurring[interval]=month'); PT=$(price $T 14900 nsgo_cloud_team -d 'recurring[interval]=month'); PC=$(price $C 1500 nsgo_cloud_credits)
printf 'LABIC_STRIPE_PRICE_STARTER=%s\nLABIC_STRIPE_PRICE_TEAM=%s\nLABIC_STRIPE_PRICE_CREDITS=%s\n' $PS $PT $PC | tee "$1.prices"
api billing_portal/configurations -d 'features[payment_method_update][enabled]=true' -d 'features[invoice_history][enabled]=true' \
 -d 'features[subscription_cancel][enabled]=true' -d 'features[subscription_cancel][mode]=at_period_end' \
 -d 'features[subscription_update][enabled]=true' -d 'features[subscription_update][default_allowed_updates][]=price' -d 'features[subscription_update][proration_behavior]=always_invoice' \
 -d 'features[subscription_update][schedule_at_period_end][conditions][0][type]=decreasing_item_amount' \
 -d "features[subscription_update][products][0][product]=$S" -d "features[subscription_update][products][0][prices][]=$PS" \
 -d "features[subscription_update][products][1][product]=$T" -d "features[subscription_update][products][1][prices][]=$PT" | jq -r 'if .id then "LABIC_STRIPE_PORTAL=" + .id else "portal " + .error.message[0:160] end' | tee -a "$1.prices"
ev=(); for e in checkout.session.completed checkout.session.async_payment_succeeded customer.subscription.created customer.subscription.updated customer.subscription.deleted invoice.paid invoice.payment_failed charge.refunded charge.dispute.created charge.dispute.closed radar.early_fraud_warning.created; do ev+=(-d "enabled_events[]=$e"); done
R=$(api webhook_endpoints -d "url=$2/api/v1/stripe/webhook" -d api_version=2026-12-16.endive "${ev[@]}"); echo "$R" | jq -r '"webhook " + (.id // .error.message[0:160]) + " livemode=" + (.livemode|tostring)'
echo "$R" | jq -r '.secret // empty' > "$1.whsec"
