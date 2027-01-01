package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
)

func TestAppLinkFiles(t *testing.T) {
	get := func(apps config.AppLinks, path string) *httptest.ResponseRecorder {
		mux, w := http.NewServeMux(), httptest.NewRecorder()
		routeAppLinks(mux, apps)
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	const apple, android = "/.well-known/apple-app-site-association", "/.well-known/assetlinks.json"
	both := config.AppLinks{AppleApp: "A1B2C3D4E5.com.example.app", AndroidApp: "com.example.app", AndroidCertificates: []string{"AB:CD"}}
	for path, want := range map[string]string{
		apple:   `{"applinks":{"details":[{"appIDs":["A1B2C3D4E5.com.example.app"],"components":[{"/":"/builds/new","exclude":true},{"/":"/builds/*/*","exclude":true},{"/":"/builds/?*"},{"/":"/pair"}]}]}}`,
		android: `[{"relation":["delegate_permission/common.handle_all_urls"],"target":{"namespace":"android_app","package_name":"com.example.app","sha256_cert_fingerprints":["AB:CD"]}}]`,
	} {
		w := get(both, path)
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" || w.Body.String() != want {
			t.Errorf("%s = %d %s %s", path, w.Code, w.Header().Get("Content-Type"), w.Body)
		}
		if w := get(config.AppLinks{}, path); w.Code != http.StatusNotFound {
			t.Errorf("%s without an app = %d", path, w.Code)
		}
	}

	// The real server answers them without a sign-in.
	h := buildHarnessWith(t, "", "", func(b *config.Builds) { b.Links = both })
	h.logout(t)
	if resp, _ := h.get(t, apple); resp.StatusCode != http.StatusOK {
		t.Errorf("signed out = %d", resp.StatusCode)
	}
}
