package buildrunner

import (
	"bufio"
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"software.sslmate.com/src/go-pkcs12"

	"github.com/nsgo-dev/nsgo-labic/internal/signing"
)

const azureSecret = "azure-client-secret"

var azureValues = []string{
	signing.AzureTenant + "=contoso", signing.AzureClient + "=client", signing.AzureSecret + "=" + azureSecret,
	signing.AzureEndpoint + "=weu.codesigning.azure.net", signing.AzureAccount + "=acme", signing.AzureProfile + "=public",
}

func TestAzureSignsWithoutACertificate(t *testing.T) {
	var secrets []Secret
	for _, entry := range azureValues {
		name, value, _ := strings.Cut(entry, "=")
		secrets = append(secrets, Secret{Kind: SecretEnv, Name: name, Value: []byte(value)})
	}
	pfx := []signing.Credential{{Kind: signing.WindowsCertificate, File: []byte("pfx")}}
	for _, tc := range []struct {
		name, target, channel string
		secrets               []Secret
		credentials           []signing.Credential
		want                  bool
	}{
		{"all variables", "windows_x64", "", secrets, nil, true},
		{"a variable is missing", "windows_x64", "", secrets[1:], nil, false},
		{"the store signs", "windows_x64", signing.ChannelStore, secrets, nil, false},
		{"another system", "linux_x64", "", secrets, nil, false},
		{"nsgo takes one of the two", "windows_x64", "", secrets, pfx, false},
	} {
		runner := &Runner{WorkDir: t.TempDir()}
		setup, err := runner.prepareSigning(context.Background(), Spec{Target: tc.target, Channel: tc.channel, Secrets: tc.secrets, Signing: tc.credentials}, nil, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(setup.args, "nsgo-cloud-sign %1"); got != tc.want {
			t.Errorf("%s: args = %q", tc.name, setup.args)
		}
	}
}

// signCommand returns nsgo-cloud-sign with a java that writes its arguments to the file calls before it goes on as another program.
func signCommand(t *testing.T, java, jar string) (command, calls string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the command is a shell script")
	}
	script, err := os.ReadFile("../../deploy/nsgo-cloud-sign")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	command, calls = filepath.Join(dir, "nsgo-cloud-sign"), filepath.Join(dir, "calls")
	spy := filepath.Join(dir, "java")
	for path, content := range map[string]string{
		command: strings.NewReplacer("/opt/java/bin/java", spy, "/opt/jsign/jsign.jar", jar).Replace(string(script)),
		spy:     "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + calls + "'\nexec '" + java + "' \"$@\"\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return command, calls
}

func TestCloudSignKeepsCredentialsOutOfArguments(t *testing.T) {
	environment := filepath.Join(t.TempDir(), "env")
	java := filepath.Join(t.TempDir(), "java")
	if err := os.WriteFile(java, []byte("#!/bin/sh\necho \"$AZURE_TENANT_ID $AZURE_CLIENT_ID $AZURE_CLIENT_SECRET\" > '"+environment+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	command, calls := signCommand(t, java, "/jsign.jar")
	cmd := exec.Command(command, "/tmp/My App.exe")
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, azureValues...)
	out, err := cmd.CombinedOutput()
	if err != nil || len(out) > 0 {
		t.Fatalf("%v: %s", err, out)
	}
	args, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	const want = "-jar /jsign.jar --quiet --storetype TRUSTEDSIGNING --keystore weu.codesigning.azure.net --alias acme/public --replace /tmp/My App.exe"
	if got := strings.Join(strings.Split(strings.TrimSpace(string(args)), "\n"), " "); got != want {
		t.Errorf("arguments = %s", got)
	}
	if got, _ := os.ReadFile(environment); string(got) != "contoso client "+azureSecret+"\n" {
		t.Errorf("environment = %q", got)
	}
	for i, entry := range azureValues {
		name, _, _ := strings.Cut(entry, "=")
		cmd := exec.Command(command, "app.exe")
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, slices.Delete(slices.Clone(azureValues), i, i+1)...)
		if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), name) || strings.Contains(string(out), azureSecret) {
			t.Errorf("without %s: %v: %s", name, err, out)
		}
	}
}

// azureStandIn is a proxy that answers for the sign-in service, Artifact Signing and its timestamp server.
type azureStandIn struct {
	t        *testing.T
	identity tls.Certificate
	signer   *x509.Certificate
	key      *rsa.PrivateKey
	// authority makes the timestamps in its directory with openssl.
	authority string
	digest    []byte
	timestamp atomic.Int64
}

func (a *azureStandIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		client, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			a.t.Error(err)
			return
		}
		defer client.Close()
		io.WriteString(client, "HTTP/1.1 200 OK\r\n\r\n")
		conn := tls.Server(client, &tls.Config{Certificates: []tls.Certificate{a.identity}})
		defer conn.Close()
		reader := bufio.NewReader(conn)
		for {
			request, err := http.ReadRequest(reader)
			if err != nil {
				return
			}
			answer := httptest.NewRecorder()
			a.service(answer, request)
			response := answer.Result()
			response.ContentLength = int64(answer.Body.Len())
			if response.Write(conn) != nil {
				return
			}
		}
	}
	if r.Host != "timestamp.acs.microsoft.com" {
		a.t.Errorf("a request went to %s", r.Host)
	}
	query, _ := io.ReadAll(r.Body)
	if err := os.WriteFile(filepath.Join(a.authority, "query"), query, 0o600); err != nil {
		a.t.Error(err)
	}
	cmd := exec.Command("openssl", "ts", "-reply", "-config", "ts.cnf", "-queryfile", "query", "-out", "reply")
	cmd.Dir = a.authority
	if out, err := cmd.CombinedOutput(); err != nil {
		a.t.Errorf("openssl: %v: %s", err, out)
	}
	reply, err := os.ReadFile(filepath.Join(a.authority, "reply"))
	if err != nil {
		a.t.Error(err)
	}
	a.timestamp.Add(1)
	w.Header().Set("Content-Type", "application/timestamp-reply")
	w.Write(reply)
}

