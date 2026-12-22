package signing

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha1"
	"crypto/subtle"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"html"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"software.sslmate.com/src/go-pkcs12"
)

// Info describes a checked credential without revealing it.
type Info struct {
	// Detail is shown to members, for example the certificate's name.
	Detail string
	// Expires is zero when the credential does not expire or it is unknown.
	Expires time.Time
}

var (
	keyIDPattern  = regexp.MustCompile(`^[A-Z0-9]{10}$`)
	issuerPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	aliasPattern  = regexp.MustCompile(`^[^\x00-\x1f-][^\x00-\x1f]{0,99}$`)
)

// Inspect checks that a credential is complete, opens with its password and has
// not expired. It fills in Name and Identity of an Apple certificate. Errors
// are written for the customer.
func Inspect(c *Credential, now time.Time) (Info, error) {
	if len(c.File) == 0 {
		return Info{}, errors.New("Choose a file.")
	}
	switch c.Kind {
	case AppleCertificate:
		return inspectAppleCertificate(c, now)
	case AppleProfile:
		return inspectProfile(c, now)
	case AppleAPIKey:
		c.Name = OnlyName
		return inspectAPIKey(*c)
	case WindowsCertificate:
		c.Name = OnlyName
		return inspectWindowsCertificate(*c, now)
	case AndroidKeystore:
		c.Name = OnlyName
		return inspectKeystore(*c)
	}
	return Info{}, errors.New("Choose the kind of credential.")
}

// decode returns the key, its certificate and the other certificates of a
// PKCS#12 file, in whatever order the file has them.
func decode(c Credential) (any, *x509.Certificate, []*x509.Certificate, error) {
	key, first, rest, err := pkcs12.DecodeChain(c.File, c.Password)
	if err != nil {
		return nil, nil, nil, err
	}
	if signer, ok := key.(crypto.Signer); ok {
		certs := append([]*x509.Certificate{first}, rest...)
		for i, cert := range certs {
			if public, ok := cert.PublicKey.(interface{ Equal(crypto.PublicKey) bool }); ok && public.Equal(signer.Public()) {
				return key, cert, slices.Delete(certs, i, i+1), nil
			}
		}
	}
	return nil, nil, nil, errors.New("signing: no certificate belongs to the key")
}

func openPKCS12(c Credential) (*x509.Certificate, error) {
	_, cert, _, err := decode(c)
	if errors.Is(err, pkcs12.ErrIncorrectPassword) {
		return nil, errors.New("The password does not open the file.")
	}
	if err != nil {
		return nil, errors.New("The file must be a PKCS#12 file (.p12 or .pfx) with one private key and its certificate.")
	}
	return cert, nil
}

// KeychainFile returns an Apple certificate as a PKCS#12 file that every
// supported macOS can import. Keychain rejects the algorithms that current
// OpenSSL versions use.
func KeychainFile(c Credential) ([]byte, error) {
	key, cert, rest, err := decode(c)
	if err != nil {
		return nil, err
	}
	return pkcs12.LegacyDES.Encode(key, cert, rest, c.Password)
}

func checkValidity(cert *x509.Certificate, now time.Time) error {
	if now.After(cert.NotAfter) {
		return fmt.Errorf("The certificate expired on %s.", cert.NotAfter.UTC().Format("2006-01-02"))
	}
	return nil
}

func inspectAppleCertificate(c *Credential, now time.Time) (Info, error) {
	cert, err := openPKCS12(*c)
	if err != nil {
		return Info{}, err
	}
	c.Identity = cert.Subject.CommonName
	switch name := c.Identity; {
	case strings.HasPrefix(name, "Developer ID Application:"):
		c.Name = DeveloperID
	case strings.HasPrefix(name, "3rd Party Mac Developer Installer:"), strings.HasPrefix(name, "Mac Installer Distribution:"):
		c.Name = Installer
	case strings.HasPrefix(name, "Apple Distribution:"), strings.HasPrefix(name, "iPhone Distribution:"):
		c.Name = Distribution
	default:
		return Info{}, errors.New("Use an Apple Distribution, Developer ID Application or Mac Installer Distribution certificate.")
	}
	return Info{Detail: c.Identity, Expires: cert.NotAfter}, checkValidity(cert, now)
}

func inspectWindowsCertificate(c Credential, now time.Time) (Info, error) {
	cert, err := openPKCS12(c)
	if err != nil {
		return Info{}, err
	}
	if len(cert.ExtKeyUsage) > 0 && !slices.Contains(cert.ExtKeyUsage, x509.ExtKeyUsageCodeSigning) && !slices.Contains(cert.ExtKeyUsage, x509.ExtKeyUsageAny) {
		return Info{}, errors.New("The certificate is not for code signing.")
	}
	return Info{Detail: cert.Subject.CommonName, Expires: cert.NotAfter}, checkValidity(cert, now)
}

