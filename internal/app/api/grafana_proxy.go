package api

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
)

const grafanaPublicDashboardsPrefix = "/grafana/public-dashboards/"

func isPublicDashboardPath(p string) bool {
	return strings.HasPrefix(p, grafanaPublicDashboardsPrefix)
}

func shouldInjectGrafanaTheme(theme string) bool {
	return theme == "" || theme == "dark" || theme == "light" || theme == "sapphiredusk"
}

func newGrafanaProxy(target *url.URL) *httputil.ReverseProxy {
	proxy := httputil.NewSingleHostReverseProxy(target)
	baseDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		baseDirector(req)
		if !isPublicDashboardPath(req.URL.Path) {
			return
		}
		q := req.URL.Query()
		theme := q.Get("theme")
		if theme == "" {
			if c, err := req.Cookie("theme"); err == nil && c.Value == "light" {
				theme = "light"
			} else {
				// Sapphire dusk supplies cool slate canvas gridlines and tooltips under the BAJ dark CSS layer.
				theme = "sapphiredusk"
			}
			q.Set("theme", theme)
			req.URL.RawQuery = q.Encode()
		} else if theme == "dark" {
			theme = "sapphiredusk"
			q.Set("theme", theme)
			req.URL.RawQuery = q.Encode()
		}
		if shouldInjectGrafanaTheme(theme) {
			// Prevent Go's transport from asking upstream for gzip so ModifyResponse can inject CSS cleanly;
			// responseMiddleware compresses the rewritten HTML on the way out.
			req.Header.Set("Accept-Encoding", "identity")
		}
	}

	proxy.ModifyResponse = func(resp *http.Response) error {
		if resp.Request == nil || !isPublicDashboardPath(resp.Request.URL.Path) {
			return nil
		}
		if !shouldInjectGrafanaTheme(resp.Request.URL.Query().Get("theme")) {
			return nil
		}
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Encoding") != "" {
			return nil
		}
		if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
			return nil
		}

		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		_ = resp.Body.Close()

		linkTag := `<link rel="stylesheet" href="` + assetURL("/static/grafana-theme.css") + `" />`
		rewritten := injectBeforeHeadClose(body, []byte(linkTag))
		resp.Body = io.NopCloser(bytes.NewReader(rewritten))
		resp.ContentLength = int64(len(rewritten))
		resp.Header.Set("Content-Length", strconv.Itoa(len(rewritten)))
		return nil
	}

	return proxy
}

func injectBeforeHeadClose(html, snippet []byte) []byte {
	idx := bytes.Index(bytes.ToLower(html), []byte("</head>"))
	if idx < 0 {
		return html
	}
	out := make([]byte, 0, len(html)+len(snippet))
	out = append(out, html[:idx]...)
	out = append(out, snippet...)
	out = append(out, html[idx:]...)
	return out
}
