package server

import (
	"slices"
	"strings"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	// errorGap is how many other lines can stand between two errors of one cause.
	errorGap = 3
	// linesBefore is how much of a failed log is open before its first error.
	linesBefore = 2
	// maxErrorText is how many lines the button copies.
	maxErrorText = 40
)

// logView is the log of a build as numbered lines.
type logView struct {
	// Earlier are the lines before those that show why a build failed. A page folds them.
	Earlier, Lines []logLine
	// Error is the text of the errors, to copy. It is empty when no line names one.
	Error string
	// Next is the id of the last line, after which a script goes on reading.
	Next string
}

type logLine struct {
	Number int
	Text   string
	// First marks the first error, which is the one to fix.
	First bool
	// Step marks the lines that say what the build does next.
	Step bool
}

// Count is the number of lines.
func (v logView) Count() int { return len(v.Earlier) + len(v.Lines) }

// readLog numbers the lines of a log. The excerpt is the marked part that shows why the build failed, and is empty for any other build.
func readLog(page cloudapi.LogPage, excerpt []store.BuildLogLine) logView {
	view, all := logView{Next: page.Next}, make([]logLine, 0, len(page.Lines))
	for i, line := range page.Lines {
		step := strings.HasPrefix(line.Text, "Running nsgo ") || strings.HasPrefix(line.Text, "Packages ready")
		all = append(all, logLine{Number: i + 1, Text: line.Text, Step: step})
	}
	view.Lines = all
	if len(excerpt) == 0 {
		return view
	}
	from := slices.IndexFunc(page.Lines, func(l cloudapi.LogLine) bool { return idOf(l.ID) >= excerpt[0].ID })
	if from < 0 {
		return view
	}
	first, last := firstError(all, from, min(from+len(excerpt), len(all)))
	open := from
	if first >= 0 {
		all[first].First = true
		text := []string{}
		for _, line := range all[first:min(last+1, first+maxErrorText)] {
			text = append(text, line.Text)
		}
		view.Error, open = strings.Join(text, "\n"), max(first-linesBefore, 0)
	}
	view.Earlier, view.Lines = all[:open], all[open:]
	return view
}

// firstError returns the first and the last line of the errors that ended a build, or -1. The part of the log from and to is around the last error. A compiler can name more errors than fit into it, so the search goes back over lines close to each other.
func firstError(lines []logLine, from, to int) (first, last int) {
	first, last = -1, -1
	for i := from; i < to; i++ {
		if errorLine.MatchString(lines[i].Text) {
			if first < 0 {
				first = i
			}
			last = i
		}
	}
	if first < 0 {
		return -1, -1
	}
	for i := first - 1; i >= 0 && first-i <= errorGap; i-- {
		if errorLine.MatchString(lines[i].Text) {
			first = i
		}
	}
	return first, last
}
