package signing

import (
	"slices"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

// Variables of a customer that make the build machine sign Windows packages with Azure Artifact Signing, which was called Trusted Signing. It needs all of them. The command nsgo-cloud-sign reads them too.
const (
	AzureTenant   = "NSGO_AZURE_TENANT_ID"
	AzureClient   = "NSGO_AZURE_CLIENT_ID"
	AzureSecret   = "NSGO_AZURE_CLIENT_SECRET"
	AzureEndpoint = "NSGO_AZURE_SIGNING_ENDPOINT"
	AzureAccount  = "NSGO_AZURE_SIGNING_ACCOUNT"
	AzureProfile  = "NSGO_AZURE_SIGNING_PROFILE"
)

var AzureVariables = []string{AzureTenant, AzureClient, AzureSecret, AzureEndpoint, AzureAccount, AzureProfile}

// UsesAzure reports whether a build with these variables signs with Azure Artifact Signing. The Microsoft Store signs what it publishes, so its packages do not use up signatures.
func UsesAzure(variables []string, target, channel string) bool {
	return SystemOf(target) == "windows" && channel != ChannelStore &&
		!slices.ContainsFunc(AzureVariables, func(name string) bool { return !slices.Contains(variables, name) })
}

// System is what variables and files can be narrowed to.
type System struct{ ID, Label string }

var Systems = []System{
	{"linux", "Linux"}, {"windows", "Windows"}, {"macos", "macOS"}, {"android", "Android"},
	{"ios", "iOS"}, {"tvos", "tvOS"}, {"watchos", "watchOS"}, {"web", "Web"},
}

// SystemOf returns the system of a build target, such as windows for windows_x64.
func SystemOf(target string) string {
	system, _, _ := strings.Cut(target, "_")
	return system
}

// Values of Scope.Packages.
const (
	PackagesDirect = "direct"
	PackagesStore  = "store"
)

// Scope says which builds get a variable or a file.
type Scope struct {
	// Systems is nil for every build, which is what values from before there was a choice have.
	Systems []string `json:"systems"`
	// Packages is empty for both kinds of packages.
	Packages string `json:"packages"`
}

// String describes the scope to people.
func (s Scope) String() string {
	if s.Systems == nil {
		return "every target"
	}
	var labels []string
	for _, system := range Systems {
		if slices.Contains(s.Systems, system.ID) {
			labels = append(labels, system.Label)
		}
	}
	text := strings.Join(labels, ", ")
	switch s.Packages {
	case PackagesDirect:
		text += ", direct downloads only"
	case PackagesStore:
		text += ", app stores only"
	}
	return text
}

// Valid reports whether a customer can choose the scope.
func (s Scope) Valid() bool {
	unknown := func(id string) bool {
		return !slices.ContainsFunc(Systems, func(system System) bool { return system.ID == id })
	}
	return len(s.Systems) > 0 && !slices.ContainsFunc(s.Systems, unknown) && slices.Contains([]string{"", PackagesDirect, PackagesStore}, s.Packages)
}

func (s Scope) includes(target, channel string) bool {
	packages := PackagesDirect
	if channel == ChannelStore {
		packages = PackagesStore
	}
	return s.Systems == nil || slices.Contains(s.Systems, SystemOf(target)) && (s.Packages == "" || s.Packages == packages)
}

// Suggested holds the scopes that the page proposes for variables that nsgo or the build machine knows. An app store updates its apps itself, so only the other packages need the key of the updates.
var Suggested = func() map[string]Scope {
	scopes := map[string]Scope{"NSGO_UPDATES_KEY": {Systems: []string{"linux", "windows", "macos", "android"}, Packages: PackagesDirect}}
	for _, name := range AzureVariables {
		scopes[name] = Scope{Systems: []string{"windows"}, Packages: PackagesDirect}
	}
	return scopes
}()

// deliveryNames start the names of the variables that nsgo reads only to upload packages to a store, which a build does not do.
var deliveryNames = []string{"NSGO_PLAY_", "NSGO_APP_STORE_", "NSGO_MICROSOFT_", "NSGO_APPGALLERY_", "NSGO_OPPO_", "NSGO_VIVO_", "NSGO_XIAOMI_"}

// ForDelivery reports whether no build needs a variable of this name.
func ForDelivery(name string) bool {
	return slices.ContainsFunc(deliveryNames, func(prefix string) bool { return strings.HasPrefix(name, prefix) })
}

// Saved is a stored signing input, as it is known without opening it.
type Saved struct {
	Kind, Name string
	Scope      Scope
	ExpiresAt  *time.Time
}

// Choice is what a build gets of the saved inputs, and how that signs its packages.
type Choice struct {
	// Deliver holds the positions of the inputs.
	Deliver []int
	State   cloudapi.SigningState
	// Missing says what the packages need besides, such as "an Android keystore".
	Missing string
	// Needs are the parts of Missing, so that a page can offer to add each.
	Needs []Need
	// Azure is set for a build that signs with Azure Artifact Signing.
	Azure bool
}

// Need is an input that the packages lack.
type Need struct {
	Kind, Name string
	// Text names it, such as "an Android keystore".
	Text    string
	Expired bool
}

// selection is a choice in the making.
type selection struct {
	saved   []Saved
	now     time.Time
	choice  Choice
	missing []string
	expired bool
}

// find returns the position of an input that can still sign, or -1. Android accepts a keystore whose certificate has expired.
func (s *selection) find(kind, name string) int {
	return slices.IndexFunc(s.saved, func(input Saved) bool {
		return input.Kind == kind && input.Name == name && !s.hasExpired(input)
	})
}

func (s *selection) hasExpired(input Saved) bool {
	return input.ExpiresAt != nil && s.now.After(*input.ExpiresAt) && input.Kind != AndroidKeystore
}

// require delivers an input, or names it as missing.
func (s *selection) require(kind, name, what string) bool {
	at := s.find(kind, name)
	if at >= 0 {
		s.choice.Deliver = append(s.choice.Deliver, at)
		return true
	}
	s.lack(kind, name, what)
	return false
}

func (s *selection) lack(kind, name, what string) {
	expired := slices.ContainsFunc(s.saved, func(input Saved) bool { return input.Kind == kind && input.Name == name })
	if expired {
		s.expired = true
		what += " that has not expired"
	}
	s.missing = append(s.missing, what)
	s.choice.Needs = append(s.choice.Needs, Need{Kind: kind, Name: name, Text: what, Expired: expired})
}

// Choose returns what a build gets. A credential goes only to a build whose packages it signs, because everyone who can change the code of the build can read it there. An App Store Connect key can do much more than sign, so it goes only to a build that notarizes or that has no profile.
func Choose(saved []Saved, target, channel string, now time.Time) Choice {
	s := &selection{saved: saved, now: now}
	var variables []string
	for i, input := range saved {
		if (input.Kind == Variable || input.Kind == File) && input.Scope.includes(target, channel) {
			s.choice.Deliver = append(s.choice.Deliver, i)
			if input.Kind == Variable {
				variables = append(variables, input.Name)
			}
		}
	}
	custom := len(s.choice.Deliver)
	needed := true
	switch system := SystemOf(target); {
	case system == "android":
		s.require(AndroidKeystore, OnlyName, "an Android keystore")
	case system == "windows":
		// The Microsoft Store signs what it publishes.
		needed = channel != ChannelStore
		switch at := s.find(WindowsCertificate, OnlyName); {
		case at >= 0:
			s.choice.Deliver = append(s.choice.Deliver, at)
		case UsesAzure(variables, target, channel):
			s.choice.Azure = true
		case needed:
			s.lack(WindowsCertificate, OnlyName, "a Windows certificate")
		}
	case system == "macos" && channel != ChannelStore:
		if s.require(AppleCertificate, DeveloperID, "a Developer ID Application certificate") {
			if key := s.find(AppleAPIKey, OnlyName); key >= 0 {
				s.choice.Deliver = append(s.choice.Deliver, key)
			}
		}
	case AppleTarget(target) != "":
		s.apple(AppleTarget(target))
	default:
		needed = false
	}
	switch {
	case len(s.missing) > 0 && s.expired:
		s.choice.State = cloudapi.SigningExpired
	case len(s.missing) > 0:
		s.choice.State = cloudapi.SigningMissing
	case needed || len(s.choice.Deliver) > custom:
		s.choice.State = cloudapi.SigningSigned
	default:
		s.choice.State = cloudapi.SigningNotNeeded
	}
	s.choice.Missing = strings.Join(s.missing, " and ")
	slices.Sort(s.choice.Deliver)
	return s.choice
}

// apple chooses for packages that a distribution certificate signs.
func (s *selection) apple(target string) {
	certificates := s.require(AppleCertificate, Distribution, "an Apple Distribution certificate")
	if target == "macos" {
		certificates = s.require(AppleCertificate, Installer, "a Mac Installer Distribution certificate") && certificates
	}
	for i, input := range s.saved {
		if role, ok := LookupProfile(input.Name); ok && input.Kind == AppleProfile && role.Target == target && !s.hasExpired(input) {
			s.choice.Deliver = append(s.choice.Deliver, i)
		}
	}
	if s.find(AppleProfile, target) >= 0 {
		return
	}
	switch key := s.find(AppleAPIKey, OnlyName); {
	case key < 0:
		s.lack(AppleProfile, target, "a provisioning profile or an App Store Connect key")
	case certificates:
		// Without a certificate, nsgo sign would make one in the customer's account.
		s.choice.Deliver = append(s.choice.Deliver, key)
	}
}
