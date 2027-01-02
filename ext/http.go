package ext

import (
	"bytes"
	"context"
	"net/http"
	"strings"
)

// Handle lets an extension that is compiled in answer a Request with an
// http.Handler. An answer of 400 or above becomes the Error of the Response.
func Handle(ctx context.Context, h http.Handler, r Request) Response {
	target := "/" + strings.TrimPrefix(r.Path, "/")
	if len(r.Query) > 0 {
		target += "?" + r.Query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, target, bytes.NewReader(r.Body))
	if err != nil {
		return Response{Status: http.StatusBadRequest, Error: err.Error()}
	}
	if r.ContentType != "" {
		req.Header.Set("Content-Type", r.ContentType)
	}
	rec := &recorder{header: http.Header{}, status: http.StatusOK}
	h.ServeHTTP(rec, req)
	if rec.status >= 400 {
		return Response{Status: rec.status, Error: strings.TrimSpace(rec.body.String())}
	}
	return Response{Status: rec.status, Body: rec.body.Bytes()}
}

type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header         { return r.header }
func (r *recorder) WriteHeader(status int)      { r.status = status }
func (r *recorder) Write(b []byte) (int, error) { return r.body.Write(b) }
