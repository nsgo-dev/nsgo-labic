package buildrunner

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"debug/macho"
	"debug/pe"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/smallstep/pkcs7"
)

// newCertificate makes a self-signed certificate for signing code, or one for a server when hosts are given.
func newCertificate(t *testing.T, name string, hosts ...string) (*x509.Certificate, *rsa.PrivateKey) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning},
	}
	if len(hosts) > 0 {
		template.DNSNames, template.ExtKeyUsage = hosts, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		template.IsCA, template.BasicConstraintsValid, template.KeyUsage = true, true, x509.KeyUsageDigitalSignature|x509.KeyUsageCertSign
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert, key
}

func fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:])
}

func zipOf(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	for name, content := range files {
		entry, err := archive.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// prefixed puts the length in front of values that follow each other.
func prefixed(values ...[]byte) []byte {
	content := bytes.Join(values, nil)
	return append(binary.LittleEndian.AppendUint32(nil, uint32(len(content))), content...)
}

// signedAPK puts an APK Signing Block with another entry and the signature in front of the central directory.
func signedAPK(archive, signature []byte) []byte {
	pair := func(id uint32, value []byte) []byte {
		out := binary.LittleEndian.AppendUint64(nil, uint64(4+len(value)))
		return append(binary.LittleEndian.AppendUint32(out, id), value...)
	}
	pairs := append(pair(0x42726577, make([]byte, 40)), pair(apkSignature2, signature)...)
	size := binary.LittleEndian.AppendUint64(nil, uint64(len(pairs)+24))
	block := append(append(append(append([]byte{}, size...), pairs...), size...), "APK Sig Block 42"...)
	end := len(archive) - 22
	directory := binary.LittleEndian.Uint32(archive[end+16:])
	out := append(append(append([]byte{}, archive[:directory]...), block...), archive[directory:]...)
	binary.LittleEndian.PutUint32(out[len(out)-6:], directory+uint32(len(block)))
	return out
}

// appleSigned is a code signature with a requirement and, unless it is ad hoc, a message.
func appleSigned(message []byte) []byte {
	blob := func(magic uint32, content []byte) []byte {
		out := binary.BigEndian.AppendUint32(nil, magic)
		return append(binary.BigEndian.AppendUint32(out, uint32(8+len(content))), content...)
	}
	blobs := [][]byte{blob(0xfade0c01, make([]byte, 4)), blob(appleMessage, message)}
	header, content := binary.BigEndian.AppendUint32(nil, uint32(len(blobs))), []byte{}
	for i, b := range blobs {
		header = binary.BigEndian.AppendUint32(header, []uint32{2, 0x10000}[i])
		header = binary.BigEndian.AppendUint32(header, uint32(12+8*len(blobs)+len(content)))
		content = append(content, b...)
	}
	return blob(appleSignature, append(header, content...))
}

func signedProgram(t *testing.T, signature []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	header := pe.OptionalHeader64{Magic: 0x20b, NumberOfRvaAndSizes: 16}
	at := 4 + 20 + binary.Size(header)
	header.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_SECURITY] = pe.DataDirectory{VirtualAddress: uint32(at), Size: uint32(8 + len(signature))}
	out.WriteString("PE\x00\x00")
	for _, part := range []any{pe.FileHeader{Machine: pe.IMAGE_FILE_MACHINE_AMD64, SizeOfOptionalHeader: uint16(binary.Size(header))}, header, uint32(8 + len(signature)), uint32(0x20200)} {
		if err := binary.Write(&out, binary.LittleEndian, part); err != nil {
			t.Fatal(err)
		}
	}
	// A program starts with a stub for DOS, which says where the rest is.
	stub := make([]byte, 96)
	copy(stub, "MZ")
	stub[0x3c] = 96
	content := append(out.Bytes(), signature...)
	binary.LittleEndian.PutUint32(content[4+20+binary.Size(header)-16*8+4*8:], uint32(at+len(stub)))
	return append(stub, content...)
}

func signedMachO(t *testing.T, signature []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	for _, part := range []any{
		macho.FileHeader{Magic: macho.Magic64, Cpu: macho.CpuArm64, Type: macho.TypeExec, Ncmd: 1, Cmdsz: 16}, uint32(0),
		[]uint32{loadCodeSignature, 16, 48, uint32(len(signature))},
	} {
		if err := binary.Write(&out, binary.LittleEndian, part); err != nil {
			t.Fatal(err)
		}
	}
	return append(out.Bytes(), signature...)
}

func signedImage(signature []byte) []byte {
	trailer := make([]byte, 512)
	copy(trailer, "koly")
	binary.BigEndian.PutUint64(trailer[296:], 100)
	binary.BigEndian.PutUint64(trailer[304:], uint64(len(signature)))
	return append(append(make([]byte, 100), signature...), trailer...)
}

func signedInstaller(t *testing.T, certs ...*x509.Certificate) []byte {
	t.Helper()
	text := `<?xml version="1.0" encoding="UTF-8"?><xar><toc><signature style="RSA"><KeyInfo xmlns="http://www.w3.org/2000/09/xmldsig#"><X509Data>`
	for _, cert := range certs {
		text += "<X509Certificate>" + base64.StdEncoding.EncodeToString(cert.Raw) + "\n</X509Certificate>"
	}
	var table bytes.Buffer
	w := zlib.NewWriter(&table)
	if _, err := w.Write([]byte(text + `</X509Data></KeyInfo></signature></toc></xar>`)); err != nil {
		t.Fatal(err)
	}
	w.Close()
	out := append([]byte("xar!"), 0, 28, 0, 1)
	out = binary.BigEndian.AppendUint64(out, uint64(table.Len()))
	out = binary.BigEndian.AppendUint64(out, uint64(len(text)))
	return append(append(out, 0, 0, 0, 1), table.Bytes()...)
}

func TestSignerOf(t *testing.T) {
	leaf, key := newCertificate(t, "Acme Inc.")
	other, _ := newCertificate(t, "Authority")
	message := func() []byte {
		signed, err := pkcs7.NewSignedData([]byte("content"))
		if err != nil {
			t.Fatal(err)
		}
		// The order of the certificates says nothing about the signer.
		signed.AddCertificate(other)
		if err := signed.AddSigner(leaf, key, pkcs7.SignerInfoConfig{}); err != nil {
			t.Fatal(err)
		}
		der, err := signed.Finish()
		if err != nil {
			t.Fatal(err)
		}
		return der
	}()
	files := map[string][]byte{"classes.dex": []byte("dex")}
	signedData := prefixed(prefixed(prefixed([]byte("digest"))), prefixed(prefixed(leaf.Raw), prefixed(other.Raw)), prefixed())
	dir := t.TempDir()
	for name, content := range map[string][]byte{
		"app.apk":  signedAPK(zipOf(t, files), prefixed(prefixed(signedData, prefixed(), prefixed()))),
		"app.aab":  zipOf(t, map[string][]byte{"META-INF/KEY.SF": []byte("x"), "META-INF/KEY.RSA": message}),
		"app.msix": zipOf(t, map[string][]byte{"AppxManifest.xml": []byte("x"), "AppxSignature.p7x": append([]byte("PKCX"), message...)}),
		"app.exe":  signedProgram(t, message),
		"app.dmg":  signedImage(appleSigned(message)),
		"app.ipa":  zipOf(t, map[string][]byte{"Payload/Acme.app/Info.plist": []byte("x"), "Payload/Acme.app/Acme": signedMachO(t, appleSigned(message))}),
		"app.pkg":  signedInstaller(t, leaf, other),
	} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		signer, err := signerOf(path)
		if err != nil {
			t.Errorf("%s: %v", name, err)
		} else if signer.Name != "Acme Inc." || signer.SHA256 != fingerprint(leaf) {
			t.Errorf("%s was signed by %+v", name, signer)
		}
		// A damaged file must not stop the runner.
		for cut := range min(len(content), 600) {
			if err := os.WriteFile(path, content[:len(content)-cut-1], 0o600); err != nil {
				t.Fatal(err)
			}
			_, _ = signerOf(path)
		}
	}
	for name, content := range map[string][]byte{
		"plain.apk":  zipOf(t, files),
		"plain.aab":  zipOf(t, files),
		"plain.exe":  signedProgram(t, nil),
		"adhoc.dmg":  signedImage(appleSigned(nil)),
		"plain.deb":  []byte("deb"),
		"plain.dmg":  signedImage(nil),
		"adhoc.ipa":  zipOf(t, map[string][]byte{"Payload/Acme.app/Acme": signedMachO(t, appleSigned(nil))}),
		"plain.pkg":  signedInstaller(t),
		"plain.msix": zipOf(t, files),
	} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		if signer, err := signerOf(path); !errors.Is(err, errNoSigner) {
			t.Errorf("%s: %+v, %v", name, signer, err)
		}
	}
}
