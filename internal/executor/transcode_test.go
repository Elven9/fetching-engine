package executor

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/traditionalchinese"
)

func encode(t *testing.T, enc encoding.Encoding, s string) []byte {
	t.Helper()
	b, err := enc.NewEncoder().Bytes([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func wantText(t *testing.T, c Content, typ, text string) {
	t.Helper()
	if !c.Text || c.Type != typ || string(c.Data) != text {
		t.Fatalf("Content = {Type:%q Text:%v Data:%q}, want {%q true %q}", c.Type, c.Text, c.Data, typ, text)
	}
}

func wantBinary(t *testing.T, c Content, typ string, body []byte) {
	t.Helper()
	if c.Text || c.Type != typ || string(c.Data) != string(body) {
		t.Fatalf("Content = {Type:%q Text:%v}, want binary %q", c.Type, c.Text, typ)
	}
}

func TestBig5CharsetIsTranscoded(t *testing.T) {
	body := encode(t, traditionalchinese.Big5, "公開資訊觀測站")
	wantText(t, Transcode("text/html; charset=Big5", body), "text/html; charset=utf-8", "公開資訊觀測站")
}

func TestShiftJISCharsetIsTranscoded(t *testing.T) {
	body := encode(t, japanese.ShiftJIS, "こんにちは")
	wantText(t, Transcode("text/plain; charset=Shift_JIS", body), "text/plain; charset=utf-8", "こんにちは")
}

func TestISO88591CharsetIsTranscoded(t *testing.T) {
	wantText(t, Transcode("text/plain; charset=ISO-8859-1", []byte("caf\xe9")), "text/plain; charset=utf-8", "café")
}

func TestMissingCharsetIsUTF8(t *testing.T) {
	wantText(t, Transcode("application/json", []byte(`{"a":"é"}`)), "application/json; charset=utf-8", `{"a":"é"}`)
}

func TestUTF8BOMIsDetectedAndStripped(t *testing.T) {
	body := append([]byte{0xEF, 0xBB, 0xBF}, "héllo"...)
	wantText(t, Transcode("text/plain", body), "text/plain; charset=utf-8", "héllo")
}

func TestUTF16BOMIsDetected(t *testing.T) {
	body := []byte{0xFF, 0xFE, 'h', 0, 'i', 0}
	wantText(t, Transcode("text/plain", body), "text/plain; charset=utf-8", "hi")
}

func TestHTMLMetaCharsetIsUsed(t *testing.T) {
	body := append([]byte(`<html><head><meta charset="big5"></head><body>`), encode(t, traditionalchinese.Big5, "台灣")...)
	c := Transcode("text/html", body)
	wantText(t, c, "text/html; charset=utf-8", `<html><head><meta charset="big5"></head><body>台灣`)
}

func TestHTMLHTTPEquivCharsetIsUsed(t *testing.T) {
	head := `<meta http-equiv="Content-Type" content="text/html; charset=Shift_JIS">`
	body := append([]byte(head), encode(t, japanese.ShiftJIS, "日本")...)
	wantText(t, Transcode("text/html", body), "text/html; charset=utf-8", head+"日本")
}

func TestMetaCharsetIsIgnoredForNonHTML(t *testing.T) {
	body := []byte("<meta charset=\"big5\"> caf\xc3\xa9")
	wantText(t, Transcode("text/plain", body), "text/plain; charset=utf-8", "<meta charset=\"big5\"> café")
}

func TestXMLDeclarationEncodingIsUsed(t *testing.T) {
	decl := `<?xml version="1.0" encoding="ISO-8859-1"?>`
	body := append([]byte(decl), "<a>caf\xe9</a>"...)
	wantText(t, Transcode("application/rss+xml", body), "application/rss+xml; charset=utf-8", decl+"<a>café</a>")
}

func TestContentTypeCharsetWinsOverBOMAndMeta(t *testing.T) {
	body := []byte("<meta charset=\"big5\">caf\xe9")
	wantText(t, Transcode("text/html; charset=iso-8859-1", body), "text/html; charset=utf-8", "<meta charset=\"big5\">café")
}

func TestInvalidBytesBecomeReplacementCharacter(t *testing.T) {
	wantText(t, Transcode("text/plain; charset=utf-8", []byte("a\xffb")), "text/plain; charset=utf-8", "a\uFFFDb")
}

func TestUnknownCharsetLabelIsBinary(t *testing.T) {
	body := []byte("hello")
	wantBinary(t, Transcode("text/plain; charset=x-no-such-charset", body), "text/plain; charset=x-no-such-charset", body)
}

func TestPDFIsBinary(t *testing.T) {
	body := []byte("%PDF-1.7\x00\xff")
	wantBinary(t, Transcode("application/pdf", body), "application/pdf", body)
}

func TestPlusJSONTypeIsText(t *testing.T) {
	wantText(t, Transcode("application/problem+json", []byte(`{}`)), "application/problem+json; charset=utf-8", `{}`)
}

func TestListedApplicationTypesAreText(t *testing.T) {
	for _, mt := range []string{"application/json", "application/xml", "application/csv", "application/javascript", "text/csv"} {
		if c := Transcode(mt, []byte("x")); !c.Text {
			t.Errorf("%s is not text", mt)
		}
	}
}

func TestOtherParametersAreKept(t *testing.T) {
	c := Transcode("text/plain; format=flowed; charset=latin1", []byte("x"))
	wantText(t, c, "text/plain; charset=utf-8; format=flowed", "x")
}

func TestEmptyContentTypeIsOctetStream(t *testing.T) {
	body := []byte("abc")
	wantBinary(t, Transcode("", body), "application/octet-stream", body)
}

func TestSizeAndSHA256AreOfTranscodedData(t *testing.T) {
	c := Transcode("text/plain; charset=iso-8859-1", []byte("caf\xe9"))
	sum := sha256.Sum256([]byte("café"))
	if c.Size != int64(len("café")) || c.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("Size=%d SHA256=%s", c.Size, c.SHA256)
	}
}
