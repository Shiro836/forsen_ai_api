package api

import (
	"bytes"
	"compress/gzip"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/andybalholm/brotli"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStaticHandlerCachingAndCompression(t *testing.T) {
	t.Parallel()

	versioned := assetURL("/static/tailwind.css")
	require.Contains(t, versioned, "/static/tailwind.css?v=")
	assert.Equal(t, "/static/does-not-exist.js", assetURL("/static/does-not-exist.js"))

	h := staticHandler()

	// Brotli + versioned immutable
	req := httptest.NewRequest(http.MethodGet, versioned, nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate, br")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "br", rec.Header().Get("Content-Encoding"))
	assert.Equal(t, "public, max-age=31536000, immutable", rec.Header().Get("Cache-Control"))
	assert.Equal(t, "Accept-Encoding", rec.Header().Get("Vary"))
	brETag := rec.Header().Get("ETag")
	require.True(t, strings.HasSuffix(brETag, `-br"`))

	raw, err := io.ReadAll(brotli.NewReader(bytes.NewReader(rec.Body.Bytes())))
	require.NoError(t, err)
	assert.Contains(t, string(raw), "obs-icon")

	// 304 on matching ETag
	req304 := httptest.NewRequest(http.MethodGet, versioned, nil)
	req304.Header.Set("Accept-Encoding", "br")
	req304.Header.Set("If-None-Match", brETag)
	rec304 := httptest.NewRecorder()
	h.ServeHTTP(rec304, req304)
	assert.Equal(t, http.StatusNotModified, rec304.Code)
	assert.Empty(t, rec304.Body.Bytes())

	// Gzip fallback + unversioned shorter max-age
	reqGz := httptest.NewRequest(http.MethodGet, "/static/tailwind.css", nil)
	reqGz.Header.Set("Accept-Encoding", "gzip")
	recGz := httptest.NewRecorder()
	h.ServeHTTP(recGz, reqGz)
	require.Equal(t, http.StatusOK, recGz.Code)
	assert.Equal(t, "gzip", recGz.Header().Get("Content-Encoding"))
	assert.Equal(t, "public, max-age=3600", recGz.Header().Get("Cache-Control"))

	zr, err := gzip.NewReader(bytes.NewReader(recGz.Body.Bytes()))
	require.NoError(t, err)
	rawGz, err := io.ReadAll(zr)
	require.NoError(t, err)
	assert.Equal(t, raw, rawGz)
}

func TestNavPublicHTMXFragment(t *testing.T) {
	t.Parallel()

	api := &API{}
	handler := api.navPublic(func(r *http.Request) template.HTML {
		return `<p id="inner">hello</p>`
	})

	// Full load returns complete document
	recFull := httptest.NewRecorder()
	handler.ServeHTTP(recFull, httptest.NewRequest(http.MethodGet, "/voices", nil))
	require.Equal(t, http.StatusOK, recFull.Code)
	assert.Contains(t, recFull.Body.String(), "<!DOCTYPE html>")
	assert.Contains(t, recFull.Body.String(), `<p id="inner">hello</p>`)
	assert.Contains(t, recFull.Header().Values("Vary"), "HX-Request")

	// HTMX tab switch returns only #tab-content
	reqHX := httptest.NewRequest(http.MethodGet, "/voices", nil)
	reqHX.Header.Set("HX-Request", "true")
	reqHX.Header.Set("HX-Target", "tab-content")
	recHX := httptest.NewRecorder()
	handler.ServeHTTP(recHX, reqHX)
	require.Equal(t, http.StatusOK, recHX.Code)
	assert.NotContains(t, recHX.Body.String(), "<!DOCTYPE html>")
	assert.Contains(t, recHX.Body.String(), `id="tab-content"`)
	assert.Contains(t, recHX.Body.String(), `<p id="inner">hello</p>`)

	// History restore returns full page
	reqHist := httptest.NewRequest(http.MethodGet, "/voices", nil)
	reqHist.Header.Set("HX-Request", "true")
	reqHist.Header.Set("HX-Target", "tab-content")
	reqHist.Header.Set("HX-History-Restore-Request", "true")
	recHist := httptest.NewRecorder()
	handler.ServeHTTP(recHist, reqHist)
	require.Equal(t, http.StatusOK, recHist.Code)
	assert.Contains(t, recHist.Body.String(), "<!DOCTYPE html>")
}
