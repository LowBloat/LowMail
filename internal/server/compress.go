package server

import (
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/andybalholm/brotli"
)

const (
	// compressFrom is the size from which an answer is worth compressing.
	compressFrom = 32
	// Levels for answers made on the spot, and for the files of the
	// interface, which are compressed once.
	fastBrotli, bestBrotli = 4, 9
	fastGzip, bestGzip     = gzip.DefaultCompression, gzip.BestCompression
)

type resettable interface {
	io.WriteCloser
	Reset(io.Writer)
}

// compressors that are not in use, by encoding.
var compressors = map[string]*sync.Pool{
	"br": {New: func() any { return brotli.NewWriterLevel(io.Discard, fastBrotli) }},
	"gzip": {New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, fastGzip)
		return w
	}},
}

// encodingFor is how the client wants an answer compressed: "br", "gzip" or
// "" for not at all.
func encodingFor(r *http.Request) string {
	best, bestQuality := "", 0.0
	for item := range strings.SplitSeq(strings.Join(r.Header.Values("Accept-Encoding"), ","), ",") {
		name, params, _ := strings.Cut(item, ";")
		name = netx.LowerASCII(strings.TrimSpace(name))
		if name == "identity" {
			name = ""
		} else if compressors[name] == nil {
			continue
		}
		quality := 1.0
		if q, ok := strings.CutPrefix(netx.LowerASCII(strings.TrimSpace(params)), "q="); ok {
			var err error
			if quality, err = strconv.ParseFloat(q, 64); err != nil {
				continue
			}
		}
		// Of equals, the one that compresses better.
		if quality > bestQuality || quality == bestQuality && (name == "br" || best == "") {
			best, bestQuality = name, quality
		}
	}
	if bestQuality <= 0 {
		return ""
	}
	return best
}

// compressible reports a type of data that shrinks. Pictures, archives and
// the like do not: they go as they are, with their size, so the browser can
// show how far a download is.
func compressible(contentType string) bool {
	mediaType, _, _ := strings.Cut(netx.LowerASCII(contentType), ";")
	mediaType = strings.TrimSpace(mediaType)
	switch mediaType {
	case "application/json", "application/javascript", "application/xml", "image/svg+xml", "application/manifest+json":
		return true
	}
	return strings.HasPrefix(mediaType, "text/") || strings.HasPrefix(mediaType, "message/") ||
		strings.HasSuffix(mediaType, "+json") || strings.HasSuffix(mediaType, "+xml")
}

// send answers with a body of the type in the headers, compressed when that
// helps.
func send(w http.ResponseWriter, r *http.Request, status int, body []byte) {
	sendAs(w, r, status, body, compressible(w.Header().Get("Content-Type")))
}

func sendAs(w http.ResponseWriter, r *http.Request, status int, body []byte, compress bool) {
	h := w.Header()
	if compress && len(body) >= compressFrom {
		h.Add("Vary", "Accept-Encoding")
		if encoding := encodingFor(r); encoding != "" {
			h.Set("Content-Encoding", encoding)
			w.WriteHeader(status)
			if r.Method != http.MethodHead {
				c := compressors[encoding].Get().(resettable)
				c.Reset(w)
				c.Write(body)
				c.Close()
				c.Reset(io.Discard)
				compressors[encoding].Put(c)
			}
			return
		}
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		w.Write(body)
	}
}
