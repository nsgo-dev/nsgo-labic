package main

import (
	"strings"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

// opened takes the addresses of the server that the system opens with the app, such as the one in an email or in the QR code on the Devices page.
func (a *app) opened(links []string) {
	a.link = links[len(links)-1]
	if a.phase.GetUntracked() != phaseStarting {
		a.follow()
	}
}

// follow opens the page of a.link. That of a build waits for a sign-in to its server. A code only fills in the form of the sign-in, because whoever made the link chose the account behind it. The browser opens every other page.
func (a *app) follow() {
	link := a.link
	if link == "" {
		return
	}
	a.link = ""
	s, signedOut := a.session.GetUntracked(), a.phase.GetUntracked() == phaseSignedOut
	if server, code, err := cloudapi.ParsePairingURL(link, plainLocal()); err == nil {
		if signedOut {
			if server != a.server.GetUntracked() {
				code = strings.TrimSpace(link)
			}
			a.pairing.Set(code)
		}
		return
	}
	server, build, err := cloudapi.ParseBuildURL(link, plainLocal())
	switch {
	case err == nil && signedOut && server == a.server.GetUntracked():
		a.link = link
	case err == nil && !signedOut && !s.demo && server == s.Server && a.phase.GetUntracked() == phaseSignedIn:
		a.showBuild(build)
	case strings.HasPrefix(link, "https://"):
		a.cx.OpenURL(link, nil)
	}
}

// showBuild opens a build on the Builds tab, once the account shows.
func (a *app) showBuild(id string) {
	set(a.tab, tabBuilds)
	if a.show != nil {
		a.show(id)
		return
	}
	a.target = id
}
