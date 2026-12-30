package launcher

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
)

func TestGCPPublishImageScript(t *testing.T) {
	t.Setenv("POLL_SECONDS", "0")
	t.Setenv("WAIT_SECONDS", "1")
	// Each machine shows its own console. The settings of the builder and of the trial go to the output.
	const gcloud = `case "$*" in
*' instances create '*) for a in "$@"; do case "$a" in --metadata-from-file=startup-script=*) cat "${a#*script=}" >&2;; esac; done;;
*get-serial-port-output*-build*) echo "startup-script: BUILD";;
*get-serial-port-output*-trial*) printf 'startup-script: TRIAL-BUILT linux_x64 with NSGo v0.8.0 with the caches: 12 s, 61 s after the machine started\nstartup-script: %s\n' "TRIED";;
*get-serial-port-output*-neighbour*) echo NEIGHBOUR-READY;;
*get-serial-port-output*) printf 'startup-script: PROBED\nstartup-script: PROBE-DONE\n';;
*' describe '*status*) echo TERMINATED;;
*' describe '*sourceImage*) echo debian-12-bookworm-v20261201;;
*' describe '*) echo 10.200.0.2;;
*' images list '*) printf 'newest\nsecond\nthird\nfourth\nfifth\n';;
esac
`
	run := func(build, tried, probed string) (string, []string, error) {
		stub := strings.NewReplacer("BUILD\"", build+"\"", "TRIED", tried, "PROBED", probed).Replace(gcloud)
		return runGCPScript(t, stub, "scripts/gcp-publish-image.sh", "demo", "us-central1-a")
	}
	const built, tried, isolated = "IMAGE-BUILD-OK", "TRIAL-OK", "PROBE-PASS neighbour: closed"

	out, calls, err := run(built, tried, isolated)
	if err != nil {
		t.Fatalf("a good image: %v\n%s", err, out)
	}
	created := regexp.MustCompile(`images create (nsgo-runner-[0-9a-f]{12}-\d{14}) .*--labels=commit=[0-9a-f]{40},protocol=(\d+),go=[\d-]+,nsgo=[\d-]+,nsgo-earlier=[\d-]+,base=debian-12-bookworm-v20261201$`)
	steps, image := []string{}, ""
	for _, call := range calls {
		if !strings.HasPrefix(call, "--project=demo --quiet compute ") {
			t.Errorf("a call may ask a question or reach another project: %s", call)
		}
		if match := created.FindStringSubmatch(call); match != nil {
			image = match[1]
			if match[2] != fmt.Sprint(buildrunner.Protocol) || strings.Contains(call, "family") {
				t.Errorf("the image is published before its trial or for another protocol: %s", call)
			}
		}
		for _, step := range []string{"instances create nsgo-runner-", "images create ", "instances create labic-probe-", "images update ", "images list ", "images delete ", "instances delete "} {
			if strings.Contains(call, step) {
				steps = append(steps, strings.Fields(call)[3]+" "+strings.Fields(call)[4])
			}
		}
		if strings.Contains(call, "instances create ") && (!strings.Contains(call, "--no-service-account --no-scopes") || !strings.Contains(call, "--no-address") || !strings.Contains(call, "--instance-termination-action=DELETE")) {
			t.Errorf("a machine has more rights than that of a build, or no end: %s", call)
		}
	}
	want := []string{
		"instances create", "images create", "instances create", // The builder, its image and the trial.
		"instances create", "instances create", "instances delete", // The check of the isolation.
		"images update", "images list", "images delete", "images delete",
		"instances delete", "instances delete",
	}
	if !slices.Equal(steps, want) {
		t.Fatalf("steps = %q", steps)
	}
	family := fmt.Sprintf("nsgo-runner-p%d", buildrunner.Protocol)
	for _, want := range []string{"images update " + image + " --family=" + family, "images delete fourth", "images delete fifth", "instances delete " + image + "-build", "instances delete " + image + "-trial"} {
		if !slices.ContainsFunc(calls, func(call string) bool { return strings.Contains(call, want) }) {
			t.Errorf("no call to %s", want)
		}
	}
	for _, want := range []string{
		"runuser -u builder --preserve-environment -- /usr/local/bin/labic-trial", "iptables -I OUTPUT -d 169.254.169.254", "--quota 1073741824 -j MARK",
		"TRIAL-BUILT linux_x64 with NSGo v0.8.0 with the caches: 12 s, 61 s after the machine started", "LABIC_BUILD_GCP_IMAGE=projects/demo/global/images/family/" + family + "\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the output has no %q", want)
		}
	}

	for name, results := range map[string][3]string{
		"a recipe that fails":              {"IMAGE-BUILD-FAILED", tried, isolated},
		"a recipe that says nothing":       {"still busy", tried, isolated},
		"a trial build that fails":         {built, "TRIAL-FAILED", isolated},
		"machines that are not isolated":   {built, tried, "PROBE-FAIL neighbour: open"},
		"a machine that never got to work": {built, "a kernel panic", isolated},
	} {
		out, calls, err := run(results[0], results[1], results[2])
		all := strings.Join(calls, "\n")
		if err == nil || strings.Contains(all, "--family=") || strings.Contains(out, "Published") {
			t.Errorf("%s was published: %v\n%s", name, err, all)
		}
		if strings.Contains(all, "images create ") != strings.Contains(all, "images delete nsgo-runner-") {
			t.Errorf("%s leaves an image", name)
		}
		for _, machine := range regexp.MustCompile(`instances create (nsgo-runner-\S+)`).FindAllStringSubmatch(all, -1) {
			if !strings.Contains(all, "instances delete "+machine[1]) {
				t.Errorf("%s leaves the machine %s", name, machine[1])
			}
		}
	}
}

