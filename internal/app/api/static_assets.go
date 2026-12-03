package api

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"

	"github.com/andybalholm/brotli"
)

type staticAsset struct {
	hash        string
	contentType string
	raw         []byte
	rawETag     string
	gz          []byte
	gzETag      string
	br          []byte
	brETag      string
}

var staticAssets = sync.OnceValue(func() map[string]*staticAsset {
	assets := make(map[string]*staticAsset)
	_ = fs.WalkDir(staticFS, "static", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		data, err := staticFS.ReadFile(name)
		if err != nil {
			return nil
		}

		sum := sha256.Sum256(data)
		etagBase := hex.EncodeToString(sum[:16])
		ct := mime.TypeByExtension(path.Ext(name))
		if ct == "" {
			ct = http.DetectContentType(data)
		}

		a := &staticAsset{
			hash:        etagBase[:12],
			contentType: ct,
			raw:         data,
			rawETag:     `"` + etagBase + `"`,
		}

		if len(data) >= gzipMinSize && compressibleMediaType(ct) {
			if gz := bestGzip(data); len(gz) > 0 && len(gz) < len(data) {
				a.gz = gz
				a.gzETag = `"` + etagBase + `-gz"`
			}
			if br := bestBrotli(data); len(br) > 0 && len(br) < len(data) {
				a.br = br
				a.brETag = `"` + etagBase + `-br"`
			}
		}

		assets["/"+name] = a
		return nil
	})
	return assets
})

func compressibleMediaType(ct string) bool {
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	switch {
	case strings.HasPrefix(mt, "text/"),
		mt == "application/javascript", mt == "application/json",
		mt == "application/xml", mt == "image/svg+xml":
		return true
	}
	return strings.HasSuffix(mt, "+json") || strings.HasSuffix(mt, "+xml")
}

func bestGzip(b []byte) []byte {
	var out bytes.Buffer
	zw, err := gzip.NewWriterLevel(&out, gzip.BestCompression)
	if err != nil {
		return nil
	}
	if _, err := zw.Write(b); err != nil {
		return nil
	}
	if err := zw.Close(); err != nil {
		return nil
	}
	return out.Bytes()
}

func bestBrotli(b []byte) []byte {
	var out bytes.Buffer
	bw := brotli.NewWriterLevel(&out, brotli.BestCompression)
	if _, err := bw.Write(b); err != nil {
		return nil
	}
	if err := bw.Close(); err != nil {
		return nil
	}
	return out.Bytes()
}

// assetURL appends a content hash query parameter for embedded /static/* files
// so browsers can cache them immutably and pick up updates on the next load.
func assetURL(p string) string {
	if a, ok := staticAssets()[p]; ok {
		return p + "?v=" + a.hash
	}
	return p
}

func acceptsEncoding(r *http.Request, enc string) bool {
	for part := range strings.SplitSeq(r.Header.Get("Accept-Encoding"), ",") {
		name, _, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(strings.TrimSpace(name), enc) {
			return true
		}
	}
	return false
}

func staticHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}

		a, ok := staticAssets()[path.Clean(r.URL.Path)]
		if !ok {
			http.NotFound(w, r)
			return
		}

		h := w.Header()
		h.Set("Content-Type", a.contentType)
		if r.URL.Query().Get("v") != "" {
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			h.Set("Cache-Control", "public, max-age=3600")
		}

		body := a.raw
		etag := a.rawETag
		encoding := ""
		if len(a.br) > 0 && acceptsEncoding(r, "br") {
			body = a.br
			etag = a.brETag
			encoding = "br"
		} else if len(a.gz) > 0 && acceptsEncoding(r, "gzip") {
			body = a.gz
			etag = a.gzETag
			encoding = "gzip"
		}

		if len(a.br) > 0 || len(a.gz) > 0 {
			h.Add("Vary", "Accept-Encoding")
		}
		if encoding != "" {
			h.Set("Content-Encoding", encoding)
		}
		h.Set("ETag", etag)

		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}

		h.Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(body)
		}
	})
}
