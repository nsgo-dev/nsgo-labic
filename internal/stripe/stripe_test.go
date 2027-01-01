package stripe

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func sign(secret string, at time.Time, payload string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%d.%s", at.Unix(), payload)
	return hex.EncodeToString(mac.Sum(nil))
}

func TestKeysMustFitTheMode(t *testing.T) {
	for _, key := range []string{"", "sk_live_x", "rk_live_x", "pk_test_x"} {
		if _, err := New(Options{Key: key}, http.DefaultClient); err == nil {
			t.Errorf("%q was accepted in test mode", key)
		}
	}
	for _, key := range []string{"", "sk_live_x", "rk_test_x"} {
		if _, err := New(Options{Key: key, Live: true}, http.DefaultClient); err == nil {
			t.Errorf("%q was accepted in live mode", key)
		}
	}
	if _, err := New(Options{Key: "rk_live_x", Live: true}, http.DefaultClient); err != nil {
		t.Error(err)
	}
	for _, key := range []string{"sk_test_x", "rk_test_x", "rkcs_test_x"} {
		if _, err := New(Options{Key: key}, http.DefaultClient); err != nil {
			t.Errorf("%q in test mode: %v", key, err)
		}
	}
}

func TestParseEvent(t *testing.T) {
	client, err := New(Options{Key: "rk_test_x", WebhookSecret: "whsec"}, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	payload := `{"id":"evt_1","type":"customer.subscription.updated","livemode":false,"data":{"object":{"customer":"cus_1"}}}`
	good := sign("whsec", now, payload)
	event, err := client.ParseEvent([]byte(payload), fmt.Sprintf("t=%d,v1=00,v1=%s,v0=x,destination=y", now.Unix(), good), now)
	if err != nil || event.Customer != "cus_1" || event.Type != "customer.subscription.updated" {
		t.Fatalf("event = %+v, %v", event, err)
	}
	live, _ := New(Options{Key: "rk_live_x", WebhookSecret: "whsec", Live: true}, http.DefaultClient)
	if _, err := live.ParseEvent([]byte(payload), fmt.Sprintf("t=%d,v1=%s", now.Unix(), good), now); !errors.Is(err, ErrMode) {
		t.Fatalf("a test event in live mode = %v", err)
	}
	for name, tc := range map[string]struct {
		header string
		at     time.Time
	}{
		"empty":        {"", now},
		"wrong secret": {fmt.Sprintf("t=%d,v1=%s", now.Unix(), sign("other", now, payload)), now},
		"old":          {fmt.Sprintf("t=%d,v1=%s", now.Unix(), good), now.Add(6 * time.Minute)},
		"only v0":      {fmt.Sprintf("t=%d,v0=%s", now.Unix(), good), now},
	} {
		if _, err := client.ParseEvent([]byte(payload), tc.header, tc.at); !errors.Is(err, ErrSignature) {
			t.Errorf("%s = %v", name, err)
		}
	}
}

func TestPortalConfiguration(t *testing.T) {
	var form url.Values
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		form = r.PostForm
		io.WriteString(w, `{"url":"https://billing.stripe.com/p/1"}`)
	}))
	defer api.Close()
	for _, portal := range []string{"", "bpc_own"} {
		client, err := New(Options{Key: "rk_test_x", Portal: portal, Base: api.URL}, api.Client())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Portal(context.Background(), "cus_1", "https://example.com/billing"); err != nil {
			t.Fatal(err)
		}
		if form.Get("configuration") != portal || form.Has("configuration") != (portal != "") {
			t.Fatalf("portal %q: form = %v", portal, form)
		}
	}
}
