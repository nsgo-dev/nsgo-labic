package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/mobile"
	"github.com/nsgo-dev/nsgo/ui"
	"github.com/nsgo-dev/nsgo/updater"

	"github.com/nsgo-dev/nsgo-labic/app/locales"
	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

var (
	errChecksum = errors.New("the package is not what the server described")
	errLink     = errors.New("the package link is not safe to use")
)

// installable reports whether this device can install a package of the build itself. A package for a store is signed for the store, and other systems install from the browser, as does a copy of the app from Google Play, whose build leaves out the permission.
func installable(cx *core.Scope, b cloudapi.Build, p cloudapi.Package) bool {
	return updater.CapabilityOf(cx).Managed != updater.ManagedStore && core.Untracked(cx, cx.Env().OS) == core.OSAndroid && b.Target == "android_arm64" && b.Channel == "" && strings.HasSuffix(strings.ToLower(p.Name), ".apk")
}

type installPhase int

const (
	installIdle installPhase = iota
	installAsking
	installDownloading
	installOpened
	installFailed
)

type installState struct {
	phase installPhase
	pkg   string
	// done is how much of the package arrived, from 0 to 100.
	done float32
	err  error
}

// installer downloads one package at a time, checks it and hands it to the system.
type installer struct {
	owner
	h     *shell
	build string
	state *core.Signal[installState]
	stop  context.CancelFunc
}

func newInstaller(cx *core.Scope, h *shell, build string) *installer {
	return &installer{owner: ownerOf(cx), h: h, build: build, state: core.NewSignalFunc(cx, installState{}, func(_, _ installState) bool { return false }), stop: func() {}}
}

func (i *installer) install(p cloudapi.Package) {
	mobile.CanInstallPackages(i.cx, func(allowed bool) {
		if !allowed {
			i.state.Set(installState{phase: installAsking, pkg: p.ID})
			return
		}
		i.download(p)
	})
}

// allow opens the system's setting, and goes on with the package when the user comes back having allowed it.
func (i *installer) allow(p cloudapi.Package) {
	mobile.OpenInstallSettings(i.cx, func(opened bool) {
		if !opened {
			i.state.Set(installState{phase: installFailed, pkg: p.ID, err: errors.New("the system setting did not open")})
		}
	})
}

// back runs when the app comes to the front again.
func (i *installer) back(find func(id string) (cloudapi.Package, bool)) {
	s := i.state.GetUntracked()
	if s.phase != installAsking {
		return
	}
	mobile.CanInstallPackages(i.cx, func(allowed bool) {
		if p, ok := find(s.pkg); ok && allowed {
			i.download(p)
		}
	})
}

func (i *installer) cancel() {
	i.stop()
	i.state.Set(installState{})
}

func (i *installer) download(p cloudapi.Package) {
	i.stop()
	ctx, stop := context.WithCancel(i.ctx)
	i.stop = stop
	i.state.Set(installState{phase: installDownloading, pkg: p.ID})
	dir, client := packageDir(i.cx), &http.Client{Transport: i.h.a.transport, CheckRedirect: noDowngrade}
	progress := func(done int64) {
		i.cx.Post(func() {
			if ctx.Err() == nil {
				i.state.Set(installState{phase: installDownloading, pkg: p.ID, done: float32(100 * done / max(p.Size, 1))})
			}
		})
	}
	run(owner{cx: i.cx, ctx: ctx}, func(ctx context.Context) (string, error) {
		link, err := i.h.s.client.PackageLink(ctx, i.build, p.ID, cloudapi.LinkInstall)
		if err != nil {
			return "", err
		}
		if link.SHA256 != p.SHA256 || link.Size != p.Size {
			return "", errChecksum
		}
		if strings.HasPrefix(i.h.s.Server, "https://") && !strings.HasPrefix(link.URL, "https://") {
			return "", errLink
		}
		return download(ctx, client, link, dir, progress)
	}, func(path string, err error) {
		if ctx.Err() != nil || i.h.a.heard(i.h.s, err) {
			return
		}
		stop()
		if err != nil {
			i.state.Set(installState{phase: installFailed, pkg: p.ID, err: err})
			return
		}
		mobile.InstallPackage(i.cx, path, func(started bool, err error) {
			if err != nil || !started {
				i.state.Set(installState{phase: installFailed, pkg: p.ID, err: fmt.Errorf("open the installer: %w", err)})
				return
			}
			i.state.Set(installState{phase: installOpened, pkg: p.ID})
		})
	})
}

func packageDir(cx *core.Scope) string { return filepath.Join(cx.CacheDir(), "packages") }

func noDowngrade(r *http.Request, via []*http.Request) error {
	if len(via) >= 5 || via[0].URL.Scheme == "https" && r.URL.Scheme != "https" {
		return errLink
	}
	return nil
}

