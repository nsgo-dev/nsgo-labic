package buildrunner

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"crypto/x509"
	"debug/macho"
	"debug/pe"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/smallstep/pkcs7"
)

// maxSignature bounds a signature that is read into memory.
const maxSignature = 16 << 20

var errNoSigner = errors.New("the package has no signature that the runner can read")

// signerOf reads which certificate signed a package. It names the signer to the customer and checks nothing: the stores and the systems do that.
func signerOf(name string) (*Signer, error) {
	file, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	var cert *x509.Certificate
	switch size := info.Size(); strings.ToLower(filepath.Ext(name)) {
	case ".apk":
		cert, err = apkSigner(file, size)
	case ".aab":
		cert, err = zipSigner(file, size, func(entry string) bool {
			return path.Dir(entry) == "META-INF" && (path.Ext(entry) == ".RSA" || path.Ext(entry) == ".EC" || path.Ext(entry) == ".DSA")
		})
	case ".msix":
		cert, err = zipSigner(file, size, func(entry string) bool { return entry == "AppxSignature.p7x" })
	case ".exe":
		cert, err = programSigner(file)
	case ".dmg":
		cert, err = imageSigner(file, size)
	case ".ipa":
		cert, err = ipaSigner(file, size)
	case ".pkg":
		cert, err = installerSigner(file)
	default:
		return nil, errNoSigner
	}
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(cert.Raw)
	name = cert.Subject.CommonName
	return &Signer{Name: strings.ToValidUTF8(name[:min(len(name), 200)], ""), SHA256: hex.EncodeToString(sum[:])}, nil
}

// readPart returns a part of a file that its own headers name.
func readPart(file io.ReaderAt, at, size int64) ([]byte, error) {
	if at < 0 || size <= 0 || size > maxSignature {
		return nil, errNoSigner
	}
	out := make([]byte, size)
	if _, err := io.ReadFull(io.NewSectionReader(file, at, size), out); err != nil {
		return nil, err
	}
	return out, nil
}

// messageSigner returns the certificate that made a PKCS#7 signature.
func messageSigner(der []byte) (*x509.Certificate, error) {
	message, err := pkcs7.Parse(der)
	if err != nil {
		return nil, err
	}
	if cert := message.GetOnlySigner(); cert != nil {
		return cert, nil
	}
	return nil, errNoSigner
}

func zipSigner(file io.ReaderAt, size int64, isSignature func(entry string) bool) (*x509.Certificate, error) {
	archive, err := zip.NewReader(file, size)
	if err != nil {
		return nil, err
	}
	for _, entry := range archive.File {
		if isSignature(entry.Name) {
			der, err := readEntry(entry, maxSignature)
			if err != nil {
				return nil, err
			}
			return messageSigner(bytes.TrimPrefix(der, []byte("PKCX")))
		}
	}
	return nil, errNoSigner
}

func readEntry(entry *zip.File, limit int64) ([]byte, error) {
	content, err := entry.Open()
	if err != nil {
		return nil, err
	}
	defer content.Close()
	return io.ReadAll(io.LimitReader(content, limit))
}

// programSigner reads the Authenticode signature of a Windows program. Its entry in the directory holds an offset in the file, and eight bytes come before the signature.
func programSigner(file io.ReaderAt) (*x509.Certificate, error) {
	program, err := pe.NewFile(file)
	if err != nil {
		return nil, err
	}
	var entry pe.DataDirectory
	switch header := program.OptionalHeader.(type) {
	case *pe.OptionalHeader64:
		entry = header.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_SECURITY]
	case *pe.OptionalHeader32:
		entry = header.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_SECURITY]
	}
	der, err := readPart(file, int64(entry.VirtualAddress)+8, int64(entry.Size)-8)
	if err != nil {
		return nil, err
	}
	return messageSigner(der)
}

// IDs of the versions 2 and 3 of the APK signature, which start alike.
const (
	apkSignature2 = 0x7109871a
	apkSignature3 = 0xf05368c0
)

// apkSigner reads the APK Signing Block, which ends where the central directory of the archive starts.
func apkSigner(file io.ReaderAt, size int64) (*x509.Certificate, error) {
	tail, err := readPart(file, max(size-(22+1<<16), 0), min(size, 22+1<<16))
	if err != nil {
		return nil, err
	}
	end := bytes.LastIndex(tail, []byte("PK\x05\x06"))
	if end < 0 || len(tail) < end+20 {
		return nil, errNoSigner
	}
	directory := int64(binary.LittleEndian.Uint32(tail[end+16:]))
	footer, err := readPart(file, directory-24, 24)
	if err != nil || string(footer[8:]) != "APK Sig Block 42" {
		return nil, errNoSigner
	}
	length := binary.LittleEndian.Uint64(footer)
	if length < 24 || length > maxSignature {
		return nil, errNoSigner
	}
	block, err := readPart(file, directory-int64(length), int64(length)-24)
	if err != nil {
		return nil, err
	}
	for len(block) >= 12 {
		length := binary.LittleEndian.Uint64(block)
		if length < 4 || length > uint64(len(block)-8) {
			break
		}
		id, value := binary.LittleEndian.Uint32(block[8:]), block[12:8+length]
		block = block[8+length:]
		if id != apkSignature2 && id != apkSignature3 {
			continue
		}
		// The block nests the signers, the first signer, its signed data and the certificates, which come after the digests. The first certificate is the signer's.
		signers := cutPrefixed(&value)
		signer := cutPrefixed(&signers)
		data := cutPrefixed(&signer)
		cutPrefixed(&data)
		certificates := cutPrefixed(&data)
		return x509.ParseCertificate(cutPrefixed(&certificates))
	}
	return nil, errNoSigner
}

