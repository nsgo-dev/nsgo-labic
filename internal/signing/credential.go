// Package signing defines the signing credentials a customer can store, checks
// them when they are saved, and tells which ones a build needs.
package signing

import (
	"slices"
	"strings"
)

// Kinds of credentials. A repository has one credential per kind and name.
const (
	// AppleCertificate is a certificate with its key. Its name is its role:
	// Distribution, DeveloperID or Installer.
	AppleCertificate = "apple_certificate"
	// AppleProfile is a provisioning profile. Its name is a role of Profiles.
	AppleProfile = "apple_profile"
	// AppleAPIKey is a team key of the App Store Connect API.
	AppleAPIKey        = "apple_api_key"
	WindowsCertificate = "windows_certificate"
	AndroidKeystore    = "android_keystore"
)

// Roles of Apple certificates.
const (
	Distribution = "distribution"
	DeveloperID  = "developer_id"
	Installer    = "installer"
)

// OnlyName is the name of credentials that a repository has one of.
const OnlyName = "default"

// ChannelStore is the build channel for app store packages.
const ChannelStore = "store"

// Credential is one decrypted credential. Fields that a kind does not use are
// empty.
type Credential struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	File []byte `json:"file"`
	// Password opens the file.
	Password string `json:"password,omitempty"`
	// Identity is the common name of an Apple certificate.
	Identity string `json:"identity,omitempty"`
	// KeyPassword and Alias belong to an Android keystore.
	KeyPassword string `json:"key_password,omitempty"`
	Alias       string `json:"alias,omitempty"`
	// KeyID and Issuer belong to an Apple API key.
	KeyID  string `json:"key_id,omitempty"`
	Issuer string `json:"issuer,omitempty"`
}

// Secrets returns the values that must not appear in a log.
func (c Credential) Secrets() []string {
	return []string{c.Password, c.KeyPassword, string(c.File)}
}

// ProfileRole is what a provisioning profile signs.
type ProfileRole struct {
	ID    string
	Label string
	// Target is ios, tvos, watchos or macos.
	Target string
	// Flag is the nsgo build flag that takes the profile.
	Flag string
}

// Profiles lists the profile roles. The profile of the app itself comes first
// for each target.
var Profiles = []ProfileRole{
	{"ios", "iOS app", "ios", "-profile"},
	{"ios_widgets", "iOS widgets", "ios", "-widgets-profile"},
	{"ios_share", "iOS share extension", "ios", "-share-profile"},
	{"ios_clip", "iOS App Clip", "ios", "-clip-profile"},
	{"ios_keyboard", "iOS keyboard", "ios", "-keyboard-profile"},
	{"tvos", "tvOS app", "tvos", "-profile"},
	{"watchos", "watchOS app package", "watchos", "-profile"},
	{"watchos_app", "watchOS app inside the package", "watchos", "-watch-profile"},
	{"macos", "Mac App Store app", "macos", "-macos-profile"},
	{"macos_widgets", "Mac App Store widgets", "macos", "-widgets-profile"},
	{"macos_quicklook", "Mac App Store Quick Look preview", "macos", "-quicklook-profile"},
	{"macos_thumbnail", "Mac App Store Quick Look thumbnail", "macos", "-quicklook-thumbnail-profile"},
}

// LookupProfile returns the role with the id.
func LookupProfile(id string) (ProfileRole, bool) {
	at := slices.IndexFunc(Profiles, func(p ProfileRole) bool { return p.ID == id })
	if at < 0 {
		return ProfileRole{}, false
	}
	return Profiles[at], true
}

// AppleTarget returns ios, tvos, watchos or macos for a build target that Apple
// certificates sign, else an empty string.
func AppleTarget(target string) string {
	switch {
	case target == "ios" || target == "tvos" || target == "watchos":
		return target
	case strings.HasPrefix(target, "macos_"):
		return "macos"
	}
	return ""
}

// Needed reports whether a build uses the credential. A build gets no others.
func Needed(kind, name, target, channel string) bool {
	apple := AppleTarget(target)
	direct := apple == "macos" && channel != ChannelStore
	switch kind {
	case AppleCertificate:
		switch name {
		case DeveloperID:
			return direct
		case Installer:
			return apple == "macos" && !direct
		}
		return apple != "" && !direct
	case AppleProfile:
		role, ok := LookupProfile(name)
		return ok && role.Target == apple && !direct
	case AppleAPIKey:
		return apple != ""
	case WindowsCertificate:
		return strings.HasPrefix(target, "windows_")
	case AndroidKeystore:
		return strings.HasPrefix(target, "android_")
	}
	// Variables and files that the customer named are for every build.
	return true
}
