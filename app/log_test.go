package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/cloudapi/sandbox"
)

func (h *harness) openLog(number string) {
	h.t.Helper()
	h.openBuild(number)
	h.Press("id:open-log")
	h.wait("id:log-page")
}

func TestLogFollows(t *testing.T) {
	h := start(t, setup{})
	h.openLog("4")
	h.wait("text:checkout")
	h.says("id:log-state", "Following")
	h.cloud.UpdateBuild("b4", nil, "\x1b[32mlink notes\x1b[0m")
	h.wait(`text:"link notes"`)
	h.cloud.UpdateBuild("b4", func(b *cloudapi.BuildDetail) { b.Status = cloudapi.BuildSucceeded }, "done")
	h.says("id:log-state", "Succeeded")
	h.wait(`text:"done"`)
}

func TestLogReconnects(t *testing.T) {
	h := start(t, setup{})
	h.openLog("4")
	h.wait("text:compile")
	h.net.set(lost)
	h.cloud.UpdateBuild("b4", nil, "while the line was down")
	h.says("id:log-state", "Reconnecting")
	h.net.set(nil)
	h.wait("text:while the line was down")
	h.says("id:log-state", "Following")
	if n := len(h.Query("text:checkout")); n != 1 {
		t.Errorf("the first line shows %d times after the connection came back", n)
	}
}

// TestLogRefused ends the following of a log that the user may no longer read. That is not a lost connection.
func TestLogRefused(t *testing.T) {
	h := start(t, setup{})
	h.openLog("4")
	h.wait("text:compile")
	h.net.refuse("/logs", http.StatusNotFound, cloudapi.CodeNotFound, "")
	h.cloud.UpdateBuild("b4", nil, "one more line")
	h.says("id:log-state", "It no longer exists")
}

func TestLogBeforeAndWithoutLines(t *testing.T) {
	cloud := team()
	build := func(id string, number int64, status cloudapi.BuildStatus) {
		cloud.AddBuild(cloudapi.BuildDetail{Build: cloudapi.Build{ID: id, Number: number, Workspace: "w1", Repository: "acme/notes", Ref: "main", Target: "linux_x64", Status: status, CreatedBy: "ada", CreatedAt: today}})
	}
	build("b5", 5, cloudapi.BuildQueued)
	build("b6", 6, cloudapi.BuildCancelled)
	h := start(t, setup{cloud: cloud})
	h.openLog("5")
	h.wait("id:log-waiting")
	cloud.UpdateBuild("b5", func(b *cloudapi.BuildDetail) { b.Status = cloudapi.BuildRunning }, "first line")
	h.wait("text:first line")
	h.Back()
	h.Back()
	h.openLog("6")
	h.wait("id:log-gone")
}

func TestLogError(t *testing.T) {
	h := start(t, setup{})
	h.openBuild("4")
	h.net.refuse("/logs", http.StatusInternalServerError, cloudapi.CodeInternal, "")
	h.Press("id:open-log")
	h.wait("id:log-page >> id:failure")
	h.net.set(nil)
	h.Press("id:log-page >> id:retry")
	h.wait("text:compile")
}

// longLog adds an ended build with lines of which one is an error.
func longLog(cloud *sandbox.Server, lines, bad int) {
	log := make([]string, lines)
	for i := range log {
		log[i] = fmt.Sprintf("line %d", i+1)
	}
	log[bad-1] = "error: line " + fmt.Sprint(bad) + " broke"
	cloud.AddBuild(cloudapi.BuildDetail{Build: cloudapi.Build{ID: "b5", Number: 5, Workspace: "w1", Repository: "acme/notes", Ref: "main", Target: "linux_x64", Status: cloudapi.BuildFailed, CreatedBy: "ada", CreatedAt: today}}, log...)
}

func TestLongLog(t *testing.T) {
	h := start(t, setup{})
	longLog(h.cloud, 1000, 750)
	h.wait("id:builds-page-scroll")
	h.PullToRefresh("id:builds-page-scroll")
	h.openLog("5")
	h.wait(`text:"line 1000"`)
	if h.Exists(`text:"line 701"`) {
		t.Error("the log does not open at its end")
	}

	// Older lines come in when they are asked for.
	h.ScrollTo("id:log-lines", core.Point{})
	h.until("older lines arrive", func() bool { return h.net.count(http.MethodGet, "/logs") > 1 })
	h.until("the whole log is there", func() bool {
		h.ScrollTo("id:log-lines", core.Point{})
		return h.Exists(`text:"line 1"`)
	})
	h.gone("id:log-earlier")

	h.choose("id:log-menu", "Go to the end")
	h.wait(`text:"line 1000"`)

	h.choose("id:log-menu", "Go to the last error")
	h.wait("text:error: line 750 broke")
}

func TestLogSearch(t *testing.T) {
	h := start(t, setup{})
	longLog(h.cloud, 200, 120)
	h.wait("id:builds-page-scroll")
	h.PullToRefresh("id:builds-page-scroll")
	h.openLog("5")
	h.wait(`text:"line 200"`)
	h.Type("id:log-search", "BROKE")
	h.until("one line is found", func() bool { return len(h.Query("id:log-line")) == 1 })

	// Copying takes what is found.
	h.choose("id:log-menu", "Copy the lines")
	h.until("the line is copied", func() bool { return h.Clipboard == "error: line 120 broke\n" })

	// Pressing the line shows what stands around it.
	h.Press("id:log-line")
	h.wait(`text:"line 121"`)
	h.until("the found line is on the screen", func() bool {
		y := h.Find("text:error: line 120 broke").WindowFrame().Origin.Y
		return y > 100 && y < 600
	})

	h.Type("id:log-search", "nowhere")
	h.wait("id:log-nothing")
	h.choose("id:log-menu", "Go to the last error")
	h.wait("text:error: line 120 broke")
	h.wait(`text:"line 121"`)
}

