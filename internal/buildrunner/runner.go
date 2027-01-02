package buildrunner

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/signing"
)

// Runner runs exactly one build and returns.
type Runner struct {
	URL         string
	LaunchToken string
	// WorkDir holds the source, caches and packages. It is deleted at the end.
	WorkDir string
	// Command is the nsgo executable, and Go the go command.
	Command string
	Go      string
	// Security is the macOS security executable. It is empty on other systems, where nsgo signs with the files of the certificates.
	Security string
	// Caches is the directory of the image with modules, compiled packages and nsgo's downloads, or empty.
	Caches string
	// Version names the build machine image in the log.
	Version string
	HTTP    *http.Client
}

var errStopped = errors.New("the build was stopped before it finished")

// Run claims the build, runs it and reports the result. The error covers the
// runner itself; a failed build is reported and returns nil.
func (r *Runner) Run(ctx context.Context) error {
	if r.HTTP == nil {
		r.HTTP = newHTTPClient()
	}
	session := rand.Text() + rand.Text()
	spec, err := r.claim(ctx, session)
	if err != nil {
		return fmt.Errorf("claim the build: %w", err)
	}
	defer removeAll(r.WorkDir)

	// The packages may need longer than the build when the control plane or the storage is away at its end.
	runCtx, lost := context.WithCancel(ctx)
	defer lost()
	buildCtx, cancel := context.WithTimeout(runCtx, time.Duration(spec.MaxMinutes)*time.Minute)
	defer cancel()
	logs := newLogWriter(spec, session, r.LaunchToken)
	send := func(ctx context.Context, lines []string) error {
		return r.post(ctx, LogsPath, session, Logs{Lines: lines}, nil)
	}
	streamCtx, stopStream := context.WithCancel(ctx)
	defer stopStream()
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		logs.stream(streamCtx, func(lines []string) error {
			// The end of the build must not cut off a request.
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			return send(ctx, lines)
		}, lost)
	}()

	machine, kills := filepath.Dir(r.WorkDir), memoryKills()
	fmt.Fprintln(logs, "Build machine:", machineState(machine))
	if r.Version != "" {
		fmt.Fprintln(logs, "Build machine image:", r.Version)
	}
	releases, buildErr := r.build(buildCtx, spec, logs)
	if buildErr == nil {
		end := time.Now().Add(callTime)
		if deadline, _ := buildCtx.Deadline(); deadline.After(end) {
			end = deadline
		}
		uploadCtx, cancel := context.WithDeadline(runCtx, end)
		buildErr = r.upload(uploadCtx, session, releases, logs)
		cancel()
	}
	fmt.Fprintln(logs, "Build machine at the end:", machineState(machine))
	if buildCtx.Err() == nil {
		buildErr = nameShortage(buildErr, logs.sawDiskFull(), memoryKills() > kills)
	}
	stopStream()
	<-streamDone
	result := Finish{Succeeded: buildErr == nil, SentBytes: sentBytes("/sys/class/net")}
	if buildErr != nil {
		result.Reason = logs.mask.text(buildErr.Error())
		fmt.Fprintln(logs, "error:", result.Reason)
	}
	// The result matters more than the rest of the log, so the log cannot use up its time.
	logCtx, cancelLogs := context.WithTimeout(ctx, callTime/2)
	defer cancelLogs()
	for batch := logs.take(true); len(batch) > 0; batch = logs.take(true) {
		if err := retry(logCtx, callTime, func() error { return send(logCtx, batch) }); err != nil {
			break
		}
	}
	// A repeated report of a build that has ended answers 401.
	report := func() error { return r.post(ctx, FinishPath, session, result, nil) }
	if err := retry(ctx, callTime, report); err != nil && !isGone(err) {
		return fmt.Errorf("report the result: %w", err)
	}
	return nil
}

// claim gets the build and then starts it. Until the start is confirmed, nobody but this runner can use the launch token, and nothing of the customer runs.
func (r *Runner) claim(ctx context.Context, session string) (Spec, error) {
	claim := Claim{Protocol: Protocol, SessionToken: session}
	var spec Spec
	if err := retry(ctx, claimTime, func() error {
		spec = Spec{}
		return r.post(ctx, ClaimPath, r.LaunchToken, claim, &spec)
	}); err != nil {
		return Spec{}, err
	}
	if spec.Protocol != Protocol {
		return Spec{}, fmt.Errorf("the control plane speaks protocol %d of the runner API and this machine %d: use a build machine image of the same release", spec.Protocol, Protocol)
	}
	return spec, retry(ctx, claimTime, func() error { return r.post(ctx, StartPath, r.LaunchToken, claim, nil) })
}

