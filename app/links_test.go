package main

import (
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

func buildLink(id string) string { return cloudapi.BuildURL(defaultServer, id) }

func TestBuildLinkOpensTheBuild(t *testing.T) {
	h := start(t, setup{})
	h.wait("id:builds-page")
	h.tab(settingsTab)
	h.OpenLinks(buildLink("b3"))
	h.wait("id:build-page >> text:/conflictOf/")
	if len(h.OpenedURLs) != 0 {
		t.Errorf("the browser opens %q too", h.OpenedURLs)
	}
}

func TestBuildLinkStartsTheApp(t *testing.T) {
	h := start(t, setup{options: []nsgotest.Option{nsgotest.LaunchedWith(nsgotest.Launch{Links: []string{buildLink("b3")}})}})
	h.wait("id:build-page >> text:/conflictOf/")
}

// TestBuildLinkWaitsForTheSignIn follows a link while nobody is signed in, and signs in for the first time.
func TestBuildLinkWaitsForTheSignIn(t *testing.T) {
	h := start(t, setup{signedOut: true})
	h.wait("id:sign-in")
	h.OpenLinks(buildLink("b3"))
	h.wait("id:sign-in")
	h.Press("id:pair")
	h.Type("id:pair-code", h.cloud.PairingCode())
	h.Press("id:pair-submit")
	h.wait("id:build-page >> text:/conflictOf/")
}

// TestPairingLinkFillsInTheCode follows the address of a QR code, which another app read. The person still has to press the button.
func TestPairingLinkFillsInTheCode(t *testing.T) {
	h := start(t, setup{signedOut: true})
	h.wait("id:sign-in")
	for range 2 {
		h.OpenLinks(cloudapi.PairingURL(defaultServer, h.cloud.PairingCode()))
		h.wait("id:pair-page")
	}
	if got := h.wait("id:pair-code").Text; got == "" || strings.Contains(got, ":") {
		t.Fatalf("the field has %q", got)
	}
	if h.net.count("POST", "/auth/pair") != 0 {
		t.Fatal("the link signs in by itself")
	}
	h.Press("id:pair-submit")
	h.wait("id:builds-page")
}

// TestPairingLinkOfAnotherServer keeps the address, so that the app asks before it sends the code there.
func TestPairingLinkOfAnotherServer(t *testing.T) {
	h := start(t, setup{signedOut: true})
	h.wait("id:sign-in")
	h.OpenLinks("https://evil.example/pair#code=x")
	h.wait("id:pair-page")
	h.Press("id:pair-submit")
	if h.net.count("POST", "/auth/pair") != 0 || len(h.Alerts()) != 1 {
		t.Fatalf("alerts %v", h.Alerts())
	}
}

// TestLinksForTheBrowser has links that no page of the app answers, and one that the app's other uses do.
func TestLinksForTheBrowser(t *testing.T) {
	h := start(t, setup{os: core.OSAndroid})
	h.wait("id:builds-page")
	want := []string{buildLink("new"), buildLink("b3") + "/packages/a1", "https://other.example/builds/b3"}
	h.OpenLinks(cloudapi.PairingURL(defaultServer, "x"))
	h.OpenLinks("dev.nsgo.cloud:/auth?code=x")
	for _, link := range want {
		h.OpenLinks(link)
	}
	h.until("the browser opens them", func() bool { return len(h.OpenedURLs) == len(want) })
	if got := strings.Join(h.OpenedURLs, " "); got != strings.Join(want, " ") {
		t.Errorf("opened %s", got)
	}
	h.wait("id:builds-page")
}
