package executor

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"mime"
	"regexp"
	"strings"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/text/encoding/ianaindex"
	"golang.org/x/text/transform"
)

// BinaryType is the content type of a response that came without a Content-Type.
const BinaryType = "application/octet-stream"

// prescanLen is how far into an HTML or XML body a charset declaration is looked for (the
// WHATWG prescan length).
const prescanLen = 1024

var (
	metaCharset = regexp.MustCompile(`(?i)<meta[^>]*?charset\s*=\s*["']?\s*([A-Za-z0-9_.:\-]+)`)
	xmlEncoding = regexp.MustCompile(`\A\s*<\?xml[^>]*?encoding\s*=\s*["']([A-Za-z0-9_.:\-]+)["']`)
)

// Transcode turns a response body into Content (api-server.md, Text and encoding).
//
// Text types (text/*, application/json, *+json, application/xml, *+xml, application/csv,
// application/javascript) are decoded to UTF-8 and their type carries charset=utf-8. The
// source charset is the Content-Type charset, else a BOM, else (HTML/XML only) a <meta> charset
// or the XML declaration, else UTF-8. Invalid sequences become U+FFFD and a BOM is stripped.
//
// Anything else, or a text type with an unknown charset label, is binary: Data unchanged and
// Type as sent. An empty Content-Type is binary application/octet-stream.
func Transcode(contentType string, body []byte) Content {
	if strings.TrimSpace(contentType) == "" {
		return newContent(BinaryType, false, body)
	}
	mt, params, err := mime.ParseMediaType(contentType)
	if err != nil && !errors.Is(err, mime.ErrInvalidMediaParameter) {
		return newContent(contentType, false, body)
	}
	if !isTextType(mt) {
		return newContent(contentType, false, body)
	}
	enc, ok := sourceEncoding(mt, params["charset"], body)
	if !ok {
		return newContent(contentType, false, body)
	}
	out, _, err := transform.Bytes(enc.NewDecoder(), body)
	if err != nil {
		return newContent(contentType, false, body)
	}
	out = bytes.TrimPrefix(out, []byte("\uFEFF"))

	if params == nil {
		params = map[string]string{}
	}
	params["charset"] = "utf-8"
	typ := mime.FormatMediaType(mt, params)
	if typ == "" {
		typ = mt + "; charset=utf-8"
	}
	return newContent(typ, true, out)
}

func newContent(typ string, text bool, data []byte) Content {
	sum := sha256.Sum256(data)
	return Content{
		Type:   typ,
		Text:   text,
		Size:   int64(len(data)),
		SHA256: hex.EncodeToString(sum[:]),
		Data:   data,
	}
}

func isTextType(mt string) bool {
	switch {
	case strings.HasPrefix(mt, "text/"),
		strings.HasSuffix(mt, "+json"),
		strings.HasSuffix(mt, "+xml"):
		return true
	}
	switch mt {
	case "application/json", "application/xml", "application/csv", "application/javascript":
		return true
	}
	return false
}

func isHTML(mt string) bool { return mt == "text/html" }

func isXML(mt string) bool {
	return mt == "application/xml" || mt == "text/xml" || strings.HasSuffix(mt, "+xml")
}

// sourceEncoding picks the body's charset. ok is false for an unknown label.
func sourceEncoding(mt, label string, body []byte) (encoding.Encoding, bool) {
	if label == "" {
		label = bomCharset(body)
	}
	if label == "" {
		head := body[:min(len(body), prescanLen)]
		switch {
		case isHTML(mt):
			if m := metaCharset.FindSubmatch(head); m != nil {
				label = string(m[1])
			}
		case isXML(mt):
			if m := xmlEncoding.FindSubmatch(head); m != nil {
				label = string(m[1])
			}
		}
	}
	if label == "" {
		label = "utf-8"
	}
	return lookupCharset(label)
}

func bomCharset(body []byte) string {
	switch {
	case bytes.HasPrefix(body, []byte{0xEF, 0xBB, 0xBF}):
		return "utf-8"
	case bytes.HasPrefix(body, []byte{0xFE, 0xFF}):
		return "utf-16be"
	case bytes.HasPrefix(body, []byte{0xFF, 0xFE}):
		return "utf-16le"
	}
	return ""
}

// lookupCharset resolves a charset label with the WHATWG index, then the IANA index. The
// WHATWG "replacement" encoding (ISO-2022-KR, HZ, ...) counts as unknown: it decodes nothing.
func lookupCharset(label string) (encoding.Encoding, bool) {
	label = strings.ToLower(strings.Trim(strings.TrimSpace(label), `"'`))
	if enc, err := htmlindex.Get(label); err == nil && enc != nil {
		if enc == encoding.Replacement {
			return nil, false
		}
		return enc, true
	}
	if enc, err := ianaindex.IANA.Encoding(label); err == nil && enc != nil {
		return enc, true
	}
	return nil, false
}
