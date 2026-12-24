package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"url-block/internal/rules"
	"url-block/internal/version"
)

// TestAdminStaticAssets verifies that every asset referenced by admin.html is
// embedded, served with the right content type, and has its build-version
// placeholder replaced. admin.html was split into admin.css + js/*.js; this
// test guards against a file being renamed or dropped without updating the
// references.
func TestAdminStaticAssets(t *testing.T) {
	store, err := rules.NewStore("")
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	srv := httptest.NewServer(New(store, "").Handler())
	defer srv.Close()

	get := func(path string) (int, string, string) {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get("Content-Type"), string(b)
	}

	code, ct, html := get("/")
	if code != 200 {
		t.Fatalf("GET /: status %d", code)
	}
	if !strings.HasPrefix(ct, "text/html") {
		t.Errorf("GET /: content-type = %q", ct)
	}
	if strings.Contains(html, "__BUILD_VERSION__") {
		t.Errorf("GET /: build version placeholder was not replaced")
	}
	if !strings.Contains(html, `?v=`+version.Version+`"`) {
		t.Errorf("GET /: asset URLs are not stamped with version %q", version.Version)
	}

	// Every asset referenced by admin.html must exist and be served.
	refs := 0
	for _, line := range strings.Split(html, "\n") {
		const cssRef = `href="admin.css`
		const jsRef = `src="js/`
		path := ""
		switch {
		case strings.Contains(line, cssRef):
			path = "/admin.css"
		case strings.Contains(line, jsRef):
			i := strings.Index(line, jsRef) + len(jsRef)
			j := strings.Index(line[i:], `"`)
			if j < 0 {
				continue
			}
			path = "/js/" + line[i:i+j]
		default:
			continue
		}
		refs++
		code, ct, body := get(path)
		if code != 200 {
			t.Errorf("GET %s: status %d (referenced by admin.html but not served)", path, code)
			continue
		}
		wantCT := "application/javascript"
		if strings.HasSuffix(path, ".css") {
			wantCT = "text/css"
		}
		if !strings.HasPrefix(ct, wantCT) {
			t.Errorf("GET %s: content-type = %q, want %s", path, ct, wantCT)
		}
		if strings.Contains(body, "__BUILD_VERSION__") {
			t.Errorf("GET %s: build version placeholder was not replaced", path)
		}
	}
	if refs < 10 {
		t.Errorf("admin.html references %d assets, expected the split css + js files", refs)
	}

	// Unknown paths must 404 rather than fall through to the admin page.
	for _, bad := range []string{"/nope", "/js/x.txt", "/admin.css.bak", "/js/", "/js/sub/x.js"} {
		code, _, _ := get(bad)
		if code != 404 {
			t.Errorf("GET %s: status %d, want 404", bad, code)
		}
	}
	// Path traversal: http.ServeMux cleans the path before dispatching, so
	// "/js/../admin.css" reaches the handler as "/admin.css". That still only
	// serves an allowed public asset — but make sure nothing outside the three
	// whitelisted kinds can be reached this way.
	for _, p := range []string{"/js/../admin.css", "/js/../../etc/passwd", "/js/%2e%2e/admin.html"} {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+p, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		isAllowed := resp.StatusCode == 200 && (strings.HasPrefix(resp.Header.Get("Content-Type"), "text/css") ||
			strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html"))
		if resp.StatusCode == 200 && !isAllowed {
			t.Errorf("GET %s: status 200 with content-type %q, want 404 or an allowed asset", p, resp.Header.Get("Content-Type"))
		}
		if resp.StatusCode == 200 && strings.Contains(string(body), "go:embed") {
			t.Errorf("GET %s: leaked a non-asset file", p)
		}
	}
}
