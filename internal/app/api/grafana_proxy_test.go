package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestGrafanaProxyPublicDashboardTheming(t *testing.T) {
	var seenTheme, seenAcceptEncoding, seenPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenTheme = r.URL.Query().Get("theme")
		seenAcceptEncoding = r.Header.Get("Accept-Encoding")
		if strings.HasPrefix(r.URL.Path, "/grafana/api/") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		_, _ = w.Write([]byte(`<!DOCTYPE html><html><head><title>Grafana</title></head><body>ok</body></html>`))
	}))
	defer upstream.Close()

	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := newGrafanaProxy(u)

	t.Run("public dashboard defaults to sapphiredusk and injects stylesheet", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/grafana/public-dashboards/abc123", nil)
		req.Header.Set("Accept-Encoding", "gzip, br")
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if seenTheme != "sapphiredusk" {
			t.Errorf("upstream theme = %q, want sapphiredusk", seenTheme)
		}
		if seenAcceptEncoding != "identity" {
			t.Errorf("upstream Accept-Encoding = %q, want identity", seenAcceptEncoding)
		}
		body, _ := io.ReadAll(rec.Result().Body)
		wantLink := `<link rel="stylesheet" href="` + assetURL("/static/grafana-theme.css") + `" /></head>`
		if !strings.Contains(string(body), wantLink) {
			t.Errorf("body missing injected stylesheet %q:\n%s", wantLink, string(body))
		}
	})

	t.Run("light cookie selects light theme", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/grafana/public-dashboards/abc123", nil)
		req.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)

		if seenTheme != "light" {
			t.Errorf("upstream theme = %q, want light", seenTheme)
		}
	})

	t.Run("explicit non-site theme query param is preserved without overriding CSS", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/grafana/public-dashboards/abc123?theme=gloom", nil)
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)

		if seenTheme != "gloom" {
			t.Errorf("upstream theme = %q, want gloom", seenTheme)
		}
		if strings.Contains(rec.Body.String(), "grafana-theme.css") {
			t.Errorf("unexpected stylesheet injection when explicit third-party theme requested")
		}
	})

	t.Run("non-public routes pass through untouched", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/grafana/api/health", nil)
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)

		if seenPath != "/grafana/api/health" {
			t.Errorf("seenPath = %q, want /grafana/api/health", seenPath)
		}
		if seenTheme != "" {
			t.Errorf("upstream theme = %q, want empty", seenTheme)
		}
		if strings.Contains(rec.Body.String(), "grafana-theme.css") {
			t.Errorf("unexpected stylesheet injection on API route")
		}
	})
}
