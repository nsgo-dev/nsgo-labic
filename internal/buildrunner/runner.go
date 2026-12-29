package buildrunner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	// Security is the macOS security executable.
	Security string
	HTTP     *http.Client
}

type statusError struct {
	code int
	text string
}

func (e *statusError) Error() string { return "control plane answered " + e.text }

func isGone(err error) bool {
	var status *statusError
	return errors.As(err, &status) && status.code == http.StatusUnauthorized
}

// temporary reports whether the same request may work later: the network failed,
// or the control plane had a fault.
func temporary(err error) bool {
	var status *statusError
	if errors.As(err, &status) {
		return status.code >= 500 || status.code == http.StatusTooManyRequests
	}
	return err != nil
}

// retry repeats a request after temporary errors, for about fifteen seconds.
func retry(ctx context.Context, request func() error) error {
	for wait := time.Second; ; wait *= 2 {
		err := request()
		if !temporary(err) || wait > 8*time.Second {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
	}
}

func (r *Runner) request(ctx context.Context, method, path, token string, body io.Reader, size int64, header http.Header, into any) error {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(r.URL, "/")+path, body)
	if err != nil {
		return err
	}
	req.ContentLength = size
	for key, values := range header {
		req.Header[key] = values
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := r.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		message, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return &statusError{code: resp.StatusCode, text: resp.Status + ": " + strings.TrimSpace(string(message))}
	}
	if into == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(into)
}

func (r *Runner) post(ctx context.Context, path, token string, payload, into any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return r.request(ctx, http.MethodPost, path, token, bytes.NewReader(body), int64(len(body)), nil, into)
}

// Run claims the build, runs it and reports the result. The error covers the
// runner itself; a failed build is reported and returns nil.
func (r *Runner) Run(ctx context.Context) error {
	if r.HTTP == nil {
		r.HTTP = &http.Client{}
	}
	var spec Spec
	if err := r.post(ctx, ClaimPath, r.LaunchToken, struct{}{}, &spec); err != nil {
		return fmt.Errorf("claim the build: %w", err)
	}
	defer removeAll(r.WorkDir)

	buildCtx, cancel := context.WithTimeout(ctx, time.Duration(spec.MaxMinutes)*time.Minute)
	defer cancel()
	logs := newLogWriter(spec.Secrets, spec.Signing)
	send := func(ctx context.Context, lines []string) error {
		return r.post(ctx, LogsPath, spec.SessionToken, Logs{Lines: lines}, nil)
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
		}, cancel)
	}()

	machine, kills := filepath.Dir(r.WorkDir), memoryKills()
	fmt.Fprintln(logs, "Build machine:", machineState(machine))
	buildErr := r.build(buildCtx, spec, logs)
	fmt.Fprintln(logs, "Build machine at the end:", machineState(machine))
	if buildCtx.Err() == nil {
		buildErr = nameShortage(buildErr, logs.sawDiskFull(), memoryKills() > kills)
	}
	stopStream()
	<-streamDone
	result := Finish{Succeeded: buildErr == nil}
	if buildErr != nil {
		result.Reason = logs.mask.Replace(buildErr.Error())
		fmt.Fprintln(logs, "error:", result.Reason)
	}
	finishCtx, cancelFinish := context.WithTimeout(ctx, 2*time.Minute)
	defer cancelFinish()
	for batch := logs.take(true); len(batch) > 0; batch = logs.take(true) {
		if err := retry(finishCtx, func() error { return send(finishCtx, batch) }); err != nil {
			break
		}
	}
	// A repeated report of a build that has ended answers 401.
	report := func() error { return r.post(finishCtx, FinishPath, spec.SessionToken, result, nil) }
	if err := retry(finishCtx, report); err != nil && !isGone(err) {
		return fmt.Errorf("report the result: %w", err)
	}
	return nil
}

func (r *Runner) build(ctx context.Context, spec Spec, logs io.Writer) error {
	source, output := filepath.Join(r.WorkDir, "source"), filepath.Join(r.WorkDir, "output")
	home := filepath.Join(r.WorkDir, "home")
	for _, dir := range []string{source, output, home} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	for _, note := range spec.Notes {
		fmt.Fprintln(logs, note)
	}
	fmt.Fprintf(logs, "Fetching %s at %s\n", spec.Repository, spec.CommitSHA)
	if err := fetchSource(ctx, r.HTTP, spec, source); err != nil {
		return err
	}
	if err := checkSource(source); err != nil {
		return err
	}
	env, err := applySecrets(spec.Secrets, source)
	if err != nil {
		return err
	}
	// The build gets a clean environment: nothing of the runner's own leaks in.
	env = append(env, "HOME="+home, "TMPDIR="+os.TempDir(), "PATH="+os.Getenv("PATH"), "LANG=C.UTF-8", "CI=true")
	for _, name := range []string{"GOROOT", "GOPROXY", "GOFLAGS", "SSL_CERT_FILE", "NSGO_DOWNLOADS_DIR", "DEVELOPER_DIR"} {
		if value := os.Getenv(name); value != "" {
			env = append(env, name+"="+value)
		}
	}

	if err := initRepository(ctx, spec.Repository, source, env); err != nil {
		return err
	}
	appDir := filepath.Join(source, filepath.FromSlash(spec.AppDir))
	command, err := r.appNSGo(ctx, appDir, env, logs)
	if err != nil {
		return err
	}

	sign, err := r.prepareSigning(ctx, spec, env, logs)
	defer sign.close()
	if err != nil {
		return err
	}

	args := []string{"build", "-target", spec.Target, "-output", output}
	if spec.Channel != "" {
		args = append(args, "-channel", spec.Channel)
	}
	if sign.fetchProfiles {
		fmt.Fprintln(logs, "Running nsgo sign to get provisioning profiles from App Store Connect")
		if err := r.nsgo(ctx, command, appDir, append(slices.Clone(env), sign.fetchEnv...), logs, "sign", "-target", signing.AppleTarget(spec.Target), "."); err != nil {
			return err
		}
	}
	fmt.Fprintf(logs, "Running nsgo %s\n", strings.Join(append(args[:3:3], args[5:]...), " "))
	args = append(append(args, sign.args...), ".")
	if err := r.nsgo(ctx, command, appDir, append(slices.Clone(env), sign.env...), logs, args...); err != nil {
		return err
	}
	return r.upload(ctx, spec, filepath.Join(output, "releases"), logs)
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
			return errors.New("the build was stopped before it finished")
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
func (r *Runner) upload(ctx context.Context, spec Spec, dir string, logs io.Writer) error {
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
		if err := r.uploadFile(ctx, spec, path, name); err != nil {
			return fmt.Errorf("upload %s: %w", name, err)
		}
		fmt.Fprintln(logs, "Uploaded", name)
	}
	return nil
}

func (r *Runner) uploadFile(ctx context.Context, spec Spec, path, name string) error {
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
	header := http.Header{SHA256Header: {hex.EncodeToString(hash.Sum(nil))}, "Content-Type": {"application/octet-stream"}}
	attempts := 0
	return retry(ctx, func() error {
		attempts++
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return err
		}
		err := r.request(ctx, http.MethodPut, ArtifactPath+"?name="+url.QueryEscape(name), spec.SessionToken, io.NopCloser(file), size, header, nil)
		var status *statusError
		if attempts > 1 && errors.As(err, &status) && status.code == http.StatusConflict {
			// An earlier attempt was stored, but its answer was lost.
			return nil
		}
		return err
	})
}
