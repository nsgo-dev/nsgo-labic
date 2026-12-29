// Command app is NSGo Cloud on a phone: it follows builds, reads their logs, starts, cancels and repeats them, and installs packages on Android.
package main

import (
	"net/http"

	"github.com/nsgo-dev/nsgo"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/systemproxy"
)

func main() { nsgo.Run(Root) }

// Root is the app, talking to real servers.
func Root(cx *core.Scope) core.Node {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = systemproxy.ForRequest
	return newApp(cx, transport).view()
}