// build returns the directory of the packages.
func (r *Runner) build(ctx context.Context, spec Spec, logs io.Writer) (string, error) {
	source, output := filepath.Join(r.WorkDir, "source"), filepath.Join(r.WorkDir, "output")
	home := filepath.Join(r.WorkDir, "home")
	for _, dir := range []string{source, output, home} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", err
		}
	}
	for _, note := range spec.Notes {
		fmt.Fprintln(logs, note)
	}
	for _, name := range shortSecrets(spec) {
		fmt.Fprintf(logs, "Warning: %s has less than %d characters, so this log does not hide it\n", name, MinSecret)
	}
	// The build gets a clean environment: nothing of the runner's own leaks in.
	env := []string{"HOME=" + home, "TMPDIR=" + os.TempDir(), "PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "CI=true"}
	for _, name := range []string{"GOROOT", "GOPROXY", "GOFLAGS", "SSL_CERT_FILE", "NSGO_DOWNLOADS_DIR", "DEVELOPER_DIR"} {
		if value := os.Getenv(name); value != "" {
			env = append(env, name+"="+value)
		}
	}
	env = append(env, r.cacheEnv()...)
	if err := r.stopTelemetry(ctx, home, env); err != nil {
		return "", err
	}
	appDir := filepath.Join(source, filepath.FromSlash(spec.AppDir))
	missing, err := r.fetch(ctx, spec, source, appDir, env, logs)
	if err != nil {
		return "", err
	}
	// The app's own variables come first, because the last of two values counts.
	secrets, err := applySecrets(spec.Secrets, source)
	if err != nil {
		return "", err
	}
	env = slices.Concat(secrets, env, []string{"GOPRIVATE=" + privateModules(spec)})
	command, err := r.appNSGo(ctx, appDir, env, logs)
	if err != nil {
		return "", err
	}

	sign, err := r.prepareSigning(ctx, spec, env, logs)
	defer sign.close()
	if err != nil {
		return "", err
	}

	args := []string{"build", "-target", spec.Target, "-output", output}
	if spec.Channel != "" {
		args = append(args, "-channel", spec.Channel)
	}
	if sign.fetchProfiles {
		fmt.Fprintln(logs, "Running nsgo sign to get provisioning profiles from App Store Connect")
		if err := r.nsgo(ctx, command, appDir, append(slices.Clone(env), sign.fetchEnv...), logs, "sign", "-target", signing.AppleTarget(spec.Target), "."); err != nil {
			return "", err
		}
	}
	started := time.Now()
	fmt.Fprintf(logs, "Running nsgo %s\n", strings.Join(append(args[:3:3], args[5:]...), " "))
	args = append(append(args, sign.args...), ".")
	if err := r.nsgo(ctx, command, appDir, append(slices.Clone(env), sign.env...), logs, args...); err != nil {
		if missing != nil && ctx.Err() == nil {
			return "", fmt.Errorf("%w. Before that, the Go modules could not be downloaded: %w", err, missing)
		}
		return "", err
	}
	fmt.Fprintf(logs, "Packages ready: nsgo took %s%s\n", seconds(time.Since(started)), sinceBoot())
	return filepath.Join(output, "releases"), nil
}

// fetch downloads the source and its Go modules, and then makes the token useless, so that code from the repository never runs while it is valid. missing says why a module could not be downloaded, which matters only to a build that needs it.
func (r *Runner) fetch(ctx context.Context, spec Spec, source, appDir string, env []string, logs io.Writer) (missing, err error) {
	relay, err := newRelay(r.HTTP, spec)
	if err != nil {
		return nil, err
	}
	f := fetcher{relay: relay, env: slices.Concat(env, relay.env(), []string{"GOPRIVATE=" + privateModules(spec), "GOVCS=*:git"})}
	fmt.Fprintf(logs, "Fetching %s at %s\n", spec.Repository, spec.CommitSHA)
	started := time.Now()
	if err = f.source(ctx, spec, source); err == nil {
		fmt.Fprintf(logs, "Fetched the source in %s\n", seconds(time.Since(started)))
		started = time.Now()
		if missing = f.modules(ctx, r.Go, appDir); missing != nil {
			fmt.Fprintln(logs, "Downloading the Go modules failed:", missing)
		} else {
			fmt.Fprintf(logs, "Downloaded the Go modules in %s\n", seconds(time.Since(started)))
		}
	}
	relay.close()
	if revokeErr := retry(ctx, claimTime, func() error { return revoke(ctx, r.HTTP, spec) }); err == nil {
		err = revokeErr
	}
	return missing, err
}

