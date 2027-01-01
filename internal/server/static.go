package server

import (
	"crypto/sha256"
	"encoding/hex"
	"html/template"
	"io/fs"
	"net/http"
)

// staticVersions are the versions of the files of static by name. A version is made of the content.
var staticVersions = func() map[string]string {
	files, err := fs.ReadDir(assets, "static")
	if err != nil {
		panic(err)
	}
	versions := map[string]string{}
	for _, file := range files {
		content, err := assets.ReadFile("static/" + file.Name())
		if err != nil {
			panic(err)
		}
		sum := sha256.Sum256(content)
		versions[file.Name()] = hex.EncodeToString(sum[:6])
	}
	return versions
}()

// staticURL is the address of a file of static. It changes with the content, so browsers and proxies never pair a new page with an old script.
func staticURL(name string) template.URL {
	return template.URL("/static/" + name + "?v=" + staticVersions[name])
}

// serveStatic lets everyone keep a file that was asked for by its version. An answer to any other version, such as a page's from before an upgrade, is not kept under that address.
func serveStatic(files fs.FS) http.Handler {
	next := http.StripPrefix("/static/", http.FileServerFS(files))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if version := r.URL.Query().Get("v"); version != "" {
			keep := "no-store"
			if r.URL.Path+"?v="+version == string(staticURL(r.URL.Path[len("/static/"):])) {
				keep = "public, max-age=31536000, immutable"
			}
			w.Header().Set("Cache-Control", keep)
		}
		next.ServeHTTP(w, r)
	})
}
