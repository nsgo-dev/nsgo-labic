package main

import (
	_ "embed"
	"sync"

	"github.com/nsgo-dev/nsgo/core"
)

//go:embed assets/mark.svg
var markSource []byte

// markSVG is the app's icon with round corners, for the welcome page.
var markSVG = sync.OnceValue(func() *core.SVG { return core.MustParseSVG(markSource) })
