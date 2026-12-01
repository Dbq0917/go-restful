package restful

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// containerQuotePushRecord is one record of the market-data push array.
type containerQuotePushRecord struct {
	Seq    int    `json:"seq"`
	Symbol string `json:"symbol"`
	Price  int    `json:"price"`
	Volume int    `json:"volume"`
	TS     int64  `json:"ts"`
}

// writeContainerQuotePushStream streams a success JSON array of quote records,
// roughly 32KB before the crash. Serialization dies on the 400th record when
// a nil pointer is dereferenced, mirroring the market-push incident.
func writeContainerQuotePushStream(w io.Writer) {
	_, _ = io.WriteString(w, `{"code":0,"message":"ok","data":[`)
	for i := 0; i < 500; i++ {
		if i == 400 {
			var missing *containerQuotePushRecord
			_ = missing.Price // nil pointer dereference at the 400th record
		}
		if i > 0 {
			_, _ = io.WriteString(w, ",")
		}
		_, _ = fmt.Fprintf(w, `{"seq":%d,"symbol":"SZ000001","price":%d.%03d,"volume":123456,"ts":1764600000000}`, i, 10+i%40, (i*7)%1000)
	}
	_, _ = io.WriteString(w, `]}`)
}

// containerQuotePushPrefix returns exactly the bytes the stream writes before
// the panic at record 400.
func containerQuotePushPrefix(t *testing.T) []byte {
	t.Helper()
	var prefix bytes.Buffer
	func() {
		defer func() { _ = recover() }()
		writeContainerQuotePushStream(&prefix)
	}()
	if prefix.Len() < 20000 {
		t.Fatalf("expected a multi-KB array before the crash, got %d bytes", prefix.Len())
	}
	return prefix.Bytes()
}

func newContainerQuotePushContainer(t *testing.T, compress bool) *Container {
	t.Helper()
	wc := NewContainer()
	wc.DoNotRecover(false) // enable the recovery boundary exercised by this test
	if compress {
		wc.EnableContentEncoding(true)
	}
	ws := new(WebService).Path("/")
	ws.Route(ws.GET("/quotes/push").To(containerQuotePushHandler))
	wc.Add(ws)
	return wc
}

// containerQuotePushHandler writes the success headers first and then streams
// the large quote array that panics at record 400. It is a named function so
// that route naming does not perturb the package-wide anonymous-func counter.
func containerQuotePushHandler(request *Request, response *Response) {
	response.Header().Set(HEADER_ContentType, MIME_JSON)
	response.WriteHeader(http.StatusOK)
	writeContainerQuotePushStream(response)
}

func containerPreWritePanicHandler(request *Request, response *Response) {
	panic("boom-before-write")
}

func containerCustomRecoverPanicHandler(request *Request, response *Response) {
	panic("custom-boom")
}

func containerDisabledRecoverPanicHandler(request *Request, response *Response) {
	panic("propagate-boom")
}

func containerTestTail(b []byte, n int) string {
	if len(b) <= n {
		return string(b)
	}
	return string(b[len(b)-n:])
}

// TestContainerRecoverAfterResponseWritten reproduces the market-push incident:
// the success status and a large partial JSON array have already been written
// when serialization panics. The recovery boundary must not append the stack
// trace to the committed response (plain or gzip), and over a real connection
// it must disconnect instead of delivering a 200 response with an unparseable
// tail.
func TestContainerRecoverAfterResponseWritten(t *testing.T) {
	prefix := containerQuotePushPrefix(t)
	stackMarker := []byte("recover from panic")
	t.Logf("partial push payload before crash: %d bytes", len(prefix))

	t.Run("plain recorder keeps only the partial JSON", func(t *testing.T) {
		wc := newContainerQuotePushContainer(t, false)
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest("GET", "/quotes/push", nil)
		wc.ServeHTTP(recorder, request)

		body := recorder.Body.Bytes()
		if recorder.Code != http.StatusOK {
			t.Errorf("the success status was already committed; recorder code=%d", recorder.Code)
		}
		if bytes.Contains(body, stackMarker) || bytes.Contains(body, []byte("goroutine ")) {
			t.Fatalf("panic stack tail was appended after the partial JSON:\n%s", containerTestTail(body, 800))
		}
		if !bytes.Equal(body, prefix) {
			t.Fatalf("body must be exactly the bytes written before the panic (no stack tail); got %d bytes, want %d; tail=%q",
				len(body), len(prefix), containerTestTail(body, 160))
		}
	})

	t.Run("gzip stream is not finalized as complete", func(t *testing.T) {
		wc := newContainerQuotePushContainer(t, true)
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest("GET", "/quotes/push", nil)
		request.Header.Set(HEADER_AcceptEncoding, ENCODING_GZIP)
		wc.ServeHTTP(recorder, request)

		raw := recorder.Body.Bytes()
		if recorder.Code != http.StatusOK {
			t.Errorf("the success status was already committed; recorder code=%d", recorder.Code)
		}
		if encoding := recorder.Header().Get(HEADER_ContentEncoding); encoding != ENCODING_GZIP {
			t.Errorf("expected %s content-encoding header, got %q", ENCODING_GZIP, encoding)
		}
		if bytes.Contains(raw, stackMarker) {
			t.Fatal("panic stack marker found in the raw gzip response")
		}
		reader, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("expected a gzip header on the truncated stream: %v", err)
		}
		decoded, readErr := io.ReadAll(reader)
		if readErr == nil {
			t.Fatalf("gzip stream was closed as a complete response after the panic (decoded %d bytes); tail=%q",
				len(decoded), containerTestTail(decoded, 200))
		}
		if bytes.Contains(decoded, stackMarker) {
			t.Fatal("panic stack was compressed into the response body")
		}
		if len(decoded) > 0 && !bytes.HasPrefix(prefix, decoded) {
			t.Fatalf("decoded bytes are not the start of the partial push payload; decodedLen=%d", len(decoded))
		}
	})

	t.Run("real connection is truncated", func(t *testing.T) {
		wc := newContainerQuotePushContainer(t, false)
		server := httptest.NewServer(wc)
		defer server.Close()

		response, err := server.Client().Get(server.URL + "/quotes/push")
		if err != nil {
			// The boundary hijacked and closed the connection before headers
			// were flushed: the client sees a broken connection.
			return
		}
		defer response.Body.Close()
		body, readErr := io.ReadAll(response.Body)
		if bytes.Contains(body, stackMarker) {
			t.Fatalf("client received the panic stack tail:\n%s", containerTestTail(body, 500))
		}
		if readErr == nil {
			t.Fatalf("expected the connection to be cut mid-response, but body completed with %d bytes and status %d; tail=%q",
				len(body), response.StatusCode, containerTestTail(body, 200))
		}
	})
}

