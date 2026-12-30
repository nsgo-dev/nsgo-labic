package main

import (
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func TestAllowCommand(t *testing.T) {
	ctx, st := t.Context(), store.NewMemory()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	official, bob := config.Config{Edition: config.Official}, githubclient.User{ID: 2, Login: "bob"}
	run := func(cfg config.Config, account githubclient.User, note string, revoke bool) string {
		t.Helper()
		out := &strings.Builder{}
		if err := changeAccess(ctx, out, st, cfg, account, note, revoke, now); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if out := run(official, bob, "beta", false); out != "bob (2) can sign in\n" {
		t.Fatalf("allow = %q", out)
	}
	if out := run(config.Config{Edition: config.Community}, bob, "", false); !strings.Contains(out, "LABIC_EDITION is community") {
		t.Fatalf("allow in the community edition = %q", out)
	}
	run(official, githubclient.User{ID: 3, Login: "carol"}, "", true)
	out := &strings.Builder{}
	if err := listAccess(ctx, out, st); err != nil || out.String() != "bob\t2\tallowed 2026-12-30\tbeta\ncarol\t3\trevoked 2026-12-30\t\n" {
		t.Fatalf("list = %q, %v", out, err)
	}
}
