package cloudapi

import (
	"slices"
	"strings"
)

// installable are the ends of the names of packages that people install or upload to a store. Other files accompany them.
var installable = []string{
	".dmg", ".pkg", ".exe", ".msi", ".msix", ".msixbundle", ".appx", ".apk", ".aab", ".ipa", ".deb", ".rpm", ".appimage", ".flatpak", ".snap", ".zip", ".tar.gz", ".tgz", ".tar.xz",
}

func isInstallable(name string) bool {
	name = strings.ToLower(name)
	return slices.ContainsFunc(installable, func(end string) bool { return strings.HasSuffix(name, end) })
}

// SortPackages tells the packages from the files that come with them, such as checksums. When no name is known, all are packages.
func SortPackages(all []Package) (packages, files []Package) {
	for _, p := range all {
		if isInstallable(p.Name) {
			packages = append(packages, p)
		} else {
			files = append(files, p)
		}
	}
	if len(packages) == 0 {
		return files, nil
	}
	return packages, files
}