// cutPrefixed cuts off a value after its length.
func cutPrefixed(data *[]byte) []byte {
	if len(*data) < 4 {
		return nil
	}
	length := min(uint64(binary.LittleEndian.Uint32(*data)), uint64(len(*data)-4))
	value := (*data)[4 : 4+length]
	*data = (*data)[4+length:]
	return value
}

// Parts of an Apple code signature.
const (
	loadCodeSignature = 0x1d
	appleSignature    = 0xfade0cc0
	appleMessage      = 0xfade0b01
)

// codeSigner reads the certificate from an embedded Apple code signature. An ad hoc signature has none.
func codeSigner(signature []byte) (*x509.Certificate, error) {
	if len(signature) < 12 || binary.BigEndian.Uint32(signature) != appleSignature {
		return nil, errNoSigner
	}
	for i := range int(min(binary.BigEndian.Uint32(signature[8:]), 100)) {
		if len(signature) < 12+8*i+8 {
			break
		}
		at := int64(binary.BigEndian.Uint32(signature[12+8*i+4:]))
		if at+8 > int64(len(signature)) || binary.BigEndian.Uint32(signature[at:]) != appleMessage {
			continue
		}
		length := int64(binary.BigEndian.Uint32(signature[at+4:]))
		if length <= 8 || at+length > int64(len(signature)) {
			break
		}
		return messageSigner(signature[at+8 : at+length])
	}
	return nil, errNoSigner
}

// imageSigner reads the signature that the trailer of a disk image names.
func imageSigner(file io.ReaderAt, size int64) (*x509.Certificate, error) {
	trailer, err := readPart(file, size-512, 512)
	if err != nil || string(trailer[:4]) != "koly" {
		return nil, errNoSigner
	}
	signature, err := readPart(file, int64(binary.BigEndian.Uint64(trailer[296:])), int64(binary.BigEndian.Uint64(trailer[304:])))
	if err != nil {
		return nil, err
	}
	return codeSigner(signature)
}

// ipaSigner reads the signature of the app's program, which has the name of the bundle.
func ipaSigner(file io.ReaderAt, size int64) (*x509.Certificate, error) {
	archive, err := zip.NewReader(file, size)
	if err != nil {
		return nil, err
	}
	for _, entry := range archive.File {
		bundle := path.Dir(entry.Name)
		if path.Dir(bundle) != "Payload" || path.Base(bundle) != path.Base(entry.Name)+".app" {
			continue
		}
		content, err := readEntry(entry, MaxArtifactBytes)
		if err != nil {
			return nil, err
		}
		program, err := macho.NewFile(bytes.NewReader(content))
		if err != nil {
			return nil, err
		}
		for _, load := range program.Loads {
			if raw := load.Raw(); len(raw) >= 16 && program.ByteOrder.Uint32(raw) == loadCodeSignature {
				signature, err := readPart(bytes.NewReader(content), int64(program.ByteOrder.Uint32(raw[8:])), int64(program.ByteOrder.Uint32(raw[12:])))
				if err != nil {
					return nil, err
				}
				return codeSigner(signature)
			}
		}
	}
	return nil, errNoSigner
}

// installerSigner reads the first certificate in the table of contents of a Mac installer package, which is the signer's.
func installerSigner(file io.ReaderAt) (*x509.Certificate, error) {
	header, err := readPart(file, 0, 28)
	if err != nil || string(header[:4]) != "xar!" {
		return nil, errNoSigner
	}
	compressed, err := readPart(file, int64(binary.BigEndian.Uint16(header[4:])), int64(binary.BigEndian.Uint64(header[8:])))
	if err != nil {
		return nil, err
	}
	content, err := zlib.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	var table struct {
		Certificates []string `xml:"toc>signature>KeyInfo>X509Data>X509Certificate"`
	}
	if err := xml.NewDecoder(io.LimitReader(content, maxSignature)).Decode(&table); err != nil {
		return nil, err
	}
	if len(table.Certificates) == 0 {
		return nil, errNoSigner
	}
	der, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(table.Certificates[0]), ""))
	if err != nil {
		return nil, err
	}
	return x509.ParseCertificate(der)
}
