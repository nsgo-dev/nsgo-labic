//go:build darwin && cgo

package main

/*
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <Security/Security.h>
#include <stdlib.h>

// Only export the private identity for the leaf in the app's profile.
static OSStatus exportIdentity(const UInt8 *der, int length, const char *password, CFDataRef *out) {
 CFDataRef data = CFDataCreate(NULL, der, length);
 SecCertificateRef cert = SecCertificateCreateWithData(NULL, data);
 CFRelease(data);
 if (!cert) return errSecDecode;
 SecIdentityRef identity = NULL;
 OSStatus status = SecIdentityCreateWithCertificate(NULL, cert, &identity);
 CFRelease(cert);
 if (status != errSecSuccess) return status;
 CFStringRef pass = CFStringCreateWithCString(NULL, password, kCFStringEncodingUTF8);
 SecItemImportExportKeyParameters params = { .version = SEC_KEY_IMPORT_EXPORT_PARAMS_VERSION, .passphrase = pass };
 status = SecItemExport(identity,kSecFormatPKCS12,0,&params,out);
 CFRelease(pass);
 CFRelease(identity);
 return status;
}
*/
import "C"

import (
	"errors"
	"fmt"
	"unsafe"
)

func exportIdentity(der []byte, password string) ([]byte, error) {
	if len(der) == 0 {
		return nil, errors.New("missing certificate")
	}
	p := C.CString(password)
	defer C.free(unsafe.Pointer(p))
	var data C.CFDataRef
	status := C.exportIdentity((*C.UInt8)(unsafe.Pointer(&der[0])), C.int(len(der)), p, &data)
	if status != 0 {
		return nil, fmt.Errorf("macOS could not authorize this distribution identity (%d)", status)
	}
	defer C.CFRelease(C.CFTypeRef(data))
	return C.GoBytes(unsafe.Pointer(C.CFDataGetBytePtr(data)), C.int(C.CFDataGetLength(data))), nil
}
