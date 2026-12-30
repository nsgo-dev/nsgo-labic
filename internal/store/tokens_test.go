package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMemoryAPITokens(t *testing.T)   { testAPITokens(t, NewMemory()) }
func TestPostgresAPITokens(t *testing.T) { testAPITokens(t, testStore(t)) }

func testAPITokens(t *testing.T, st Store) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	gone := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v", what, err)
		}
	}
	alice, err := st.UpsertUser(ctx, 1, "alice", "", "")
	must(err)
	bob, err := st.UpsertUser(ctx, 2, "bob", "", "")
	must(err)

	signIn := APICode{
		Kind: CodeSignIn, UserID: alice.ID, Scopes: []string{"read", "build"}, Client: "app", Name: "Phone", RedirectURI: "dev.nsgo.cloud:/auth",
		Challenge: "c", ExpiresAt: now.Add(time.Minute),
	}
	pairing := APICode{Kind: CodePairing, UserID: alice.ID, Scopes: []string{"read"}, ExpiresAt: now.Add(5 * time.Minute)}
	must(st.SaveAPICode(ctx, "code", signIn, now))
	_, err = st.TakeAPICode(ctx, "code", CodePairing, now)
	gone("a sign-in code as a pairing code", err)
	var taken atomic.Int32
	var wait sync.WaitGroup
	for range 8 {
		wait.Go(func() {
			got, err := st.TakeAPICode(ctx, "code", CodeSignIn, now)
			if err == nil {
				taken.Add(1)
				if got.UserID != alice.ID || !slices.Equal(got.Scopes, signIn.Scopes) || got.Challenge != "c" || got.RedirectURI != signIn.RedirectURI || got.Name != "Phone" {
					t.Errorf("code = %+v", got)
				}
			} else if !errors.Is(err, ErrNotFound) {
				t.Error(err)
			}
		})
	}
	wait.Wait()
	if taken.Load() != 1 {
		t.Errorf("%d clients took one code", taken.Load())
	}
	must(st.SaveAPICode(ctx, "late", signIn, now))
	_, err = st.TakeAPICode(ctx, "late", CodeSignIn, signIn.ExpiresAt)
	gone("an expired code", err)

	other := pairing
	other.UserID = bob.ID
	must(st.SaveAPICode(ctx, "pair-1", pairing, now))
	must(st.SaveAPICode(ctx, "pair-bob", other, now))
	must(st.SaveAPICode(ctx, "sign-in", signIn, now))
	must(st.SaveAPICode(ctx, "pair-2", pairing, now))
	_, err = st.TakeAPICode(ctx, "pair-1", CodePairing, now)
	gone("a replaced pairing code", err)
	for hash, kind := range map[string]string{"pair-2": CodePairing, "pair-bob": CodePairing, "sign-in": CodeSignIn} {
		_, err = st.TakeAPICode(ctx, hash, kind, now)
		must(err)
	}

	create := func(user User, hash string, used time.Time) APIToken {
		t.Helper()
		token, err := st.CreateAPIToken(ctx, hash, APIToken{
			UserID: user.ID, Name: hash, Client: "app", Scopes: []string{"read"}, CreatedAt: used, LastUsedAt: used, ExpiresAt: used.Add(90 * 24 * time.Hour),
		})
		must(err)
		return token
	}
	phone, stranger := create(alice, "phone", now), create(bob, "stranger", now)
	if got, err := st.APITokenByHash(ctx, "phone", now); err != nil || got.ID != phone.ID || got.UserID != alice.ID || !slices.Equal(got.Scopes, []string{"read"}) {
		t.Fatalf("token = %+v, %v", got, err)
	}
	_, err = st.APITokenByHash(ctx, "phone", phone.ExpiresAt)
	gone("an expired token", err)
	later := now.Add(24 * time.Hour)
	must(st.UseAPIToken(ctx, phone.ID, later, later.Add(90*24*time.Hour)))
	// A slower request that began before must not take time away.
	must(st.UseAPIToken(ctx, phone.ID, now, now.Add(time.Hour)))
	if got, err := st.APITokenByHash(ctx, "phone", phone.ExpiresAt); err != nil || !got.LastUsedAt.Equal(later) {
		t.Errorf("used token = %+v, %v", got, err)
	}
	_, err = st.DeleteAPIToken(ctx, bob.ID, phone.ID)
	gone("a token of another person", err)

	device := func(token APIToken, id, push string) APIDevice {
		return APIDevice{ID: id, UserID: token.UserID, TokenID: token.ID, Platform: "ios", Environment: "sandbox", PushToken: push, Language: "en", Events: []string{}}
	}
	devices := func(user User, want ...string) {
		t.Helper()
		got, err := st.APIDevicesByUser(ctx, user.ID)
		must(err)
		pushes := []string{}
		for _, d := range got {
			pushes = append(pushes, d.PushToken)
		}
		if !slices.Equal(pushes, append([]string{}, want...)) {
			t.Errorf("devices of %s = %v, want %v", user.Login, pushes, want)
		}
	}
	must(st.SaveAPIDevice(ctx, device(phone, "one", "p1")))
	must(st.SaveAPIDevice(ctx, device(phone, "one", "p2")))
	devices(alice, "p2")
	must(st.SaveAPIDevice(ctx, device(phone, "two", "p3")))
	devices(alice, "p3")
	must(st.SaveAPIDevice(ctx, device(stranger, "two", "p3")))
	devices(alice)
	devices(bob, "p3")
	gone("a device of another person", st.DeleteAPIDevice(ctx, alice.ID, "two"))
	must(st.SaveAPIDevice(ctx, device(phone, "one", "p1")))
	if ended, err := st.DeleteAPIToken(ctx, alice.ID, phone.ID); err != nil || ended.Name != "phone" {
		t.Errorf("ended %+v, %v", ended, err)
	}
	devices(alice)
	_, err = st.APITokenByHash(ctx, "phone", now)
	gone("a revoked token", err)
	must(st.UseAPIToken(ctx, phone.ID, later, later.Add(time.Hour)))
	_, err = st.DeleteAPIToken(ctx, alice.ID, phone.ID)
	gone("a token revoked twice", err)
	must(st.DeleteAPIDevice(ctx, bob.ID, "two"))
	devices(bob)

	for i := range MaxAPITokens + 1 {
		create(alice, "many-"+strconv.Itoa(i), now.Add(time.Duration(i)*time.Second))
	}
	tokens, err := st.APITokensByUser(ctx, alice.ID, now)
	must(err)
	if len(tokens) != MaxAPITokens || tokens[0].Name != "many-"+strconv.Itoa(MaxAPITokens) || tokens[len(tokens)-1].Name != "many-1" {
		t.Errorf("%d tokens, from %s to %s", len(tokens), tokens[0].Name, tokens[len(tokens)-1].Name)
	}
	if tokens, err := st.APITokensByUser(ctx, bob.ID, now); err != nil || len(tokens) != 1 {
		t.Errorf("tokens of bob = %+v, %v", tokens, err)
	}
}
