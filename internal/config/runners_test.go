package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// runnersFile returns the example file after a change to its decoded form.
func runnersFile(t *testing.T, change func(file map[string]any, class map[string]any)) []byte {
	t.Helper()
	data, err := os.ReadFile("../../deploy/k8s/example/runners.json")
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]any
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(file, file["classes"].([]any)[2].(map[string]any))
	}
	data, err = json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestParseRunnersReadsTheExample(t *testing.T) {
	runners, err := ParseRunners(runnersFile(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	if !runners.Enabled() || len(runners.Classes) != 4 || runners.MaxMachines != 20 {
		t.Fatalf("runners = %+v", runners)
	}
	windows, ok := runners.ClassOf([]string{"self-hosted", " Example-Windows "})
	if !ok || !windows.Interactive || !windows.Spot || windows.DiskType != "pd-balanced" {
		t.Fatalf("windows = %+v, %v", windows, ok)
	}
	if !windows.Serves([]string{"Example-Windows"}) || !windows.Serves([]string{"self-hosted", "Windows", "X64", "example-windows"}) || windows.Serves([]string{"example-windows", "gpu"}) {
		t.Fatal("a class serves a job when its runner has every label of the job")
	}
	if _, ok := runners.ClassOf([]string{"self-hosted", "linux", "x64"}); ok {
		t.Fatal("a job must name the label of a class")
	}
}

func TestPublicAddressIsOffByDefault(t *testing.T) {
	runners, err := ParseRunners(runnersFile(t, func(_, class map[string]any) { class["public_address"] = true }))
	if err != nil {
		t.Fatal(err)
	}
	for i, class := range runners.Classes {
		if class.PublicAddress != (i == 2) {
			t.Errorf("%s: public address = %v", class.Label, class.PublicAddress)
		}
	}
}

func TestRunnerAccountsAreNobodyByDefault(t *testing.T) {
	runners, err := ParseRunners(runnersFile(t, func(file, _ map[string]any) { file["accounts"] = []string{"Example-Org"} }))
	if err != nil || !runners.Allows("example-org") || !runners.Allows("EXAMPLE-ORG") || runners.Allows("example") || runners.Allows("") {
		t.Fatalf("accounts = %v, %v", runners.Accounts, err)
	}
	runners, err = ParseRunners(runnersFile(t, func(file, _ map[string]any) { delete(file, "accounts") }))
	if err != nil || runners.Allows("example-org") || runners.Allows("") {
		t.Fatalf("a file without accounts allows %v, %v", runners.Accounts, err)
	}
}

func TestParseRunnersNamesTheBadField(t *testing.T) {
	for field, values := range map[string][]any{
		"label":                 {"", "Linux!", "ubuntu-latest", "self-hosted", "example-linux"},
		"os":                    {"macos", ""},
		"arch":                  {"x86", ""},
		"project":               {"", "a/b"},
		"credentials_file":      {""},
		"zones":                 {[]string{}, []string{"a", "a"}, []string{"a/b"}},
		"machine_types":         {[]string{}, []string{""}},
		"image":                 {"ci-windows", "projects/p/global/images/x?y"},
		"disk_gb":               {5},
		"disk_type":             {"a/b"},
		"network":               {"", "default", "global/networks/default"},
		"subnet":                {""},
		"nested_virtualization": {true},
		"sudo":                  {false},
		"max_minutes":           {0, 7201},
		"max_machines":          {0, -1},
	} {
		for _, value := range values {
			_, err := ParseRunners(runnersFile(t, func(_, class map[string]any) { class[field] = value }))
			if err == nil || !strings.HasPrefix(err.Error(), "classes[2].") || !strings.Contains(err.Error(), field) {
				t.Errorf("%s = %v: %v", field, value, err)
			}
		}
	}
	for _, value := range []any{"yes", 1} {
		if _, err := ParseRunners(runnersFile(t, func(_, class map[string]any) { class["public_address"] = value })); err == nil || !strings.Contains(err.Error(), "classes.2.public_address") {
			t.Errorf("public_address = %v: %v", value, err)
		}
	}
	for field, value := range map[string]any{"deployment": "Not OK", "max_machines": -1, "accounts": []string{"a/b"}, "classes": []any{}, "machine": 1} {
		if _, err := ParseRunners(runnersFile(t, func(file, _ map[string]any) { file[field] = value })); err == nil || !strings.Contains(err.Error(), field) {
			t.Errorf("%s = %v: %v", field, value, err)
		}
	}
}

func TestLoadRunners(t *testing.T) {
	dir := t.TempDir()
	credentials := filepath.Join(dir, "gcp.json")
	file := filepath.Join(dir, "runners.json")
	if err := os.WriteFile(file, runnersFile(t, func(file, _ map[string]any) {
		for _, class := range file["classes"].([]any) {
			class.(map[string]any)["credentials_file"] = credentials
		}
	}), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"LABIC_SECRET_KEY": strings.Repeat("a", 32), "LABIC_RUNNERS_FILE": file}
	load := func() (Config, error) { return Load(func(name string) string { return env[name] }) }
	if _, err := load(); err == nil || !strings.Contains(err.Error(), "LABIC_GITHUB_WEBHOOK_SECRET") {
		t.Fatalf("without a webhook = %v", err)
	}
	env["LABIC_GITHUB_WEBHOOK_SECRET"] = strings.Repeat("w", 16)
	if _, err := load(); err == nil || !strings.Contains(err.Error(), "classes[0].credentials_file") {
		t.Fatalf("without credentials = %v", err)
	}
	if err := os.WriteFile(credentials, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := load()
	if err != nil || string(cfg.Runners.Classes[3].Credentials) != "{}" {
		t.Fatalf("load = %+v, %v", cfg.Runners, err)
	}
	delete(env, "LABIC_RUNNERS_FILE")
	if cfg, err := load(); err != nil || cfg.Runners.Enabled() {
		t.Fatalf("without a file = %+v, %v", cfg.Runners, err)
	}
}
