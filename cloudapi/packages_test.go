package cloudapi_test

import (
	"slices"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func TestSortPackages(t *testing.T) {
	names := func(all []cloudapi.Package) (names []string) {
		for _, p := range all {
			names = append(names, p.Name)
		}
		return names
	}
	of := func(names ...string) (all []cloudapi.Package) {
		for _, name := range names {
			all = append(all, cloudapi.Package{Name: name})
		}
		return all
	}
	packages, files := cloudapi.SortPackages(of("checksums.txt", "notes.DMG", "notes.dmg.sig", "notes.tar.gz"))
	if !slices.Equal(names(packages), []string{"notes.DMG", "notes.tar.gz"}) || !slices.Equal(names(files), []string{"checksums.txt", "notes.dmg.sig"}) {
		t.Errorf("packages %v, files %v", names(packages), names(files))
	}
	if packages, files = cloudapi.SortPackages(of("notes.bin")); len(packages) != 1 || len(files) != 0 {
		t.Errorf("an unknown name alone is no package: %v, %v", packages, files)
	}
}
