package githubstub

import (
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/server"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// TestSignInAndInstall follows the links of the control plane, as a browser on another computer does.
func TestSignInAndInstall(t *testing.T) {
	front := httptest.NewUnstartedServer(nil)
	base := "http://" + front.Listener.Addr().String()
	stub, err := New(base, []Repository{{ID: 101, Name: "app", Private: true, Source: Source{Files: map[string]string{"nsgo.yaml": "name: App\n"}, Tags: []string{"v1"}}}})
	if err != nil {
		t.Fatal(err)
	}
	defer stub.Close()
	github := httptest.NewServer(stub)
	defer github.Close()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	settings := map[string]string{"LABIC_SECRET_KEY": strings.Repeat("k", 32), "LABIC_BASE_URL": base, "LABIC_GITHUB_API_BASE_URL": github.URL}
	cfg, err := config.Load(func(name string) string { return settings[name] })
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(cfg.SecretKey)
	if err != nil {
		t.Fatal(err)
	}
	db := store.NewMemory()
	client := githubclient.New(1, "client", "secret", "app", github.URL, github.URL+OAuthPath, key, nil)
	app, err := server.New(cfg, db, client, gcp.New("", "", nil), box)
	if err != nil {
		t.Fatal(err)
	}
	front.Config.Handler = app.Handler()
	front.Start()
	defer front.Close()

	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: jar}
	for _, path := range []string{"/auth/start", "/install"} {
		resp, err := browser.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.Request.URL.Path != "/dashboard" {
			t.Fatalf("%s ends at %s with %d", path, resp.Request.URL, resp.StatusCode)
		}
	}
	user, err := db.UserByLogin(t.Context(), Login)
	if err != nil {
		t.Fatal(err)
	}
	if repositories, err := db.RepositoriesByUser(t.Context(), user.ID); err != nil || len(repositories) != 1 || repositories[0].FullName != "acme/app" {
		t.Fatalf("repositories = %+v, %v", repositories, err)
	}
	if resp, err := http.Get(github.URL + "/acme/app.git/info/refs?service=git-upload-pack"); err != nil || resp.StatusCode != http.StatusUnauthorized || stub.Served("app") != 0 {
		t.Errorf("the source without a token: %v, %v", resp, err)
	}
	for login, want := range map[string]githubclient.Access{Login: githubclient.Admin, "bob": githubclient.NoAccess} {
		if access, err := client.Access(t.Context(), 10, 101, "acme/app", githubclient.User{ID: 1, Login: login}); err != nil || access != want {
			t.Errorf("access of %s = %v, %v", login, access, err)
		}
	}
	head := stub.git.Head("acme/app")
	for name, want := range map[string]string{"main": head, "v1": head, head: head, "missing": ""} {
		if ref, err := client.ResolveRef(t.Context(), 10, 101, "acme/app", "", name); ref.CommitSHA != want || (want == "") != errors.Is(err, githubclient.ErrRefNotFound) {
			t.Errorf("%s is %+v, %v", name, ref, err)
		}
	}
}

// TestCloudDevStaysOnTheLocalNetwork runs the script without any tool on the path, so that it ends right after it accepted an address.
func TestCloudDevStaysOnTheLocalNetwork(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell")
	}
	script, err := filepath.Abs("../../scripts/cloud-dev.sh")
	if err != nil {
		t.Fatal(err)
	}
	run := func(address string) string {
		t.Helper()
		command := exec.Command("/bin/sh", script, address)
		command.Env = []string{"PATH=" + t.TempDir()}
		output, err := command.CombinedOutput()
		if _, failed := err.(*exec.ExitError); !failed {
			t.Fatalf("%s: %v %s", address, err, output)
		}
		return string(output)
	}
	const refused = "is not a private IPv4 address"
	for _, address := range []string{
		"203.0.113.9", "8.8.8.8", "0.0.0.0", "100.64.0.1", "169.254.1.1", "172.15.0.1", "172.32.0.1", "192.169.0.1", "11.0.0.1", "::1", "localhost",
		"10.evil.example", "192.168.1.1.evil.example", "10.0.0", "10.0.0.256", "10.0.0.1.2", "010.0.0.1", "10..0.1", "10.0.0.1:80", "10.0.0.1 8.8.8.8", "*", "-10.0.0.1",
	} {
		if output := run(address); !strings.Contains(output, refused) {
			t.Errorf("%q was accepted: %s", address, output)
		}
	}
	for _, address := range []string{"10.0.0.1", "127.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.1.10"} {
		if output := run(address); strings.Contains(output, refused) || !strings.Contains(output, "is required") {
			t.Errorf("%q: %s", address, output)
		}
	}
}