func inspectAPIKey(c Credential) (Info, error) {
	if !keyIDPattern.MatchString(c.KeyID) || !issuerPattern.MatchString(c.Issuer) {
		return Info{}, errors.New("Enter the key ID and the issuer ID that App Store Connect shows for the team key.")
	}
	invalid := errors.New("The file must be the .p8 key that App Store Connect let you download.")
	block, _ := pem.Decode(c.File)
	if block == nil {
		return Info{}, invalid
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return Info{}, invalid
	}
	if key, ok := parsed.(*ecdsa.PrivateKey); !ok || key.Curve != elliptic.P256() {
		return Info{}, invalid
	}
	return Info{Detail: "Key " + c.KeyID}, nil
}

// Profile values are read without checking Apple's signature: they are shown to
// the customer who uploaded them, and the build machine checks the signature.
func profileValue(plist []byte, key, kind string) string {
	pattern := regexp.MustCompile(`<key>` + regexp.QuoteMeta(key) + `</key>\s*(?:<array>\s*)?<` + kind + `>([^<]*)</` + kind + `>`)
	if match := pattern.FindSubmatch(plist); match != nil {
		return html.UnescapeString(string(match[1]))
	}
	return ""
}

func inspectProfile(c *Credential, now time.Time) (Info, error) {
	role, ok := LookupProfile(c.Name)
	if !ok {
		return Info{}, errors.New("Choose what the profile signs.")
	}
	start, end := bytes.Index(c.File, []byte("<?xml")), bytes.LastIndex(c.File, []byte("</plist>"))
	if start < 0 || end < start {
		return Info{}, errors.New("The file is not a provisioning profile.")
	}
	plist := c.File[start:end]
	name := profileValue(plist, "Name", "string")
	appID := profileValue(plist, "application-identifier", "string")
	if appID == "" {
		appID = profileValue(plist, "com.apple.application-identifier", "string")
	}
	expires, err := time.Parse(time.RFC3339, profileValue(plist, "ExpirationDate", "date"))
	if name == "" || appID == "" || err != nil {
		return Info{}, errors.New("The file is not a provisioning profile.")
	}
	if now.After(expires) {
		return Info{}, fmt.Errorf("The profile expired on %s.", expires.UTC().Format("2006-01-02"))
	}
	if isMac := bytes.Contains(plist, []byte("<string>OSX</string>")); isMac != (role.Target == "macos") {
		return Info{}, fmt.Errorf("The profile is not for %s.", role.Label)
	}
	return Info{Detail: name + " (" + appID + ")", Expires: expires}, nil
}

func inspectKeystore(c Credential) (Info, error) {
	if c.Password == "" {
		return Info{}, errors.New("Enter the password of the keystore.")
	}
	if c.Alias != "" && !aliasPattern.MatchString(c.Alias) {
		return Info{}, errors.New("The key alias is not valid.")
	}
	if len(c.File) > 32 && binary.BigEndian.Uint32(c.File) == 0xFEEDFEED {
		if !jksPasswordMatches(c.File, c.Password) {
			return Info{}, errors.New("The password does not open the file.")
		}
		return Info{Detail: keystoreDetail("JKS keystore", c.Alias)}, nil
	}
	_, cert, _, err := decode(c)
	switch {
	case err == nil:
		// Android does not check the expiry of a certificate at install time.
		return Info{Detail: keystoreDetail(cert.Subject.CommonName, c.Alias), Expires: cert.NotAfter}, nil
	case errors.Is(err, pkcs12.ErrIncorrectPassword):
		return Info{}, errors.New("The password does not open the file.")
	}
	return Info{}, errors.New("The file must be a JKS or PKCS#12 keystore with one key.")
}

func keystoreDetail(name, alias string) string {
	if alias == "" {
		return name
	}
	return name + ", alias " + alias
}

// jksPasswordMatches checks the digest that ends a JKS file.
func jksPasswordMatches(file []byte, password string) bool {
	hash := sha1.New()
	for _, unit := range utf16.Encode([]rune(password)) {
		hash.Write([]byte{byte(unit >> 8), byte(unit)})
	}
	hash.Write([]byte("Mighty Aphrodite"))
	body, digest := file[:len(file)-sha1.Size], file[len(file)-sha1.Size:]
	hash.Write(body)
	return subtle.ConstantTimeCompare(hash.Sum(nil), digest) == 1
}
