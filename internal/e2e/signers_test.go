//go:build e2e

package e2e

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"debug/pe"
	"encoding/asn1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"software.sslmate.com/src/go-pkcs12"
)

const filePassword = "e2e-file-password"

// signingFile makes a key with a self-signed code signing certificate. It returns
// them as a PKCS#12 file, which serves as a .pfx and as an Android keystore, and
// the certificate's fingerprint.
func signingFile(t *testing.T, name string) ([]byte, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(1, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	file, err := pkcs12.Modern.Encode(key, cert, nil, filePassword)
	if err != nil {
		t.Fatal(err)
	}
	return file, fingerprint(cert)
}

func fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:])
}

// signer returns the fingerprint of the one certificate that signed a package.
func signer(name string, raw []byte) (string, error) {
	var (
		certs []*x509.Certificate
		err   error
	)
	switch filepath.Ext(name) {
	case ".apk":
		certs, err = apkSigners(raw)
	case ".aab":
		certs, err = jarSigners(raw)
	case ".exe":
		certs, err = exeSigners(raw)
	default:
		return "", fmt.Errorf("no signature is known for %s", name)
	}
	if err != nil {
		return "", err
	}
	if len(certs) != 1 {
		return "", fmt.Errorf("%s has %d signer certificates", name, len(certs))
	}
	return fingerprint(certs[0]), nil
}

// pkcs7Certificates returns the certificates of a PKCS#7 SignedData.
func pkcs7Certificates(der []byte) ([]*x509.Certificate, error) {
	var info struct {
		Type    asn1.ObjectIdentifier
		Content asn1.RawValue
	}
	if _, err := asn1.Unmarshal(der, &info); err != nil {
		return nil, err
	}
	var signed struct {
		Version                        int
		Digests, Content, Certificates asn1.RawValue
	}
	if _, err := asn1.Unmarshal(info.Content.Bytes, &signed); err != nil {
		return nil, err
	}
	return x509.ParseCertificates(signed.Certificates.Bytes)
}

// jarSigners reads the signature block file of an app bundle.
func jarSigners(raw []byte) ([]*x509.Certificate, error) {
	archive, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, err
	}
	for _, entry := range archive.File {
		if strings.HasPrefix(entry.Name, "META-INF/") && strings.HasSuffix(entry.Name, ".RSA") {
			file, err := entry.Open()
			if err != nil {
				return nil, err
			}
			defer file.Close()
			der, err := io.ReadAll(file)
			if err != nil {
				return nil, err
			}
			return pkcs7Certificates(der)
		}
	}
	return nil, errors.New("the bundle is not signed")
}

// exeSigners reads the Authenticode signature of a Windows program. Its data
// directory entry holds a file offset, and a header of eight bytes comes first.
func exeSigners(raw []byte) ([]*x509.Certificate, error) {
	file, err := pe.NewFile(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	var entry pe.DataDirectory
	switch header := file.OptionalHeader.(type) {
	case *pe.OptionalHeader64:
		entry = header.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_SECURITY]
	case *pe.OptionalHeader32:
		entry = header.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_SECURITY]
	}
	if entry.Size <= 8 || uint64(entry.VirtualAddress)+uint64(entry.Size) > uint64(len(raw)) {
		return nil, errors.New("the program is not signed")
	}
	return pkcs7Certificates(raw[entry.VirtualAddress+8 : entry.VirtualAddress+entry.Size])
}

// apkSigners reads the APK Signing Block, which ends where the central directory
// of the archive starts.
func apkSigners(raw []byte) ([]*x509.Certificate, error) {
	invalid := errors.New("the APK Signing Block is not readable")
	end := bytes.LastIndex(raw, []byte("PK\x05\x06"))
	if end < 0 || len(raw) < end+20 {
		return nil, invalid
	}
	directory := int(binary.LittleEndian.Uint32(raw[end+16:]))
	if directory < 24 || directory > end || string(raw[directory-16:directory]) != "APK Sig Block 42" {
		return nil, errors.New("the APK is not signed")
	}
	size := int(binary.LittleEndian.Uint64(raw[directory-24:]))
	if size < 24 || size > directory-8 {
		return nil, invalid
	}
	// next cuts off a value that its length precedes.
	next := func(data *[]byte) []byte {
		if len(*data) < 4 {
			return nil
		}
		length := min(int(binary.LittleEndian.Uint32(*data)), len(*data)-4)
		value := (*data)[4 : 4+length]
		*data = (*data)[4+length:]
		return value
	}
	for pairs := raw[directory-size : directory-24]; len(pairs) >= 12; {
		length := int(binary.LittleEndian.Uint64(pairs))
		if length < 4 || length > len(pairs)-8 {
			return nil, invalid
		}
		id, value := binary.LittleEndian.Uint32(pairs[8:]), pairs[12:8+length]
		pairs = pairs[8+length:]
		// Schemes 2 and 3 start alike: signers, signed data, digests, certificates.
		if id != 0x7109871a && id != 0xf05368c0 {
			continue
		}
		signers := next(&value)
		one := next(&signers)
		data := next(&one)
		next(&data)
		list := next(&data)
		certs, err := x509.ParseCertificates(next(&list))
		if err == nil && (len(signers) > 0 || len(list) > 0) {
			err = errors.New("the APK has more than one signer")
		}
		return certs, err
	}
	return nil, errors.New("the APK has no signature of scheme 2 or 3")
}

// checkAdHoc mounts a disk image and checks the signature of the app in it. The
// signature that Go's linker adds covers no bundle, so it does not pass.
func checkAdHoc(t *testing.T, image string) {
	t.Helper()
	mount := t.TempDir()
	run := func(name string, args ...string) string {
		out, err := exec.Command(name, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	run("hdiutil", "attach", "-readonly", "-nobrowse", "-mountpoint", mount, image)
	defer run("hdiutil", "detach", "-force", mount)
	apps, err := filepath.Glob(filepath.Join(mount, "*.app"))
	if err != nil || len(apps) != 1 {
		t.Fatalf("apps in %s: %v %v", image, apps, err)
	}
	run("codesign", "--verify", "--deep", "--strict", apps[0])
	details := run("codesign", "--display", "--verbose=2", apps[0])
	if !strings.Contains(details, "Signature=adhoc") || strings.Contains(details, "linker-signed") {
		t.Fatalf("the app has no ad hoc signature:\n%s", details)
	}
	t.Logf("%s: codesign verified an ad hoc signature", filepath.Base(image))
}
