package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Runners configures on-demand machines for GitHub Actions jobs. They are off without a file.
type Runners struct {
	// Deployment names this control plane on its machines, so two of them in one project can tell their machines apart.
	Deployment string `json:"deployment"`
	// Accounts are the GitHub accounts whose repositories may use the machines. The operator pays for the machines and anyone can install the App, so nobody may by default.
	Accounts []string `json:"accounts"`
	// MaxMachines caps the machines of all classes together. Zero means no cap.
	MaxMachines int           `json:"max_machines"`
	Classes     []RunnerClass `json:"classes"`
}

// RunnerClass is one kind of machine, which jobs ask for with its label.
type RunnerClass struct {
	Label string `json:"label"`
	OS    string `json:"os"`
	Arch  string `json:"arch"`

	Project         string `json:"project"`
	CredentialsFile string `json:"credentials_file"`
	Credentials     []byte `json:"-"`
	// Zones and MachineTypes are tried in order: every type in the first zone, then in the next.
	Zones        []string `json:"zones"`
	MachineTypes []string `json:"machine_types"`
	Image        string   `json:"image"`
	DiskGB       int64    `json:"disk_gb"`
	DiskType     string   `json:"disk_type"`
	Spot         bool     `json:"spot"`
	Network      string   `json:"network"`
	Subnet       string   `json:"subnet"`
	// PublicAddress gives machines an address of their own for outgoing traffic, which then costs no Cloud NAT. The firewall of the network must refuse connections to them.
	PublicAddress bool `json:"public_address"`

	NestedVirtualization bool `json:"nested_virtualization"`
	// Sudo gives jobs administrator rights, and Docker where the image has it. Such a job can reach the metadata server.
	Sudo bool `json:"sudo"`
	// Interactive runs jobs on the desktop of the user runner, whom the Windows image logs on.
	Interactive bool `json:"interactive"`
	// MaxMinutes is the longest that a job may run.
	MaxMinutes  int `json:"max_minutes"`
	MaxMachines int `json:"max_machines"`
}

var (
	runnerLabel = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	gcpName     = regexp.MustCompile(`^[a-z0-9][a-z0-9.:-]*$`)
	gcpImage    = regexp.MustCompile(`^projects/[a-z0-9][a-z0-9.:-]*/global/images/(family/)?[a-z0-9][a-z0-9-]*$`)
)

// A class with one of these labels would take jobs that ask for GitHub's machines or for any self-hosted runner.
var reservedRunnerLabels = []string{"self-hosted", "linux", "windows", "macos", "x64", "arm64", "arm"}

func (r Runners) Enabled() bool { return len(r.Classes) > 0 }

// Allows reports whether repositories of a GitHub account may use the machines.
func (r Runners) Allows(account string) bool {
	return slices.Contains(r.Accounts, strings.ToLower(account))
}

func (r Runners) Class(label string) (RunnerClass, bool) {
	index := slices.IndexFunc(r.Classes, func(class RunnerClass) bool { return class.Label == label })
	if index < 0 {
		return RunnerClass{}, false
	}
	return r.Classes[index], true
}

// ClassOf returns the first class that the labels of a job name. GitHub compares labels without regard to case.
func (r Runners) ClassOf(labels []string) (RunnerClass, bool) {
	for _, label := range labels {
		if class, ok := r.Class(strings.ToLower(strings.TrimSpace(label))); ok {
			return class, true
		}
	}
	return RunnerClass{}, false
}

// RunnerLabels are the labels that runners of the class register with.
func (c RunnerClass) RunnerLabels() []string {
	return []string{"self-hosted", c.OS, c.Arch, c.Label}
}

// Serves reports whether a runner of the class can get a job with the labels.
func (c RunnerClass) Serves(labels []string) bool {
	return !slices.ContainsFunc(labels, func(label string) bool {
		return !slices.Contains(c.RunnerLabels(), strings.ToLower(strings.TrimSpace(label)))
	})
}

func loadRunners(getenv func(string) string, cfg Config) (Runners, error) {
	file := getenv("LABIC_RUNNERS_FILE")
	if file == "" {
		return Runners{}, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return Runners{}, fmt.Errorf("LABIC_RUNNERS_FILE: %w", err)
	}
	runners, err := ParseRunners(data)
	if err != nil {
		return Runners{}, fmt.Errorf("LABIC_RUNNERS_FILE: %w", err)
	}
	if cfg.GitHub.WebhookSecret == "" {
		return Runners{}, errors.New("LABIC_GITHUB_WEBHOOK_SECRET is required with LABIC_RUNNERS_FILE, because GitHub announces jobs through the webhook")
	}
	for i := range runners.Classes {
		class := &runners.Classes[i]
		if class.Credentials, err = os.ReadFile(class.CredentialsFile); err != nil {
			return Runners{}, fmt.Errorf("LABIC_RUNNERS_FILE: classes[%d].credentials_file: %w", i, err)
		}
	}
	return runners, nil
}

