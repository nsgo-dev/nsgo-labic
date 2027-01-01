//go:build darwin && cgo

package main

/*
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <Security/Security.h>
#include <stdlib.h>

// Only export the private identity for the leaf in the app's profile.
static OSStatus exportIdentity(const UInt8 *der, int length, const char *password, CFDataRef *out) {
 const void *keys[] = {kSecClass, kSecReturnRef, kSecMatchLimit};
 const void *values[] = {kSecClassIdentity, kCFBooleanTrue, kSecMatchLimitAll};
 CFDictionaryRef query = CFDictionaryCreate(NULL, keys, values, 3, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
 CFTypeRef result = NULL;
 OSStatus status = SecItemCopyMatching(query, &result);
 CFRelease(query);
 if (status != errSecSuccess) return status;
 CFArrayRef items = (CFArrayRef)result;
 CFDataRef expected = CFDataCreate(NULL, der, length);
 SecIdentityRef identity = NULL;
 for (CFIndex i = 0; i < CFArrayGetCount(items); i++) {
     SecIdentityRef candidate = (SecIdentityRef)CFArrayGetValueAtIndex(items, i);
     SecCertificateRef cert = NULL;
     if (SecIdentityCopyCertificate(candidate, &cert) != errSecSuccess) continue;
     CFDataRef data = SecCertificateCopyData(cert);
     CFRelease(cert);
     Boolean match = CFEqual(data, expected);
     CFRelease(data);
     if (match) {
         identity = candidate;
         break;
     }
 }
 CFRelease(expected);
 if (!identity) {
     CFRelease(items);
     return errSecItemNotFound;
 }
 CFStringRef pass = CFStringCreateWithCString(NULL, password, kCFStringEncodingUTF8);
 SecItemImportExportKeyParameters params = { .version = SEC_KEY_IMPORT_EXPORT_PARAMS_VERSION, .passphrase = pass };
 status = SecItemExport(identity,kSecFormatPKCS12,0,&params,out);
 CFRelease(pass);
 CFRelease(items);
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
