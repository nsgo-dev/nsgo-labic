package launcher

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runGCPScript runs a script of the repository with a stand-in for gcloud, and returns the output and the stand-in's calls.
func runGCPScript(t *testing.T, gcloud, script string, args ...string) (string, []string, error) {
	t.Helper()
	dir := t.TempDir()
	stub := "#!/bin/bash\necho \"$*\" >>\"$STATE/calls\"\n" + gcloud
	if err := os.WriteFile(filepath.Join(dir, "gcloud"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join("..", "..", filepath.FromSlash(script)), args...)
	cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "STATE="+dir)
	out, runErr := cmd.CombinedOutput()
	calls, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(out), strings.Split(strings.TrimSpace(string(calls)), "\n"), runErr
}

func TestGCPNetworkScript(t *testing.T) {
	const exists = "case \"$*\" in *' describe '*) exit %;; esac\n"
	changes := func(state string) []string {
		out, calls, err := runGCPScript(t, strings.Replace(exists, "%", state, 1), "deploy/gcp-network.sh", "demo", "us-central1")
		if err != nil || !strings.Contains(out, "LABIC_BUILD_GCP_NETWORK=nsgo-builds\n") {
			t.Fatalf("network script: %v\n%s", err, out)
		}
		var changes []string
		for _, call := range calls {
			if !strings.HasPrefix(call, "--project=demo --quiet ") {
				t.Errorf("a call may ask a question or reach another project: %s", call)
			}
			if strings.Contains(call, " create ") || strings.Contains(call, " update ") {
				changes = append(changes, strings.TrimPrefix(call, "--project=demo --quiet compute "))
			}
		}
		return changes
	}
	rules := []string{
		"--priority=100 --rules=all --source-ranges=0.0.0.0/0",
		"--priority=100 --rules=all --destination-ranges=10.0.0.0/8,100.64.0.0/10,169.254.0.0/16,172.16.0.0/12,192.168.0.0/16,240.0.0.0/4",
		"--priority=200 --rules=tcp:80,tcp:443 --destination-ranges=0.0.0.0/0",
		"--priority=1000 --rules=all --destination-ranges=0.0.0.0/0",
	}
	heads := []string{
		"firewall-rules create nsgo-builds-deny-ingress --network=nsgo-builds --direction=INGRESS --action=DENY ",
		"firewall-rules create nsgo-builds-deny-internal --network=nsgo-builds --direction=EGRESS --action=DENY ",
		"firewall-rules create nsgo-builds-allow-web --network=nsgo-builds --direction=EGRESS --action=ALLOW ",
		"firewall-rules create nsgo-builds-deny-egress --network=nsgo-builds --direction=EGRESS --action=DENY ",
	}
	first := changes("1")
	if len(first) != 8 || !strings.HasPrefix(first[0], "networks create nsgo-builds --subnet-mode=custom") ||
		// The rules have no IPv6 ranges, so machines must not get such an address.
		!strings.HasPrefix(first[5], "networks subnets create ") || !strings.Contains(first[5], " --stack-type=IPV4_ONLY ") || !strings.Contains(first[5], "--enable-flow-logs") ||
		!strings.HasPrefix(first[6], "routers create ") || !strings.HasPrefix(first[7], "routers nats create ") {
		t.Fatalf("a new project:\n%s", strings.Join(first, "\n"))
	}
	for i, rule := range rules {
		// The rules exist before the subnet, which machines need. They name no machines, so they are also for those with a public address.
		if first[i+1] != heads[i]+rule {
			t.Errorf("rule %d = %s", i, first[i+1])
		}
	}
	again := changes("0")
	if len(again) != 6 {
		t.Fatalf("a second run:\n%s", strings.Join(again, "\n"))
	}
	for i, rule := range rules {
		if !strings.HasPrefix(again[i], "firewall-rules update ") || !strings.HasSuffix(again[i], "--no-disabled "+rule) {
			t.Errorf("a second run does not restore rule %d: %s", i, again[i])
		}
	}
	if _, calls, err := runGCPScript(t, "", "deploy/gcp-network.sh", "demo", "us-central1", "default"); err == nil || calls[0] != "" {
		t.Errorf("the default network was accepted: %q", calls)
	}
}

func TestGCPProbeScript(t *testing.T) {
	// The console of the neighbour differs from the console of the machine with the checks.
	const gcloud = `case "$*" in
*' create '*-neighbour*) ;;
*' create '*) for a in "$@"; do case "$a" in --metadata-from-file=startup-script=*) cat "${a#*script=}" >&2;; esac; done;;
*get-serial-port-output*-neighbour*) echo NEIGHBOUR-READY;;
*get-serial-port-output*) printf 'startup-script: PROBE-PASS metadata server: closed\nstartup-script: %s\nstartup-script: PROBE-DONE\n' "LAST" ;;
*describe*) echo 10.200.0.2;;
esac
`
	run := func(last string) (string, []string, error) {
		return runGCPScript(t, strings.Replace(gcloud, "LAST", last, 1), "scripts/gcp-probe.sh", "demo", "us-central1-a", "projects/demo/global/images/i")
	}
	out, calls, err := run("PROBE-PASS neighbour: closed")
	if err != nil || !strings.Contains(out, "PROBE-PASS neighbour: closed") {
		t.Fatalf("a closed machine: %v\n%s", err, out)
	}
	for _, want := range []string{"iptables -I OUTPUT -d 169.254.169.254", "runuser -u builder --preserve-environment -- /usr/local/bin/labic-probe", "NEIGHBOUR=10.200.0.2\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("the machine with the checks does not start with %q", want)
		}
	}
	if last := calls[len(calls)-1]; !strings.Contains(last, "instances delete labic-probe-") || !strings.Contains(last, "-neighbour") {
		t.Errorf("the machines were not deleted: %s", last)
	}
	if out, _, err := run("PROBE-FAIL neighbour: open"); err == nil || !strings.Contains(out, "not isolated") {
		t.Fatalf("an open machine: %v\n%s", err, out)
	}
}
