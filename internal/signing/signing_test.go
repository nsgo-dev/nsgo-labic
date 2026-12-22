package signing

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	"software.sslmate.com/src/go-pkcs12"
)

var now = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func p12(t *testing.T, name string, expires time.Time, usage ...x509.ExtKeyUsage) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: now.AddDate(-1, 0, 0), NotAfter: expires, ExtKeyUsage: usage,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	file, err := pkcs12.Modern.Encode(key, cert, nil, "pass")
	if err != nil {
		t.Fatal(err)
	}
	return file
}

func apiKey(t *testing.T, key any) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

func profile(platform, expires string) []byte {
	return []byte("\x30\x82cms<?xml version=\"1.0\"?><plist><dict><key>Name</key>\n<string>App &amp; Store</string>" +
		"<key>Platform</key><array><string>" + platform + "</string></array>" +
		"<key>ExpirationDate</key><date>" + expires + "</date>" +
		"<key>Entitlements</key><dict><key>application-identifier</key><string>TEAM123456.com.example.app</string></dict></dict></plist>\x00sig")
}

// jks returns an empty JKS keystore with the digest for the password "pass".
func jks() []byte {
	body := append([]byte{0xFE, 0xED, 0xFE, 0xED, 0, 0, 0, 2}, make([]byte, 20)...)
	sum := sha1.Sum(append([]byte("\x00p\x00a\x00s\x00sMighty Aphrodite"), body...))
	return append(body, sum[:]...)
}

func TestInspect(t *testing.T) {
	next := now.AddDate(1, 0, 0)
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const issuer = "12345678-1234-1234-1234-123456789abc"
	for _, tc := range []struct {
		name       string
		credential Credential
		wantName   string
		wantError  string
	}{
		{"distribution", Credential{Kind: AppleCertificate, File: p12(t, "Apple Distribution: Example (TEAM123456)", next), Password: "pass"}, Distribution, ""},
		{"developer id", Credential{Kind: AppleCertificate, File: p12(t, "Developer ID Application: Example (TEAM123456)", next), Password: "pass"}, DeveloperID, ""},
		{"installer", Credential{Kind: AppleCertificate, File: p12(t, "3rd Party Mac Developer Installer: Example (TEAM123456)", next), Password: "pass"}, Installer, ""},
		{"development", Credential{Kind: AppleCertificate, File: p12(t, "Apple Development: Example (TEAM123456)", next), Password: "pass"}, "", "Distribution"},
		{"wrong password", Credential{Kind: AppleCertificate, File: p12(t, "Apple Distribution: Example", next), Password: "no"}, "", "password"},
		{"expired", Credential{Kind: AppleCertificate, File: p12(t, "Apple Distribution: Example", now.AddDate(0, 0, -1)), Password: "pass"}, "", "expired"},
		{"not a p12", Credential{Kind: AppleCertificate, File: []byte("text")}, "", "PKCS#12"},
		{"windows", Credential{Kind: WindowsCertificate, File: p12(t, "Example Inc", next, x509.ExtKeyUsageCodeSigning), Password: "pass"}, OnlyName, ""},
		{"web certificate", Credential{Kind: WindowsCertificate, File: p12(t, "example.com", next, x509.ExtKeyUsageServerAuth), Password: "pass"}, "", "code signing"},
		{"profile", Credential{Kind: AppleProfile, Name: "ios", File: profile("iOS", "2027-01-01T00:00:00Z")}, "ios", ""},
		{"mac profile", Credential{Kind: AppleProfile, Name: "macos", File: profile("OSX", "2027-01-01T00:00:00Z")}, "macos", ""},
		{"profile for another system", Credential{Kind: AppleProfile, Name: "macos", File: profile("iOS", "2027-01-01T00:00:00Z")}, "", "not for"},
		{"expired profile", Credential{Kind: AppleProfile, Name: "ios", File: profile("iOS", "2026-01-01T00:00:00Z")}, "", "expired"},
		{"unknown role", Credential{Kind: AppleProfile, Name: "x", File: profile("iOS", "2027-01-01T00:00:00Z")}, "", "Choose"},
		{"api key", Credential{Kind: AppleAPIKey, File: apiKey(t, ec), KeyID: "ABCDE12345", Issuer: issuer}, OnlyName, ""},
		{"api key without issuer", Credential{Kind: AppleAPIKey, File: apiKey(t, ec), KeyID: "ABCDE12345"}, "", "issuer"},
		{"rsa api key", Credential{Kind: AppleAPIKey, File: apiKey(t, rsaKey), KeyID: "ABCDE12345", Issuer: issuer}, "", ".p8"},
		{"jks", Credential{Kind: AndroidKeystore, File: jks(), Password: "pass", Alias: "release"}, OnlyName, ""},
		{"jks password", Credential{Kind: AndroidKeystore, File: jks(), Password: "Pass"}, "", "password"},
		{"p12 keystore", Credential{Kind: AndroidKeystore, File: p12(t, "Example", next), Password: "pass"}, OnlyName, ""},
		{"alias like a flag", Credential{Kind: AndroidKeystore, File: jks(), Password: "pass", Alias: "-x"}, "", "alias"},
		{"no file", Credential{Kind: AndroidKeystore, Password: "pass"}, "", "file"},
		{"unknown kind", Credential{Kind: "x", File: []byte("x")}, "", "kind"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info, err := Inspect(&tc.credential, now)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("err = %v, want %q", err, tc.wantError)
				}
				return
			}
			if err != nil || tc.credential.Name != tc.wantName || info.Detail == "" {
				t.Fatalf("name = %q, info = %+v, %v", tc.credential.Name, info, err)
			}
		})
	}
}

