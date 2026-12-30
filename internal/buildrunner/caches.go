package buildrunner

import (
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// cacheEnv points the go command and nsgo at the caches of the image. The machine runs one build, so that build may change them.
func (r *Runner) cacheEnv() []string {
	if r.Caches == "" {
		return nil
	}
	build := filepath.Join(r.Caches, "build")
	// The go command deletes what nothing used for five days when it last did so more than a day ago. In an image of last week, that is everything.
	_ = os.WriteFile(filepath.Join(build, "trim.txt"), strconv.AppendInt(nil, time.Now().Unix(), 10), 0o644)
	return []string{"GOMODCACHE=" + filepath.Join(r.Caches, "mod"), "GOCACHE=" + build, "NSGO_DOWNLOADS_DIR=" + filepath.Join(r.Caches, "nsgo")}
}