// stopTelemetry turns the go command's telemetry off for the build. In a new home directory, the first go command would start a process of its own session for it, which outlives the build and writes there while the directory is removed.
func (r *Runner) stopTelemetry(ctx context.Context, home string, env []string) error {
	cmd := exec.CommandContext(ctx, r.Go, "telemetry", "off")
	cmd.Dir, cmd.Env = home, env
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go telemetry off failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// nsgo runs the command that appNSGo returned in the app's directory.
func (r *Runner) nsgo(ctx context.Context, command []string, dir string, env []string, logs io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, command[0], append(slices.Clone(command[1:]), args...)...)
	cmd.Dir = dir
	cmd.Env, cmd.Stdout, cmd.Stderr = env, logs, logs
	killTree(cmd)
	// Without a delay, a child that keeps the output open would block Wait.
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return errStopped
		}
		return fmt.Errorf("nsgo %s failed: %w", args[0], err)
	}
	return nil
}

// removeAll deletes dir with everything in it. The go command can leave read-only
// directories in its module cache, and those cannot be emptied.
func removeAll(dir string) {
	if os.RemoveAll(dir) == nil {
		return
	}
	_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			err = os.Chmod(path, 0o700)
		}
		return err
	})
	os.RemoveAll(dir)
}

// applySecrets writes file secrets into the source and returns the variables.
// os.Root stops a link in the repository from redirecting a file elsewhere.
func applySecrets(secrets []Secret, source string) ([]string, error) {
	root, err := os.OpenRoot(source)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	env := []string{}
	for _, secret := range secrets {
		switch secret.Kind {
		case SecretEnv:
			env = append(env, secret.Name+"="+string(secret.Value))
		case SecretFile:
			name := filepath.FromSlash(secret.Name)
			if err := makeParent(root, name, 0o700); err != nil {
				return nil, fmt.Errorf("write signing file %s: %w", secret.Name, err)
			}
			if err := writeFile(root, name, bytes.NewReader(secret.Value), 0o600); err != nil {
				return nil, fmt.Errorf("write signing file %s: %w", secret.Name, err)
			}
		default:
			return nil, fmt.Errorf("unknown secret kind %q", secret.Kind)
		}
	}
	return env, nil
}

// upload sends every file of the release folder except nsgo's own hidden files,
// such as .version. Files in subfolders get their path as a name, with
// underscores.
func (r *Runner) upload(ctx context.Context, session, dir string, logs io.Writer) error {
	files := []string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() && !strings.HasPrefix(entry.Name(), ".") {
			files = append(files, path)
		}
		return err
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if len(files) == 0 {
		return errors.New("the build made no packages")
	}
	if len(files) > MaxArtifacts {
		return fmt.Errorf("the build made %d files, more than the limit of %d", len(files), MaxArtifacts)
	}
	for _, path := range files {
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		name = strings.ReplaceAll(filepath.ToSlash(name), "/", "_")
		signer, err := signerOf(path)
		if err != nil && !errors.Is(err, errNoSigner) {
			fmt.Fprintf(logs, "Could not read the signature of %s: %v\n", name, err)
		}
		if err := r.uploadFile(ctx, session, path, name, signer); err != nil {
			return fmt.Errorf("upload %s: %w", name, err)
		}
		if signer != nil {
			fmt.Fprintf(logs, "Uploaded %s, signed by %s\n", name, signer.Name)
		} else {
			fmt.Fprintln(logs, "Uploaded", name)
		}
	}
	return nil
}

// uploadFile announces the package, sends it to where the control plane says and has it checked. The steps are repeated together, because the control plane or the bucket can lose any of them.
func (r *Runner) uploadFile(ctx context.Context, session, path, name string, signer *Signer) error {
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
	if size > MaxArtifactBytes {
		return errors.New("the file is over the size limit")
	}
	upload := Upload{Name: name, Size: size, SHA256: hex.EncodeToString(hash.Sum(nil)), Signer: signer}
	return retry(ctx, callTime, func() error {
		var grant Grant
		if err := r.post(ctx, UploadPath, session, upload, &grant); err != nil || grant.Stored {
			return err
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return permanentError{err}
		}
		service, address, header := "the package storage", grant.URL, grant.Headers
		if address == "" {
			service, address, header = controlPlane, r.address(ArtifactPath+"?name="+url.QueryEscape(name)), map[string]string{"Authorization": "Bearer " + session}
		}
		sendErr := r.put(ctx, service, address, header, file, size)
		// Only the answer may be missing. And after a fault of the storage, the control plane has to see it, because such a build is not charged.
		err := r.post(ctx, CommitPath, session, Commit{Name: name}, nil)
		if sendErr != nil && err != nil && !temporary(err) && !isGone(err) {
			return sendErr
		}
		return err
	})
}
