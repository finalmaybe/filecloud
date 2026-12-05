package webconsole_test

import (
	"mime"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/mingming-cn/filecloud/internal/auth"
	"github.com/mingming-cn/filecloud/internal/webconsole"
)

func TestOriginConfiguration(t *testing.T) {
	for _, tc := range []struct {
		origin string
		listen string
		valid  bool
	}{
		{"https://console.example", "127.0.0.1:8080", true},
		{"https://console.example:8443", "localhost:8080", true},
		{"http://127.0.0.1:8080", "127.0.0.1:8080", true},
		{"http://[::1]:8080", "[::1]:8080", true},
		{"http://localhost:8080", "localhost:8080", true},
		{"http://console.example", "127.0.0.1:8080", false},
		{"http://localhost", ":8080", false},
		{"https://console.example", "0.0.0.0:8080", false},
		{"//console.example", "localhost:8080", false},
		{"https://", "localhost:8080", false},
		{"ftp://console.example", "localhost:8080", false},
		{"https://user@console.example", "localhost:8080", false},
		{"https://console.example/", "localhost:8080", false},
		{"https://console.example/console", "localhost:8080", false},
		{"https://console.example?", "localhost:8080", false},
		{"https://console.example/#part", "localhost:8080", false},
		{"https://console.example:65536", "localhost:8080", false},
	} {
		_, err := auth.NewBrowserOrigin(tc.origin, tc.listen)
		if (err == nil) != tc.valid {
			t.Errorf("NewHandler(%q, %q) error = %v, want valid=%v", tc.origin, tc.listen, err, tc.valid)
		}
	}
}

func TestWebHostBinding(t *testing.T) {
	for _, tc := range []struct {
		origin string
		host   string
		status int
	}{
		{"https://console.example:443", "CONSOLE.EXAMPLE", 200},
		{"https://console.example", "console.example:443", 200},
		{"http://[::1]:80", "[::1]", 200},
		{"https://console.example:8443", "console.example:8443", 200},
		{"https://console.example:8443", "console.example", 421},
		{"https://console.example", "other.example", 421},
	} {
		h, err := webconsole.NewHandler(browserOrigin(t, tc.origin), webconsole.Config{})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodGet, "/login", nil)
		r.Host = tc.host
		r.Header.Set("X-Forwarded-Host", "console.example")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("origin %q, host %q: status = %d, want %d", tc.origin, tc.host, w.Code, tc.status)
		}
	}
}

func browserOrigin(t *testing.T, raw string) *auth.BrowserOrigin {
	t.Helper()
	o, err := auth.NewBrowserOrigin(raw, "127.0.0.1:8080")
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestEmbeddedRoutes(t *testing.T) {
	h, err := webconsole.NewHandler(browserOrigin(t, origin), webconsole.Config{})
	if err != nil {
		t.Fatal(err)
	}
	javascript := []string{"text/javascript", "application/javascript"}
	for _, tc := range []struct {
		method, path string
		status       int
		location     string
		media        []string
		text         string
	}{
		{"GET", "/", 303, "/login", nil, ""},
		{"HEAD", "/", 303, "/login", nil, ""},
		{"GET", "/login", 200, "", []string{"text/html"}, `autocomplete="current-password"`},
		{"GET", "/libraries", 303, "/login", nil, ""},
		{"GET", "/libraries/example/history", 404, "", []string{"text/html"}, "页面不存在"},
		{"GET", "/libraries/example/snapshot/commit", 404, "", []string{"text/html"}, "页面不存在"},
		{"GET", "/libraries/example/info", 404, "", []string{"text/html"}, "页面不存在"},
		{"GET", "/libraries/example/file-history", 303, "/login", nil, ""},
		{"GET", "/overview", 303, "/login", nil, ""},
		{"GET", "/accounts", 303, "/login", nil, ""},
		{"GET", "/not-a-page", 404, "", []string{"text/html"}, "页面不存在"},
		{"GET", "/web", 404, "", []string{"text/html"}, "页面不存在"},
		{"GET", "/assets/", 404, "", []string{"text/html"}, "页面不存在"},
		{"GET", "/shell.html", 404, "", []string{"text/html"}, "页面不存在"},
		{"GET", "/assets/console.css", 200, "", []string{"text/css"}, ".skip"},
		{"GET", "/assets/atlas.svg", 200, "", []string{"image/svg+xml"}, "<svg"},
		{"GET", "/assets/libraries.js", 200, "", javascript, "loadLibraries"},
		{"GET", "/assets/file-icon.js", 200, "", javascript, "export function fileIcon"},
		{"GET", "/assets/trash-selection.js", 200, "", javascript, "export function bindTrashSelection"},
		{"GET", "/assets/local-time.js", 200, "", javascript, "setLocalTime"},
		{"POST", "/login", 403, "", nil, ""},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, "https://console.example"+tc.path, nil)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if len(tc.media) > 0 {
				contentType := w.Header().Get("Content-Type")
				media, _, err := mime.ParseMediaType(contentType)
				if err != nil || !slices.Contains(tc.media, media) {
					t.Errorf("Content-Type = %q, want one of %v", contentType, tc.media)
				}
			}
			if w.Code != tc.status || w.Header().Get("Location") != tc.location || !strings.Contains(w.Body.String(), tc.text) {
				t.Fatalf("status=%d, location=%q, expected marker present=%t", w.Code, w.Header().Get("Location"), strings.Contains(w.Body.String(), tc.text))
			}
			if tc.method == "HEAD" && w.Body.Len() != 0 {
				t.Error("HEAD returned a body")
			}
			csp := w.Header().Get("Content-Security-Policy")
			if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "style-src 'self'") || strings.Contains(csp, "unsafe-inline") || w.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Error("missing Web content policy")
			}
		})
	}
}
