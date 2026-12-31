package signing

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

// everything is a repository with every credential, and with variables of every scope.
func everything() []Saved {
	saved := []Saved{
		{Kind: AppleCertificate, Name: Distribution}, {Kind: AppleCertificate, Name: DeveloperID}, {Kind: AppleCertificate, Name: Installer},
		{Kind: AppleAPIKey, Name: OnlyName}, {Kind: WindowsCertificate, Name: OnlyName}, {Kind: AndroidKeystore, Name: OnlyName},
		{Kind: Variable, Name: "NSGO_OLD"}, {Kind: File, Name: "assets/old.txt"},
		{Kind: Variable, Name: "NSGO_UPDATES_KEY", Scope: Suggested["NSGO_UPDATES_KEY"]},
		{Kind: Variable, Name: "NSGO_STORES", Scope: Scope{Systems: []string{"ios", "android"}, Packages: PackagesStore}},
		{Kind: File, Name: "web.json", Scope: Scope{Systems: []string{"web"}}},
	}
	for _, role := range Profiles {
		saved = append(saved, Saved{Kind: AppleProfile, Name: role.ID})
	}
	return saved
}

func without(saved []Saved, kind, name string) []Saved {
	return slices.DeleteFunc(slices.Clone(saved), func(s Saved) bool { return s.Kind == kind && s.Name == name })
}

func expired(saved []Saved, kind, name string) []Saved {
	saved = slices.Clone(saved)
	past := now.Add(-time.Hour)
	for i := range saved {
		if saved[i].Kind == kind && saved[i].Name == name {
			saved[i].ExpiresAt = &past
		}
	}
	return saved
}

func delivered(saved []Saved, choice Choice) string {
	var names []string
	for _, i := range choice.Deliver {
		names = append(names, saved[i].Kind+"/"+saved[i].Name)
	}
	slices.Sort(names)
	return strings.Join(names, " ")
}

func TestChooseDeliversOnlyWhatABuildNeeds(t *testing.T) {
	const (
		old      = "env/NSGO_OLD file/assets/old.txt"
		updates  = "env/NSGO_OLD env/NSGO_UPDATES_KEY file/assets/old.txt"
		ios      = "apple_certificate/distribution apple_profile/ios apple_profile/ios_clip apple_profile/ios_keyboard apple_profile/ios_share apple_profile/ios_widgets"
		tvos     = "apple_certificate/distribution apple_profile/tvos " + old
		watchos  = "apple_certificate/distribution apple_profile/watchos apple_profile/watchos_app " + old
		macStore = "apple_certificate/distribution apple_certificate/installer apple_profile/macos apple_profile/macos_quicklook apple_profile/macos_thumbnail apple_profile/macos_widgets " + old
		direct   = "apple_api_key/default apple_certificate/developer_id " + updates
	)
	all := everything()
	for _, tc := range []struct{ target, channel, want string }{
		{"linux_x64", "", updates},
		{"linux_x64", ChannelStore, old},
		{"linux_arm64", "", updates},
		{"linux_arm64", ChannelStore, old},
		{"windows_x64", "", updates + " windows_certificate/default"},
		{"windows_x64", ChannelStore, old + " windows_certificate/default"},
		{"windows_arm64", "", updates + " windows_certificate/default"},
		{"windows_arm64", ChannelStore, old + " windows_certificate/default"},
		{"android_arm64", "", "android_keystore/default " + updates},
		{"android_arm64", ChannelStore, "android_keystore/default env/NSGO_OLD env/NSGO_STORES file/assets/old.txt"},
		{"web", "", old + " file/web.json"},
		{"macos_universal", "", direct},
		{"macos_universal", ChannelStore, macStore},
		{"macos_arm64", "", direct},
		{"macos_arm64", ChannelStore, macStore},
		{"macos_x64", "", direct},
		{"macos_x64", ChannelStore, macStore},
		{"ios", "", ios + " " + old},
		{"ios", ChannelStore, ios + " env/NSGO_OLD env/NSGO_STORES file/assets/old.txt"},
		{"tvos", "", tvos},
		{"tvos", ChannelStore, tvos},
		{"watchos", "", watchos},
		{"watchos", ChannelStore, watchos},
	} {
		choice := Choose(all, tc.target, tc.channel, now)
		if got := delivered(all, choice); got != tc.want {
			t.Errorf("%s %q gets\n%s, want\n%s", tc.target, tc.channel, got, tc.want)
		}
		want := cloudapi.SigningSigned
		if tc.target == "web" || strings.HasPrefix(tc.target, "linux_") {
			want = cloudapi.SigningNotNeeded
		}
		if choice.State != want || choice.Missing != "" {
			t.Errorf("%s %q is %s, missing %q", tc.target, tc.channel, choice.State, choice.Missing)
		}
	}
}

