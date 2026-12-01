package restful

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func TestQueryParameter(t *testing.T) {
	hreq := http.Request{Method: "GET"}
	hreq.URL, _ = url.Parse("http://www.google.com/search?q=foo&q=bar")
	rreq := Request{Request: &hreq}
	if rreq.QueryParameter("q") != "foo" {
		t.Errorf("q!=foo %#v", rreq)
	}
}

func TestQueryParameters(t *testing.T) {
	hreq := http.Request{Method: "GET"}
	hreq.URL, _ = url.Parse("http://www.google.com/search?q=foo&q=bar")
	rreq := Request{Request: &hreq}
	parameters := rreq.QueryParameters("q")
	if len(parameters) != 2 {
		t.Fatalf("len(q)!=2 %#v", rreq)
	} else {
		if parameters[0] != "foo" || parameters[1] != "bar" {
			t.Fatalf("invalid content: required [\"foo\" \"bar\", got: %#v", parameters)
		}
	}
}

type Anything map[string]interface{}

type Number struct {
	ValueFloat float64
	ValueInt   int64
}

type Sample struct {
	Value string
}

func TestReadEntityJson(t *testing.T) {
	bodyReader := strings.NewReader(`{"Value" : "42"}`)
	httpRequest, _ := http.NewRequest("GET", "/test", bodyReader)
	httpRequest.Header.Set("Content-Type", "application/json")
	request := &Request{Request: httpRequest}
	sam := new(Sample)
	request.ReadEntity(sam)
	if sam.Value != "42" {
		t.Fatal("read failed")
	}
}

func TestReadEntityJsonCharset(t *testing.T) {
	bodyReader := strings.NewReader(`{"Value" : "42"}`)
	httpRequest, _ := http.NewRequest("GET", "/test", bodyReader)
	httpRequest.Header.Set("Content-Type", "application/json; charset=UTF-8")
	request := NewRequest(httpRequest)
	sam := new(Sample)
	request.ReadEntity(sam)
	if sam.Value != "42" {
		t.Fatal("read failed")
	}
}

func TestReadEntityJsonNumber(t *testing.T) {
	bodyReader := strings.NewReader(`{"Value" : 4899710515899924123}`)
	httpRequest, _ := http.NewRequest("GET", "/test", bodyReader)
	httpRequest.Header.Set("Content-Type", "application/json")
	request := &Request{Request: httpRequest}
	any := make(Anything)
	request.ReadEntity(&any)
	number, ok := any["Value"].(json.Number)
	if !ok {
		t.Fatal("read failed")
	}
	vint, err := number.Int64()
	if err != nil {
		t.Fatal("convert failed")
	}
	if vint != 4899710515899924123 {
		t.Fatal("read failed")
	}
	vfloat, err := number.Float64()
	if err != nil {
		t.Fatal("convert failed")
	}
	// match the default behaviour
	vstring := strconv.FormatFloat(vfloat, 'e', 15, 64)
	if vstring != "4.899710515899924e+18" {
		t.Fatal("convert float64 failed")
	}
}

func TestReadEntityJsonLong(t *testing.T) {
	bodyReader := strings.NewReader(`{"ValueFloat" : 4899710515899924123, "ValueInt": 4899710515899924123}`)
	httpRequest, _ := http.NewRequest("GET", "/test", bodyReader)
	httpRequest.Header.Set("Content-Type", "application/json")
	request := &Request{Request: httpRequest}
	number := new(Number)
	request.ReadEntity(&number)
	if number.ValueInt != 4899710515899924123 {
		t.Fatal("read failed")
	}
	// match the default behaviour
	vstring := strconv.FormatFloat(number.ValueFloat, 'e', 15, 64)
	if vstring != "4.899710515899924e+18" {
		t.Fatal("convert float64 failed")
	}
}

func TestBodyParameter(t *testing.T) {
	bodyReader := strings.NewReader(`value1=42&value2=43`)
	httpRequest, _ := http.NewRequest("POST", "/test?value1=44", bodyReader) // POST and PUT body parameters take precedence over URL query string
	httpRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	request := NewRequest(httpRequest)
	v1, err := request.BodyParameter("value1")
	if err != nil {
		t.Error(err)
	}
	v2, err := request.BodyParameter("value2")
	if err != nil {
		t.Error(err)
	}
	if v1 != "42" || v2 != "43" {
		t.Fatal("read failed")
	}
}

func TestReadEntityUnkown(t *testing.T) {
	bodyReader := strings.NewReader("?")
	httpRequest, _ := http.NewRequest("GET", "/test", bodyReader)
	httpRequest.Header.Set("Content-Type", "application/rubbish")
	request := NewRequest(httpRequest)
	sam := new(Sample)
	err := request.ReadEntity(sam)
	if err == nil {
		t.Fatal("read should be in error")
	}
}

