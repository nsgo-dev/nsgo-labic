package githubstub

import (
	"io"
	"maps"
	"slices"
	"strings"

	"golang.org/x/mod/sumdb/dirhash"
)

// GoSum returns the lines of go.sum for a version of a module that holds these files.
func GoSum(module, version string, files map[string]string) (string, error) {
	hash := func(names []string, prefix string) (string, error) {
		return dirhash.Hash1(names, func(name string) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader(files[strings.TrimPrefix(name, prefix)])), nil
		})
	}
	prefix := module + "@" + version + "/"
	names := []string{}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		names = append(names, prefix+name)
	}
	content, err := hash(names, prefix)
	if err != nil {
		return "", err
	}
	mod, err := hash([]string{"go.mod"}, "")
	return module + " " + version + " " + content + "\n" + module + " " + version + "/go.mod " + mod + "\n", err
}