func TestChooseWithoutEverything(t *testing.T) {
	all := everything()
	bare := []Saved{{Kind: AppleAPIKey, Name: OnlyName}}
	var azure []Saved
	for _, name := range AzureVariables {
		azure = append(azure, Saved{Kind: Variable, Name: name, Scope: Suggested[name]})
	}
	for _, tc := range []struct {
		name, target, channel string
		saved                 []Saved
		// has and hasNot are parts of what the build gets.
		has, hasNot string
		state       cloudapi.SigningState
		missing     string
	}{
		{"the key gets a missing profile", "ios", ChannelStore, without(all, AppleProfile, "ios"), "apple_api_key", "", cloudapi.SigningSigned, ""},
		{"the profile of an extension is not the app's", "ios", "", without(all, AppleProfile, "ios_widgets"), "", "apple_api_key", cloudapi.SigningSigned, ""},
		{"the key gets a new profile for an expired one", "macos_x64", ChannelStore, expired(all, AppleProfile, "macos"), "apple_api_key", "apple_profile/macos ", cloudapi.SigningSigned, ""},
		{"no key without the installer certificate", "macos_x64", ChannelStore, without(without(all, AppleProfile, "macos"), AppleCertificate, Installer), "", "apple_api_key", cloudapi.SigningMissing, "a Mac Installer Distribution certificate"},
		{"no key without a certificate", "ios", ChannelStore, bare, "", "apple_api_key", cloudapi.SigningMissing, "an Apple Distribution certificate"},
		{"no key without notarization", "macos_arm64", "", without(all, AppleCertificate, DeveloperID), "", "apple_api_key", cloudapi.SigningMissing, "a Developer ID Application certificate"},
		{"no key for an expired Developer ID", "macos_arm64", "", expired(all, AppleCertificate, DeveloperID), "", "apple_", cloudapi.SigningExpired, "a Developer ID Application certificate that has not expired"},
		{"nothing for iOS", "ios", ChannelStore, nil, "", "apple", cloudapi.SigningMissing, "an Apple Distribution certificate and a provisioning profile or an App Store Connect key"},
		{"nothing for Android", "android_arm64", ChannelStore, without(all, AndroidKeystore, OnlyName), "env/NSGO_OLD", "android", cloudapi.SigningMissing, "an Android keystore"},
		{"Android takes an expired keystore", "android_arm64", ChannelStore, expired(all, AndroidKeystore, OnlyName), "android_keystore", "", cloudapi.SigningSigned, ""},
		{"nothing for Windows", "windows_x64", "", nil, "", "windows", cloudapi.SigningMissing, "a Windows certificate"},
		{"an expired Windows certificate", "windows_x64", "", expired(all, WindowsCertificate, OnlyName), "", "windows", cloudapi.SigningExpired, "a Windows certificate that has not expired"},
		{"the Microsoft Store signs", "windows_x64", ChannelStore, nil, "", "windows", cloudapi.SigningNotNeeded, ""},
		{"Azure", "windows_x64", "", azure, "env/NSGO_AZURE_CLIENT_SECRET", "", cloudapi.SigningSigned, ""},
		{"Azure is not for the store", "windows_x64", ChannelStore, azure, "", "AZURE", cloudapi.SigningNotNeeded, ""},
		{"Azure is not for others", "linux_x64", "", azure, "", "AZURE", cloudapi.SigningNotNeeded, ""},
		{"Azure needs every variable", "windows_x64", "", azure[1:], "", "", cloudapi.SigningMissing, "a Windows certificate"},
	} {
		choice := Choose(tc.saved, tc.target, tc.channel, now)
		got := delivered(tc.saved, choice)
		if !strings.Contains(got, tc.has) || tc.hasNot != "" && strings.Contains(got+" ", tc.hasNot) || choice.State != tc.state || choice.Missing != tc.missing {
			t.Errorf("%s: %s, missing %q, gets %s", tc.name, choice.State, choice.Missing, got)
		}
		// A page offers to add each part of what is missing.
		needs := []string{}
		for _, need := range choice.Needs {
			needs = append(needs, need.Text)
			if need.Kind == "" || need.Expired != (choice.State == cloudapi.SigningExpired) {
				t.Errorf("%s: need = %+v", tc.name, need)
			}
		}
		if parts := strings.Join(needs, " and "); parts != choice.Missing {
			t.Errorf("%s: needs %q of %q", tc.name, parts, choice.Missing)
		}
		if choice.Azure != (tc.name == "Azure") {
			t.Errorf("%s: Azure = %v", tc.name, choice.Azure)
		}
	}
}

func TestScope(t *testing.T) {
	for _, tc := range []struct {
		scope Scope
		want  bool
	}{
		{Scope{}, false},
		{Scope{Systems: []string{"beos"}}, false},
		{Scope{Systems: []string{"linux", "beos"}}, false},
		{Scope{Systems: []string{"linux"}, Packages: "all"}, false},
		{Scope{Systems: []string{"linux", "web"}}, true},
		{Suggested["NSGO_UPDATES_KEY"], true},
	} {
		if got := tc.scope.Valid(); got != tc.want {
			t.Errorf("%+v valid = %v", tc.scope, got)
		}
	}
	if got := Suggested["NSGO_UPDATES_KEY"].String() + "; " + (Scope{}).String(); got != "Linux, Windows, macOS, Android, direct downloads only; every target" {
		t.Errorf("text = %q", got)
	}
	for name, want := range map[string]bool{"NSGO_PLAY_SERVICE_ACCOUNT": true, "NSGO_APP_STORE_KEY": true, "NSGO_MICROSOFT_CLIENT_SECRET": true, "NSGO_UPDATES_KEY": false, "NSGO_API_URL": false} {
		if got := ForDelivery(name); got != want {
			t.Errorf("ForDelivery(%s) = %v", name, got)
		}
	}
}