func TestSetAttribute(t *testing.T) {
	bodyReader := strings.NewReader("?")
	httpRequest, _ := http.NewRequest("GET", "/test", bodyReader)
	request := NewRequest(httpRequest)
	request.SetAttribute("go", "there")
	there := request.Attribute("go")
	if there != "there" {
		t.Fatalf("missing request attribute:%v", there)
	}
}

type compressedOrderEntity struct {
	OrderID string `json:"orderId"`
}

func mustGzipCompressRequestTest(t *testing.T, payload string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	if _, err := writer.Write([]byte(payload)); err != nil {
		t.Fatalf("gzip write failed: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("gzip close failed: %v", err)
	}
	return buffer.Bytes()
}

func newGzipOrderRequestTest(t *testing.T, payload string) *Request {
	t.Helper()
	httpRequest, err := http.NewRequest(http.MethodPost, "/orders", bytes.NewReader(mustGzipCompressRequestTest(t, payload)))
	if err != nil {
		t.Fatalf("new http request failed: %v", err)
	}
	// Include a charset parameter to ensure the media-type lookup still works.
	httpRequest.Header.Set(HEADER_ContentType, MIME_JSON+"; charset=UTF-8")
	httpRequest.Header.Set(HEADER_ContentEncoding, ENCODING_GZIP)
	return NewRequest(httpRequest)
}

// TestReadEntityCompressedAlternatingRequestsReread reproduces the pooled
// gzip reader aliasing bug: two compressed requests are read alternately so
// the same pooled reader is Reset onto different streams. Reading the first
// request again must still return its own entity, and repeated reads of the
// same request must yield identical results.
func TestReadEntityCompressedAlternatingRequestsReread(t *testing.T) {
	firstRequest := newGzipOrderRequestTest(t, `{"orderId":"ORDER-0001"}`)
	secondRequest := newGzipOrderRequestTest(t, `{"orderId":"ORDER-0002"}`)

	var firstEntity compressedOrderEntity
	if err := firstRequest.ReadEntity(&firstEntity); err != nil {
		t.Fatalf("first request ReadEntity failed: %v", err)
	}
	if firstEntity.OrderID != "ORDER-0001" {
		t.Fatalf("first request initial read = %q, want ORDER-0001", firstEntity.OrderID)
	}

	var secondEntity compressedOrderEntity
	if err := secondRequest.ReadEntity(&secondEntity); err != nil {
		t.Fatalf("second request ReadEntity failed: %v", err)
	}
	if secondEntity.OrderID != "ORDER-0002" {
		t.Fatalf("second request read = %q, want ORDER-0002", secondEntity.OrderID)
	}

	// Alternate the reads; the pooled reader may be reused across requests.
	var firstAlternate compressedOrderEntity
	if err := firstRequest.ReadEntity(&firstAlternate); err != nil {
		t.Fatalf("first request alternating ReadEntity failed: %v", err)
	}
	var secondAlternate compressedOrderEntity
	if err := secondRequest.ReadEntity(&secondAlternate); err != nil {
		t.Fatalf("second request alternating ReadEntity failed: %v", err)
	}

	// Go back to the first request and read its entity once more.
	var firstAgain compressedOrderEntity
	if err := firstRequest.ReadEntity(&firstAgain); err != nil {
		t.Fatalf("first request re-read failed: %v", err)
	}

	if firstAgain.OrderID != firstEntity.OrderID {
		t.Fatalf("first request result inconsistent: first read %q, re-read %q", firstEntity.OrderID, firstAgain.OrderID)
	}
	if firstAgain.OrderID != "ORDER-0001" {
		t.Fatalf("first request returned another request's order: got %q want ORDER-0001", firstAgain.OrderID)
	}
	if firstAlternate.OrderID != "ORDER-0001" {
		t.Fatalf("first request alternating read = %q, want ORDER-0001", firstAlternate.OrderID)
	}
	if secondEntity.OrderID != "ORDER-0002" || secondAlternate.OrderID != "ORDER-0002" {
		t.Fatalf("second request results inconsistent: initial %q, alternating %q", secondEntity.OrderID, secondAlternate.OrderID)
	}
}

// TestReadEntityInvalidGzipBodyError ensures a corrupt compressed body still
// surfaces as an error (mapped to HTTP 400 by the route/error handling).
func TestReadEntityInvalidGzipBodyError(t *testing.T) {
	httpRequest, _ := http.NewRequest(http.MethodPost, "/orders", strings.NewReader("this is not a gzip payload"))
	httpRequest.Header.Set(HEADER_ContentType, MIME_JSON)
	httpRequest.Header.Set(HEADER_ContentEncoding, ENCODING_GZIP)
	request := NewRequest(httpRequest)

	var entity Sample
	if err := request.ReadEntity(&entity); err == nil {
		t.Fatal("expected decompression error for invalid gzip body, got nil")
	}
}
