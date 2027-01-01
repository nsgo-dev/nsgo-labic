// Command app is NSGo Cloud on a phone: it follows builds, reads their logs, starts, cancels and repeats them, and installs packages on Android.
package main

import (
	"net/http"

	"github.com/nsgo-dev/nsgo"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/mobile"
	"github.com/nsgo-dev/nsgo/systemproxy"
)

func main() {
	mobile.OnPush(hearPush(viaProxy()))
	nsgo.Run(Root)
}

// Root is the app, talking to real servers.
func Root(cx *core.Scope) core.Node { return newApp(cx, viaProxy()).view() }

func viaProxy() http.RoundTripper {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = systemproxy.ForRequest
	return transport
}
