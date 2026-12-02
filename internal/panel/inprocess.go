package panel

import (
	"fmt"
	"io"
	"net/http"
	"sync"
)

// handlerTransport is an http.RoundTripper that serves requests with an
// in-process handler instead of the network. The response body is a pipe, so
// streaming responses (Server-Sent Events, large downloads) flow as the
// handler writes them, and closing the body cancels the handler's writes.
type handlerTransport struct {
	h http.Handler
}

func (t handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	pr, pw := io.Pipe()
	w := &pipeWriter{header: http.Header{}, pw: pw, pr: pr, req: req, ready: make(chan *http.Response, 1)}
	if req.Body == nil {
		req.Body = http.NoBody
	}
	go func() {
		defer func() {
			if v := recover(); v != nil {
				pw.CloseWithError(fmt.Errorf("handler panic: %v", v))
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
			pw.Close()
		}()
		t.h.ServeHTTP(w, req)
	}()
	select {
	case resp := <-w.ready:
		return resp, nil
	case <-req.Context().Done():
		pr.CloseWithError(req.Context().Err())
		return nil, req.Context().Err()
	}
}

type pipeWriter struct {
	header http.Header
	pw     *io.PipeWriter
	pr     *io.PipeReader
	req    *http.Request
	ready  chan *http.Response
	once   sync.Once
}

func (w *pipeWriter) Header() http.Header { return w.header }

func (w *pipeWriter) WriteHeader(code int) {
	w.once.Do(func() {
		w.ready <- &http.Response{
			Status:        fmt.Sprintf("%d %s", code, http.StatusText(code)),
			StatusCode:    code,
			Proto:         "HTTP/1.1",
			ProtoMajor:    1,
			ProtoMinor:    1,
			Header:        w.header.Clone(),
			Body:          w.pr,
			ContentLength: -1,
			Request:       w.req,
		}
	})
}

func (w *pipeWriter) Write(b []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.pw.Write(b)
}

// Flush is a no-op: the pipe hands each write to the reader straight away.
func (w *pipeWriter) Flush() {}