// tryBuilds runs deploy/try-builds.sh with stand-ins for the go command and nsgo.
func tryBuilds(t *testing.T, nsgo string, args ...string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	for name, script := range map[string]string{
		"go":   `if [ "$1" = run ]; then shift 2; exec "$(dirname "$0")/nsgo" "$@"; fi`,
		"nsgo": "case \"$1\" in\nversion) echo 'nsgo v0.8.0'; exit;;\ninit) mkdir -p \"$6\"; exit;;\nesac\n" + nsgo,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/bash\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("../../deploy/try-builds.sh", args...)
	cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestTrialBuilds(t *testing.T) {
	const packages = "mkdir -p \"$5/releases\" && head -c 200000 /dev/zero >\"$5/releases/app\"\n"
	out, err := tryBuilds(t, packages, "-cold", "0.8.0", "linux_x64", "windows_x64")
	if err != nil || !strings.Contains(out, "TRIAL-BUILT linux_x64 with NSGo v0.8.0 without the caches: ") || !strings.Contains(out, "TRIAL-BUILT windows_x64") {
		t.Fatalf("%v\n%s", err, out)
	}
	for name, nsgo := range map[string]string{
		"nsgo fails":           packages + "exit 1\n",
		"nsgo makes nothing":   "",
		"nsgo makes no app":    "mkdir -p \"$5/releases\" && : >\"$5/releases/app\"\n",
		"the last build fails": packages + "[ \"$3\" = linux_x64 ]\n",
	} {
		if out, err := tryBuilds(t, nsgo, "-cold", "0.8.0", "linux_x64", "windows_x64"); err == nil {
			t.Errorf("%s: the trial passed:\n%s", name, out)
		}
	}
}

// TestRunnerImageWorkflow keeps the workflow that signs in to the cloud away from pull requests, whose authors could change what it runs.
func TestRunnerImageWorkflow(t *testing.T) {
	data, err := os.ReadFile("../../.github/workflows/runner-image.yml")
	if err != nil {
		t.Fatal(err)
	}
	workflow := string(data)
	_, triggers, _ := strings.Cut(workflow, "\non:\n")
	triggers, _, _ = strings.Cut(triggers, "\npermissions:\n")
	if triggers != "  push:\n    tags: ['v*']\n  workflow_dispatch:\n" {
		t.Errorf("the workflow starts on:\n%s", triggers)
	}
	for _, want := range []string{"if: needs.settings.outputs.complete == 'true'", "git merge-base --is-ancestor \"$GITHUB_SHA\" origin/main", "scripts/gcp-publish-image.sh"} {
		if !strings.Contains(workflow, want) {
			t.Errorf("the workflow has no %q", want)
		}
	}
	if strings.Contains(workflow, "secrets.") || strings.Count(workflow, "id-token: write") != 1 {
		t.Error("the workflow uses a stored key, or gives its identity to more than one job")
	}
}

// TestRunnerImageRecipe keeps the versions of the machines in one place, and their base images fixed.
func TestRunnerImageRecipe(t *testing.T) {
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join("../../deploy", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	docker := read("build-runner.Dockerfile")
	version := regexp.MustCompile(`(?m)^GO_VERSION=(\S+)$`).FindStringSubmatch(read("versions.env"))
	if version == nil || !strings.Contains(docker, "FROM golang:"+version[1]+"-") {
		t.Errorf("the runner is not compiled with Go %q of versions.env", version)
	}
	for _, line := range regexp.MustCompile(`(?m)^FROM .*$`).FindAllString(docker, -1) {
		if !regexp.MustCompile(`@sha256:[0-9a-f]{64}( AS \w+)?$`).MatchString(line) {
			t.Errorf("a base image can change: %s", line)
		}
	}
	for _, pattern := range []string{"../../deploy/*.sh", "../../scripts/*.sh"} {
		scripts, err := filepath.Glob(pattern)
		if err != nil || len(scripts) == 0 {
			t.Fatalf("%s: %q, %v", pattern, scripts, err)
		}
		for _, script := range scripts {
			if out, err := exec.Command("bash", "-n", script).CombinedOutput(); err != nil {
				t.Errorf("%s: %v\n%s", script, err, out)
			}
		}
	}
	for _, file := range []string{"build-runner.Dockerfile", "gcp-runner-image.sh"} {
		if !strings.Contains(read(file), "/runner-image.sh") {
			t.Errorf("%s does not use the recipe", file)
		}
	}
}