// TestContainerRecoverBeforeWriteReturns500 guards the unchanged behavior for
// panics that occur before any response byte is written: the default recovery
// handler still sends HTTP 500 with the panic reason in the body.
func TestContainerRecoverBeforeWriteReturns500(t *testing.T) {
	wc := NewContainer()
	wc.DoNotRecover(false)
	ws := new(WebService).Path("/")
	ws.Route(ws.GET("/boom").To(containerPreWritePanicHandler))
	wc.Add(ws)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest("GET", "/boom", nil)
	wc.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 for a pre-write panic, got %d", recorder.Code)
	}
	if !bytes.Contains(recorder.Body.Bytes(), []byte("boom-before-write")) {
		t.Fatalf("expected the panic reason in the error body, got %q", recorder.Body.String())
	}
}

// TestContainerCustomRecoverHandlerBeforeWrite guards that a custom
// RecoverHandler is still invoked with the writer when the response has not
// started.
func TestContainerCustomRecoverHandlerBeforeWrite(t *testing.T) {
	called := false
	wc := NewContainer()
	wc.DoNotRecover(false)
	wc.RecoverHandler(func(panicReason interface{}, writer http.ResponseWriter) {
		called = true
		writer.Header().Set("X-Custom-Recover", "yes")
		writer.WriteHeader(http.StatusTeapot)
		_, _ = writer.Write([]byte("custom-recovery"))
	})
	ws := new(WebService).Path("/")
	ws.Route(ws.GET("/boom").To(containerCustomRecoverPanicHandler))
	wc.Add(ws)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest("GET", "/boom", nil)
	wc.ServeHTTP(recorder, request)

	if !called {
		t.Fatal("custom RecoverHandler was not called for a pre-write panic")
	}
	if recorder.Header().Get("X-Custom-Recover") != "yes" {
		t.Fatalf("custom recovery header not set: %v", recorder.Header())
	}
	if recorder.Code != http.StatusTeapot {
		t.Fatalf("expected custom status 418, got %d", recorder.Code)
	}
	if recorder.Body.String() != "custom-recovery" {
		t.Fatalf("unexpected custom recovery body %q", recorder.Body.String())
	}
}

// TestContainerDoNotRecoverPropagatesPanic guards that disabling recovery
// keeps the original panic propagation behavior.
func TestContainerDoNotRecoverPropagatesPanic(t *testing.T) {
	wc := NewContainer()
	wc.DoNotRecover(true)
	ws := new(WebService).Path("/")
	ws.Route(ws.GET("/boom").To(containerDisabledRecoverPanicHandler))
	wc.Add(ws)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest("GET", "/boom", nil)
	defer func() {
		if recovered := recover(); recovered == nil {
			t.Fatal("expected the panic to propagate when recovery is disabled")
		} else if fmt.Sprint(recovered) != "propagate-boom" {
			t.Fatalf("unexpected propagated panic: %v", recovered)
		}
	}()
	wc.ServeHTTP(recorder, request)
}

// go test -v -test.run TestContainer_computeAllowedMethods ...restful
func TestContainer_computeAllowedMethods(t *testing.T) {
	wc := NewContainer()
	ws1 := new(WebService).Path("/users")
	ws1.Route(ws1.GET("{i}").To(dummy))
	ws1.Route(ws1.POST("{i}").To(dummy))
	wc.Add(ws1)
	httpRequest, _ := http.NewRequest("GET", "http://api.his.com/users/1", nil)
	rreq := Request{Request: httpRequest}
	m := wc.computeAllowedMethods(&rreq)
	if len(m) != 2 {
		t.Errorf("got %d expected 2 methods, %v", len(m), m)
	}
}

