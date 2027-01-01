package webpush

import (
	"encoding/base64"
	"testing"
)

// The example of RFC 8291, section 5.
func TestOpenReadsTheExampleOfTheStandard(t *testing.T) {
	decode := func(text string) []byte {
		raw, err := base64.RawURLEncoding.DecodeString(text)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	keys := Keys{Private: decode("q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94"), Auth: decode("BTBZMqHH6r4Tts7J_aSIgg")}
	message := decode("DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN")
	got, err := keys.Open(message)
	if err != nil || string(got) != "When I grow up, I want to be a watermelon" {
		t.Fatalf("%q, %v", got, err)
	}
	subscription, err := keys.Subscription("https://push.example.net/push/JzLQ3raZJfFBR0aqvOMsLrt54w4rJUsV")
	if err != nil || subscription != `{"endpoint":"https://push.example.net/push/JzLQ3raZJfFBR0aqvOMsLrt54w4rJUsV","keys":{"p256dh":"BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4","auth":"BTBZMqHH6r4Tts7J_aSIgg"}}` {
		t.Errorf("subscription %s, %v", subscription, err)
	}

	other, err := NewKeys()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Open(message); err == nil {
		t.Error("other keys opened the message")
	}
	for _, size := range []int{0, 20, 21, 60, len(message) - 1} {
		if _, err := keys.Open(message[:size]); err == nil {
			t.Errorf("opened %d bytes of the message", size)
		}
	}
}
