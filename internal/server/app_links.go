package server

import (
	"encoding/json"
	"net/http"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
)

// routeAppLinks serves the files in which iOS and Android look up the apps that may open pages of the server: those of builds and of a pairing code. Android has the paths in the app itself.
func routeAppLinks(mux *http.ServeMux, apps config.AppLinks) {
	type object = map[string]any
	serve := func(path string, value any) {
		text, err := json.Marshal(value)
		if err != nil {
			panic(err)
		}
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "public, max-age=3600")
			_, _ = w.Write(text)
		})
	}
	if apps.AppleApp != "" {
		serve("/.well-known/apple-app-site-association", object{"applinks": object{"details": []object{{
			"appIDs": []string{apps.AppleApp},
			"components": []object{
				{"/": "/builds/new", "exclude": true},
				{"/": "/builds/*/*", "exclude": true},
				{"/": "/builds/?*"},
				{"/": cloudapi.PairPath},
			},
		}}}})
	}
	if apps.AndroidApp != "" {
		serve("/.well-known/assetlinks.json", []object{{
			"relation": []string{"delegate_permission/common.handle_all_urls"},
			"target":   object{"namespace": "android_app", "package_name": apps.AndroidApp, "sha256_cert_fingerprints": apps.AndroidCertificates},
		}})
	}
}