// ParseRunners reads and checks a runners file. It does not read the credentials files that it names.
func ParseRunners(data []byte) (Runners, error) {
	var runners Runners
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&runners); err != nil {
		return Runners{}, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return Runners{}, errors.New("there is more after the configuration")
	}
	if !deploymentName.MatchString(runners.Deployment) {
		return Runners{}, errors.New("deployment is required: up to 63 lowercase letters, digits, - and _")
	}
	if runners.MaxMachines < 0 {
		return Runners{}, errors.New("max_machines must not be negative")
	}
	for i, account := range runners.Accounts {
		account = strings.ToLower(strings.TrimSpace(account))
		if account == "" || strings.ContainsAny(account, "/* ") {
			return Runners{}, fmt.Errorf("accounts[%d] must be the login of a GitHub user or organization", i)
		}
		runners.Accounts[i] = account
	}
	if len(runners.Classes) == 0 {
		return Runners{}, errors.New("classes must have at least one class")
	}
	seen := map[string]bool{}
	for i := range runners.Classes {
		class := &runners.Classes[i]
		if class.DiskType == "" {
			class.DiskType = "pd-balanced"
		}
		if err := class.check(); err != nil {
			return Runners{}, fmt.Errorf("classes[%d].%w", i, err)
		}
		if seen[class.Label] {
			return Runners{}, fmt.Errorf("classes[%d].label: another class has the label %s", i, class.Label)
		}
		seen[class.Label] = true
	}
	return runners, nil
}

// check returns an error that starts with the name of the bad field.
func (c RunnerClass) check() error {
	hosted := strings.HasPrefix(c.Label, "ubuntu-") || strings.HasPrefix(c.Label, "windows-") || strings.HasPrefix(c.Label, "macos-")
	switch {
	case !runnerLabel.MatchString(c.Label):
		return errors.New("label must have up to 63 lowercase letters, digits and -")
	case hosted || slices.Contains(reservedRunnerLabels, c.Label):
		return fmt.Errorf("label: GitHub uses %s itself", c.Label)
	case c.OS != "linux" && c.OS != "windows":
		return errors.New("os must be linux or windows")
	case c.Arch != "x64" && c.Arch != "arm64":
		return errors.New("arch must be x64 or arm64")
	case !gcpName.MatchString(c.Project):
		return errors.New("project must be the id of a Google Cloud project")
	case c.CredentialsFile == "":
		return errors.New("credentials_file is required")
	case !gcpImage.MatchString(c.Image):
		return errors.New("image must be projects/<project>/global/images/<name> or projects/<project>/global/images/family/<family>")
	case c.DiskGB < 10:
		return errors.New("disk_gb must be 10 or more, and at least the size of the image")
	case !gcpName.MatchString(c.DiskType):
		return errors.New("disk_type must be a Compute Engine disk type such as pd-balanced")
	// On the default network, jobs can reach each other's machines, and the internet can reach them.
	case c.Network == "" || path.Base(c.Network) == "default":
		return errors.New("network must name the network of deploy/gcp-network.sh, not the default network")
	case c.Subnet == "":
		return errors.New("subnet is required")
	case c.NestedVirtualization && c.OS != "linux":
		return errors.New("nested_virtualization is only for linux")
	case c.Interactive && c.OS != "windows":
		return errors.New("interactive is only for windows")
	case c.Interactive && !c.Sudo:
		return errors.New("interactive needs sudo: true, because the image decides the rights of the user it logs on")
	// GitHub ends a job on a self-hosted runner after five days.
	case c.MaxMinutes < 1 || c.MaxMinutes > 7200:
		return errors.New("max_minutes must be between 1 and 7200")
	case c.MaxMachines < 1:
		return errors.New("max_machines must be 1 or more")
	}
	return errors.Join(checkNames("zones", c.Zones), checkNames("machine_types", c.MachineTypes))
}

func checkNames(field string, values []string) error {
	if len(values) == 0 {
		return fmt.Errorf("%s must have at least one value", field)
	}
	for i, value := range values {
		if !gcpName.MatchString(value) || slices.Index(values, value) != i {
			return fmt.Errorf("%s[%d] must be a name that the list does not have yet", field, i)
		}
	}
	return nil
}