func TestKeychainFileKeepsTheIdentity(t *testing.T) {
	const name = "Apple Distribution: Example (TEAM123456)"
	c := Credential{Kind: AppleCertificate, File: p12(t, name, now.AddDate(1, 0, 0)), Password: "pass"}
	file, err := KeychainFile(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, cert, err := pkcs12.Decode(file, "pass"); err != nil || cert.Subject.CommonName != name {
		t.Fatalf("certificate = %v, %v", cert, err)
	}
}

func TestNeeded(t *testing.T) {
	for _, tc := range []struct {
		kind, name, target, channel string
		want                        bool
	}{
		{AppleCertificate, DeveloperID, "macos_universal", "", true},
		{AppleCertificate, DeveloperID, "macos_universal", ChannelStore, false},
		{AppleCertificate, DeveloperID, "ios", "", false},
		{AppleCertificate, Distribution, "ios", "", true},
		{AppleCertificate, Distribution, "macos_arm64", "", false},
		{AppleCertificate, Distribution, "macos_arm64", ChannelStore, true},
		{AppleCertificate, Installer, "macos_arm64", ChannelStore, true},
		{AppleCertificate, Installer, "ios", ChannelStore, false},
		{AppleCertificate, Distribution, "linux_x64", "", false},
		{AppleProfile, "ios", "ios", "", true},
		{AppleProfile, "ios", "tvos", "", false},
		{AppleProfile, "macos", "macos_x64", "", false},
		{AppleProfile, "macos", "macos_x64", ChannelStore, true},
		{AppleAPIKey, OnlyName, "macos_x64", "", true},
		{AppleAPIKey, OnlyName, "android_arm64", "", false},
		{WindowsCertificate, OnlyName, "windows_arm64", ChannelStore, true},
		{WindowsCertificate, OnlyName, "linux_x64", "", false},
		{AndroidKeystore, OnlyName, "android_arm64", "", true},
		{AndroidKeystore, OnlyName, "ios", "", false},
		{"env", "NSGO_X", "web", "", true},
	} {
		if got := Needed(tc.kind, tc.name, tc.target, tc.channel); got != tc.want {
			t.Errorf("Needed(%s, %s, %s, %q) = %v", tc.kind, tc.name, tc.target, tc.channel, got)
		}
	}
}