func (a *azureStandIn) service(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	const operation = "/codesigningaccounts/acme/certificateprofiles/public"
	if r.Host != "login.microsoftonline.com" && r.Header.Get("Authorization") != "Bearer access-token" {
		a.t.Errorf("%s %s has the authorization %q", r.Host, r.URL.Path, r.Header.Get("Authorization"))
	}
	switch r.Method + " " + r.Host + r.URL.Path {
	case "POST login.microsoftonline.com/contoso/oauth2/v2.0/token":
		if r.PostFormValue("client_id") != "client" || r.PostFormValue("client_secret") != azureSecret || r.PostFormValue("scope") != "https://codesigning.azure.net/.default" {
			a.t.Errorf("sign-in with %v", r.PostForm)
		}
		io.WriteString(w, `{"token_type":"Bearer","expires_in":3599,"access_token":"access-token"}`)
	case "POST weu.codesigning.azure.net" + operation + ":sign":
		var in struct {
			Algorithm string `json:"signatureAlgorithm"`
			Digest    []byte `json:"digest"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Algorithm != "RS256" {
			a.t.Errorf("signing request %+v: %v", in, err)
		}
		a.digest = in.Digest
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, `{"id":"operation","status":"InProgress"}`)
	case "GET weu.codesigning.azure.net" + operation + "/sign/operation":
		signature, err := rsa.SignPKCS1v15(rand.Reader, a.key, crypto.SHA256, a.digest)
		if err != nil {
			a.t.Error(err)
		}
		json.NewEncoder(w).Encode(map[string]any{"id": "operation", "status": "Succeeded", "result": map[string][]byte{
			"signature": signature, "signingCertificate": []byte(base64.StdEncoding.EncodeToString(a.signer.Raw)),
		}})
	default:
		a.t.Errorf("unexpected request: %s %s%s", r.Method, r.Host, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

const timestampConfig = `[tsa]
default_tsa = authority
[authority]
serial = serial
signer_cert = cert.pem
signer_key = key.pem
signer_digest = sha256
default_policy = 1.2.3.4.1
digests = sha256, sha384, sha512
ordering = yes
tsa_name = no
ess_cert_id_chain = no
[req]
distinguished_name = name
x509_extensions = extensions
prompt = no
[name]
CN = Timestamps
[extensions]
extendedKeyUsage = critical, timeStamping
`

// TestCloudSignSignsAProgram runs the release of jsign that JSIGN_JAR names, which scripts/ci-jsign.sh downloads.
func TestCloudSignSignsAProgram(t *testing.T) {
	jar := os.Getenv("JSIGN_JAR")
	if jar == "" {
		t.Skip("JSIGN_JAR is not set")
	}
	java, err := exec.LookPath("java")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	server, serverKey := newCertificate(t, "stand-in", "login.microsoftonline.com", "weu.codesigning.azure.net")
	signer, key := newCertificate(t, "Acme Inc.")
	azure := &azureStandIn{t: t, identity: tls.Certificate{Certificate: [][]byte{server.Raw}, PrivateKey: serverKey}, signer: signer, key: key, authority: dir}
	proxy := httptest.NewServer(azure)
	defer proxy.Close()
	trust, err := pkcs12.Modern.EncodeTrustStore([]*x509.Certificate{server}, "changeit")
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(dir, "My App.exe")
	for path, content := range map[string][]byte{filepath.Join(dir, "trust.p12"): trust, filepath.Join(dir, "ts.cnf"): []byte(timestampConfig), filepath.Join(dir, "main.go"): []byte("package main\n\nfunc main() {}\n")} {
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1", "-config", "ts.cnf", "-keyout", "key.pem", "-out", "cert.pem"},
		{"go", "build", "-o", program, "main.go"},
	} {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir, cmd.Env = dir, append(os.Environ(), "GOOS=windows", "GOARCH=amd64", "GO111MODULE=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", args[0], err, out)
		}
	}
	if _, err := signerOf(program); err == nil {
		t.Fatal("the program is signed already")
	}

	command, calls := signCommand(t, java, jar)
	host, port, _ := net.SplitHostPort(proxy.Listener.Addr().String())
	options := "-Dhttp.nonProxyHosts= -Djavax.net.ssl.trustStoreType=PKCS12 -Djavax.net.ssl.trustStorePassword=changeit -Djavax.net.ssl.trustStore=" + filepath.Join(dir, "trust.p12")
	for _, scheme := range []string{"http", "https"} {
		options += " -D" + scheme + ".proxyHost=" + host + " -D" + scheme + ".proxyPort=" + port
	}
	cmd := exec.Command(command, program)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "JAVA_TOOL_OPTIONS=" + options}, azureValues...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	args, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string][]byte{"output": out, "arguments": args} {
		if bytes.Contains(text, []byte(azureSecret)) || bytes.Contains(text, []byte("access-token")) {
			t.Errorf("the %s of jsign have a secret: %s", name, text)
		}
	}
	got, err := signerOf(program)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Acme Inc." || got.SHA256 != fingerprint(signer) {
		t.Errorf("signed by %+v", got)
	}
	if azure.timestamp.Load() == 0 {
		t.Error("the signature has no timestamp, so it ends with the certificate")
	}
}