// cleanPackages removes downloads that were left behind. The system's installer reads a package for as long as it asks the user, so a fresh one stays.
func cleanPackages(dir string, before time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil && info.ModTime().Before(before) {
			if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
				log.Print("remove an old package: ", err)
			}
		}
	}
}

// download stores a package in dir and returns its path once its checksum is right. What an earlier attempt stored is continued. The link carries its own permission, so no token goes with the request.
func download(ctx context.Context, client *http.Client, link cloudapi.PackageLink, dir string, progress func(int64)) (string, error) {
	if sum, err := hex.DecodeString(link.SHA256); err != nil || len(sum) != sha256.Size || link.Size <= 0 {
		return "", errChecksum
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, strings.ToLower(link.SHA256)+".apk")
	if check(path, link) == nil {
		return path, nil
	}
	part := path + ".part"
	if err := fetch(ctx, client, link, part, progress); err != nil {
		return "", err
	}
	if err := check(part, link); err != nil {
		return "", errors.Join(err, os.Remove(part))
	}
	return path, os.Rename(part, path)
}

func fetch(ctx context.Context, client *http.Client, link cloudapi.PackageLink, part string, progress func(int64)) error {
	file, err := os.OpenFile(part, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	have, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if have == link.Size {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link.URL, nil)
	if err != nil {
		return err
	}
	if have > 0 && have < link.Size {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusPartialContent && strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", have)):
	case resp.StatusCode == http.StatusOK:
		have = 0
	default:
		return fmt.Errorf("download the package: %s", resp.Status)
	}
	if err := file.Truncate(have); err != nil {
		return err
	}
	if _, err := file.Seek(have, io.SeekStart); err != nil {
		return err
	}
	last := time.Time{}
	buffer := make([]byte, 128<<10)
	for {
		n, err := resp.Body.Read(buffer)
		if have += int64(n); have > link.Size {
			return errors.Join(errChecksum, file.Truncate(0))
		}
		if _, err := file.Write(buffer[:n]); err != nil {
			return err
		}
		if time.Since(last) > 100*time.Millisecond {
			last = time.Now()
			progress(have)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if have < link.Size {
		return io.ErrUnexpectedEOF
	}
	return file.Close()
}

// check compares a file with what the server said about it.
func check(path string, link cloudapi.PackageLink) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, file)
	if err != nil {
		return err
	}
	if size != link.Size || !strings.EqualFold(hex.EncodeToString(hash.Sum(nil)), link.SHA256) {
		return errChecksum
	}
	return nil
}

// view is what stands under a package while it is being installed.
func (i *installer) view(cx *core.Scope, p cloudapi.Package) core.Node {
	m := locales.For(cx)
	phase := core.NewMemo(cx, func() installPhase {
		if s := i.state.Get(); s.pkg == p.ID {
			return s.phase
		}
		return installIdle
	})
	return core.Dynamic(func(cx *core.Scope) core.Node {
		var n notice
		switch phase.Get() {
		case installAsking:
			n = notice{symbol: "exclamationmark.shield.fill", icon: lucide.ShieldAlert, color: core.ColorWarning, bare: true, text: m.InstallAsk, testID: "install-ask",
				action: ui.Button{Text: m.InstallAllow(), Size: ui.SizeSmall, TestID: "install-allow", OnPress: func() { i.allow(p) }}}
		case installDownloading:
			return core.HStack(core.Style{Gap: 12, AlignItems: core.AlignCenter},
				ui.Progress{Label: m.Downloading(), TestID: "install-progress", Value: func() float32 { return i.state.Get().done }, Style: core.Style{FlexGrow: 1, FlexShrink: core.Shrink(1)}},
				ui.Button{Text: m.Cancel(), Variant: ui.ButtonGhost, Size: ui.SizeSmall, TestID: "install-cancel", OnPress: i.cancel})
		case installOpened:
			n = notice{symbol: "checkmark.circle.fill", icon: lucide.CircleCheck, color: core.ColorSuccess, bare: true, text: m.InstallOpened, testID: "install-opened"}
		case installFailed:
			n = trouble("install-failed", func() string { return i.problem(m, i.state.Get().err) })
			n.bare, n.action = true, ui.Button{Text: m.Retry(), Variant: ui.ButtonGhost, Size: ui.SizeSmall, TestID: "install-retry", OnPress: func() { i.install(p) }}
		default:
			return core.Group{}
		}
		return n
	})
}

func (i *installer) problem(m locales.Messages, err error) string {
	switch {
	case errors.Is(err, errChecksum), errors.Is(err, errLink):
		return m.InstallChecksum()
	case cloudapi.CodeOf(err) == cloudapi.CodeNotFound:
		return m.PackageGone()
	case cloudapi.CodeOf(err) != "":
		return describe(m, err)
	}
	return m.InstallFailed()
}
