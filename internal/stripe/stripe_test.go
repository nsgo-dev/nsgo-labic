package stripe

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"
)

func sign(secret string, at time.Time, payload string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%d.%s", at.Unix(), payload)
	return hex.EncodeToString(mac.Sum(nil))
}

func TestLiveKeysAreRefused(t *testing.T) {
	for _, key := range []string{"", "sk_live_x", "rk_live_x", "pk_test_x"} {
		if _, err := New(key, "whsec", "", http.DefaultClient); err == nil {
			t.Errorf("%q was accepted", key)
		}
	}
}

func TestParseEvent(t *testing.T) {
	client, err := New("rk_test_x", "whsec", "", http.DefaultClient)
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
