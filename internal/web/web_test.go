package web_test

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/aws/aws-lambda-go/events"

	"github.com/pfsantosdasilva/cx-account-monitor/internal/httpapi"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/lambdahttp"
	"github.com/pfsantosdasilva/cx-account-monitor/internal/web"
)

func handler() http.Handler {
	return httpapi.SecurityHeaders(httpapi.New(httpapi.Options{Web: web.Handler()}))
}

func do(method, path, ifNoneMatch string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, path, nil)
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	rec := httptest.NewRecorder()
	handler().ServeHTTP(rec, req)
	return rec
}

func TestFiles(t *testing.T) {
	types := map[string]string{
		"/":                   "text/html; charset=utf-8",
		"/assets/app.js":      "text/javascript; charset=utf-8",
		"/assets/style.css":   "text/css; charset=utf-8",
		"/assets/favicon.svg": "image/svg+xml",
	}
	if len(types) != len(web.Paths) {
		t.Fatalf("%d paths, %d tested", len(web.Paths), len(types))
	}
	for path, contentType := range types {
		t.Run(path, func(t *testing.T) {
			rec := do(http.MethodGet, path, "")
			if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
				t.Fatalf("GET: %d with %d bytes", rec.Code, rec.Body.Len())
			}
			h := rec.Header()
			if got := h.Get("Content-Type"); got != contentType {
				t.Errorf("Content-Type = %q, want %q", got, contentType)
			}
			if got := h.Get("Cache-Control"); got != "no-cache" {
				t.Errorf("Cache-Control = %q", got)
			}
			for _, name := range []string{"X-Content-Type-Options", "Referrer-Policy", "X-Frame-Options",
				"Strict-Transport-Security", "Content-Security-Policy"} {
				if h.Get(name) == "" {
					t.Errorf("%s is missing", name)
				}
			}
			etag := h.Get("ETag")
			if etag == "" {
				t.Fatal("no ETag")
			}
			for _, match := range []string{etag, "W/" + etag} {
				if cached := do(http.MethodGet, path, match); cached.Code != http.StatusNotModified || cached.Body.Len() != 0 {
					t.Errorf("If-None-Match %s: %d with %d bytes", match, cached.Code, cached.Body.Len())
				}
			}
			if other := do(http.MethodGet, path, `"other"`); other.Code != http.StatusOK {
				t.Errorf("If-None-Match of another version: %d", other.Code)
			}
			if head := do(http.MethodHead, path, ""); head.Code != http.StatusOK || head.Body.Len() != 0 {
				t.Errorf("HEAD: %d with %d bytes", head.Code, head.Body.Len())
			}
		})
	}
}

func TestPagePolicy(t *testing.T) {
	csp := do(http.MethodGet, "/", "").Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "script-src 'self';", "style-src 'self';",
		"connect-src 'self'", "base-uri 'none'", "form-action 'none'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q lacks %q", csp, want)
		}
	}
	if strings.Contains(csp, "unsafe") || strings.Contains(csp, "data:") {
		t.Errorf("CSP is too loose: %q", csp)
	}
}

func TestOtherPathsAndMethods(t *testing.T) {
	for _, path := range []string{"/index.html", "/assets", "/assets/", "/assets/other.js", "/static/app.js", "/favicon.ico"} {
		rec := do(http.MethodGet, path, "")
		if rec.Code != http.StatusNotFound || rec.Header().Get("Content-Type") != "application/json" {
			t.Errorf("GET %s: %d %s", path, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
	for _, path := range web.Paths {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodOptions} {
			rec := do(method, path, "")
			if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
				t.Errorf("%s %s: %d, Allow %q", method, path, rec.Code, rec.Header().Get("Allow"))
			}
		}
	}
}

func TestLambdaReturnsText(t *testing.T) {
	serve := lambdahttp.Handler(handler())
	for _, path := range web.Paths {
		ev := events.APIGatewayV2HTTPRequest{RawPath: path}
		ev.RequestContext.HTTP.Method = http.MethodGet
		resp, err := serve(context.Background(), ev)
		if err != nil {
			t.Fatal(err)
		}
		if want := do(http.MethodGet, path, "").Body.String(); resp.StatusCode != http.StatusOK ||
			resp.IsBase64Encoded || resp.Body != want {
			t.Errorf("%s: %d, base64 %v, %d bytes, want %d", path, resp.StatusCode, resp.IsBase64Encoded,
				len(resp.Body), len(want))
		}
	}
}

// The policy would block inline code, and data from the API must never become HTML.
func TestSourcesAreSafe(t *testing.T) {
	read := func(name string) string {
		b, err := fs.ReadFile(os.DirFS("static"), name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	html := read("index.html")
	for _, pattern := range []string{`(?i)<style`, `(?i)\sstyle\s*=`, `(?i)\son[a-z]+\s*=`, `(?i)javascript:`} {
		if found := regexp.MustCompile(pattern).FindString(html); found != "" {
			t.Errorf("index.html has inline code: %q", found)
		}
	}
	for _, script := range regexp.MustCompile(`(?is)<script([^>]*)>(.*?)</script>`).FindAllStringSubmatch(html, -1) {
		if !strings.Contains(script[1], "src=") || strings.TrimSpace(script[2]) != "" {
			t.Errorf("index.html has an inline script: %q", script[0])
		}
	}
	js := read("app.js")
	for _, banned := range []string{"innerHTML", "insertAdjacentHTML", "outerHTML", "eval", "document.write",
		"new Function", ".href", ".src"} {
		if regexp.MustCompile(regexp.QuoteMeta(banned) + `\b`).MatchString(js) {
			t.Errorf("app.js contains %q", banned)
		}
	}
}