func TestLogCopyAndWrap(t *testing.T) {
	h := start(t, setup{})
	h.openLog("3")
	h.wait(`text:"failed"`)
	h.LongPress("text:sync.go:84")
	h.until("the line is copied", func() bool { return h.Clipboard == "sync.go:84: error: undefined: conflictOf" })
	h.choose("id:log-menu", "Wrap lines")
	h.until("the choice is kept", func() bool {
		text, _ := h.Storage().GetItem("wrap")
		return strings.Contains(text, "false")
	})
}

// TestLogStaysInMemory reads a log and looks for it on the device, where a log must not go.
func TestLogStaysInMemory(t *testing.T) {
	h := start(t, setup{})
	h.openLog("3")
	h.wait("text:sync.go:84")
	for _, key := range h.Storage().Keys() {
		if text, _ := h.Storage().GetItem(key); strings.Contains(text, "conflictOf") {
			t.Errorf("a line of the log is stored under %q", key)
		}
	}
}

// TestShortLogStartsAtTheTop reads a log that does not fill the page yet.
func TestShortLogStartsAtTheTop(t *testing.T) {
	h := start(t, setup{size: core.Size{Width: 402, Height: 874}})
	h.openLog("4")
	h.wait("text:compile")
	if y := h.Find("text:checkout").WindowFrame().Origin.Y; y > 220 {
		t.Errorf("the first line of a short log is at %v", y)
	}
	h.Press("id:log-menu")
	for _, item := range h.PopupMenu {
		if strings.HasPrefix(item.Label, "Go to") && !item.Disabled {
			t.Errorf("%q can be chosen in a short log without an error", item.Label)
		}
	}
	h.ClosePopup()

	// It fills the page and goes on. The end stays in sight.
	inSight := func(line string) {
		t.Helper()
		h.until(line+" is in sight", func() bool {
			found := h.Query(`text:"` + line + `"`)
			return len(found) == 1 && found[0].WindowFrame().Origin.Y > 200 && found[0].WindowFrame().Origin.Y < 850
		})
	}
	for i := range 80 {
		h.cloud.UpdateBuild("b4", nil, fmt.Sprintf("step %d", i))
	}
	inSight("step 79")
	h.cloud.UpdateBuild("b4", nil, "one more")
	inSight("one more")
}

// TestLogSearchAboveTheKeyboard looks for lines while the keyboard is up. What is found starts under the header, and clearing the search shows the end again.
func TestLogSearchAboveTheKeyboard(t *testing.T) {
	h := start(t, setup{size: core.Size{Width: 402, Height: 874}})
	longLog(h.cloud, 200, 120)
	h.wait("id:builds-page-scroll")
	h.PullToRefresh("id:builds-page-scroll")
	h.openLog("5")
	h.wait(`text:"line 200"`)
	env := h.setup.environment()
	env.KeyboardHeight = 358
	h.SetEnvironment(env)

	near := func(selector string) {
		t.Helper()
		h.until(selector+" is at the top", func() bool {
			found := h.Query(selector)
			return len(found) > 0 && found[0].WindowFrame().Origin.Y < 260
		})
	}
	h.Type("id:log-search", "BROKE")
	h.until("one line is found", func() bool { return len(h.Query("id:log-line")) == 1 })
	near("text:error: line 120 broke")
	h.Clear("id:log-search")
	h.Type("id:log-search", "nowhere")
	h.wait("id:log-nothing")
	near("id:log-nothing")
	h.Clear("id:log-search")
	h.Type("id:log-search", "line 1")
	near(`text:"line 1"`)
	h.Clear("id:log-search")
	h.wait(`text:"line 200"`)
}

// TestOneFollowerAtATime goes from a running build to its log and back. The phone follows the log once at any time.
func TestOneFollowerAtATime(t *testing.T) {
	h := start(t, setup{})
	// asked counts the requests for the log so far, and open those that still wait for more of it.
	asked := func() int { return h.net.count(http.MethodGet, "/logs") }
	open := func(from int) int {
		h.net.mu.Lock()
		defer h.net.mu.Unlock()
		n, i := 0, 0
		for _, r := range h.net.requests {
			if strings.HasSuffix(r.URL.Path, "/logs") {
				if i++; i > from && r.Context().Err() == nil {
					n++
				}
			}
		}
		return n
	}
	h.openBuild("4")
	h.wait("id:live >> text:compile")
	h.until("the page of the build follows the log", func() bool { return open(0) > 0 })
	onBuild := asked()
	h.Press("id:open-log")
	h.wait("id:log-page >> text:compile")
	h.until("only the page of the log follows it", func() bool { return open(0) > 0 && open(0) == open(onBuild) })
	onLog := asked()
	h.Back()
	h.until("only the page of the build follows it", func() bool { return open(0) > 0 && open(0) == open(onLog) })
	h.cloud.UpdateBuild("b4", nil, "link notes")
	h.wait("id:live >> text:link notes")
}

// TestLogErrors says which lines went wrong.
func TestLogErrors(t *testing.T) {
	h := start(t, setup{})
	h.openLog("3")
	h.wait(`text:"failed"`)
	if wrong, right := h.Find("text:sync.go:84").TextStyle.Color, h.Find(`text:"compile"`).TextStyle.Color; wrong == right {
		t.Error("an error looks like any other line")
	}
}