func TestContainer_HandleWithFilter(t *testing.T) {
	prefilterCalled := false
	postfilterCalled := false
	httpHandlerCalled := false

	contextAvailable := false

	wc := NewContainer()
	wc.Filter(func(request *Request, response *Response, chain *FilterChain) {
		prefilterCalled = true
		request.Request = request.Request.WithContext(context.WithValue(request.Request.Context(), "prefilterContextSet", "true"))
		chain.ProcessFilter(request, response)
	})
	wc.HandleWithFilter("/", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		httpHandlerCalled = true
		_, ok1 := req.Context().Value("prefilterContextSet").(string)
		_, ok2 := req.Context().Value("postfilterContextSet").(string)
		if ok1 && ok2 {
			contextAvailable = true
		}

		w.Write([]byte("ok"))
	}))
	wc.Filter(func(request *Request, response *Response, chain *FilterChain) {
		postfilterCalled = true
		request.Request = request.Request.WithContext(context.WithValue(request.Request.Context(), "postfilterContextSet", "true"))
		chain.ProcessFilter(request, response)
	})

	recorder := httptest.NewRecorder()
	request, _ := http.NewRequest("GET", "/", nil)
	wc.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Errorf("unexpected code %d", recorder.Code)
	}
	if recorder.Body.String() != "ok" {
		t.Errorf("unexpected body %s", recorder.Body.String())
	}
	if !prefilterCalled {
		t.Errorf("filter added before calling HandleWithFilter wasn't called")
	}
	if !postfilterCalled {
		t.Errorf("filter added after calling HandleWithFilter wasn't called")
	}
	if !httpHandlerCalled {
		t.Errorf("handler added by calling HandleWithFilter wasn't called")
	}
	if !contextAvailable {
		t.Errorf("Context not available in http handler")
	}
}

func TestContainerAddAndRemove(t *testing.T) {
	ws1 := new(WebService).Path("/")
	ws2 := new(WebService).Path("/users")
	wc := NewContainer()
	wc.Add(ws1)
	wc.Add(ws2)
	wc.Remove(ws2)
	if len(wc.webServices) != 1 {
		t.Errorf("expected one webservices")
	}
	if !wc.isRegisteredOnRoot {
		t.Errorf("expected on root registered")
	}
	wc.Remove(ws1)
	if len(wc.webServices) > 0 {
		t.Errorf("expected zero webservices")
	}
	if wc.isRegisteredOnRoot {
		t.Errorf("expected not on root registered")
	}
}

func TestContainerCompressResponse(t *testing.T) {
	wc := NewContainer()
	ws := new(WebService).Path("/")
	ws.Route(ws.GET("/").To(dummy))
	wc.Add(ws)

	// no accept header, encoding disabled
	{
		recorder := httptest.NewRecorder()
		request, _ := http.NewRequest("GET", "/", nil)
		wc.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Errorf("unexpected code %d", recorder.Code)
		}
		if recorder.Body.String() != "dummy" {
			t.Errorf("unexpected body %s", recorder.Body.String())
		}
	}

	// with gzip accept header, encoding disabled
	{
		recorder := httptest.NewRecorder()
		request, _ := http.NewRequest("GET", "/", nil)
		request.Header.Set("accept-encoding", "gzip")
		wc.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Errorf("unexpected code %d", recorder.Code)
		}
		if recorder.Body.String() != "dummy" {
			t.Errorf("unexpected body %s", recorder.Body.String())
		}
	}

	// no accept header, encoding enabled
	{
		wc.EnableContentEncoding(true)
		recorder := httptest.NewRecorder()
		request, _ := http.NewRequest("GET", "/", nil)
		wc.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Errorf("unexpected code %d", recorder.Code)
		}
		if recorder.Body.String() != "dummy" {
			t.Errorf("unexpected body %s", recorder.Body.String())
		}
	}

	// with accept gzip header, encoding enabled
	{
		wc.EnableContentEncoding(true)
		recorder := httptest.NewRecorder()
		request, _ := http.NewRequest("GET", "/", nil)
		request.Header.Set("accept-encoding", "gzip")
		wc.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Errorf("unexpected code %d", recorder.Code)
		}
		if hex.EncodeToString(recorder.Body.Bytes()) == hex.EncodeToString(gzippedDummy()) {
			t.Errorf("unexpected body %v", recorder.Body.Bytes())
		}
	}
	// response says it is already compressed
	{
		wc.EnableContentEncoding(true)
		recorder := httptest.NewRecorder()
		request, _ := http.NewRequest("GET", "/", nil)
		request.Header.Set("accept-encoding", "gzip")
		recorder.HeaderMap.Set("content-encoding", "gzip")
		wc.ServeHTTP(recorder, request)
		if recorder.Body.String() != "dummy" {
			t.Errorf("unexpected body %s", recorder.Body.String())
		}
	}
}
