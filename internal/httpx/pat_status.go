package httpx

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
)

const maxPATStatusBodyBytes = 4 << 20

// PATErrorCodeClient returns a shallow clone of source whose transport maps
// HTTP 2xx JSON envelopes containing a non-zero LazyCat appstore errorCode to
// the corresponding HTTP status code while leaving the response body intact.
//
// Wrap the client passed into appstore.NewPAT / appstore.NewPATHTTPClient so
// this transport runs inside lzc-toolkit-go's patTransport before it rewrites
// non-zero 2xx errorCode envelopes to HTTP 400.
func PATErrorCodeClient(source *http.Client) *http.Client {
	client := http.Client{}
	if source != nil {
		client = *source
	}
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	client.Transport = patErrorCodeTransport{base: base}
	return &client
}

type patErrorCodeTransport struct {
	base http.RoundTripper
}

func (transport patErrorCodeTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := transport.base.RoundTrip(request)
	if err != nil || response == nil || response.Body == nil {
		return response, err
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return response, nil
	}
	body := response.Body
	prefix, readErr := io.ReadAll(io.LimitReader(body, maxPATStatusBodyBytes+1))
	if readErr != nil {
		_ = body.Close()
		return nil, readErr
	}
	if len(prefix) > maxPATStatusBodyBytes {
		response.Body = &patReadCloser{Reader: io.MultiReader(bytes.NewReader(prefix), body), Closer: body}
		return response, nil
	}
	if closeErr := body.Close(); closeErr != nil {
		return nil, closeErr
	}
	if mapped := mapPATErrorCodeStatus(prefix); mapped != 0 {
		response.StatusCode = mapped
		response.Status = strconv.Itoa(mapped) + " " + http.StatusText(mapped)
	}
	response.Body = io.NopCloser(bytes.NewReader(prefix))
	response.ContentLength = int64(len(prefix))
	response.TransferEncoding = nil
	if response.Header == nil {
		response.Header = make(http.Header)
	}
	response.Header.Set("Content-Length", strconv.Itoa(len(prefix)))
	response.Header.Del("Transfer-Encoding")
	return response, nil
}

func mapPATErrorCodeStatus(body []byte) int {
	var envelope struct {
		ErrorCode *int `json:"errorCode"`
	}
	if len(body) == 0 || json.Unmarshal(body, &envelope) != nil || envelope.ErrorCode == nil || *envelope.ErrorCode == 0 {
		return 0
	}
	code := *envelope.ErrorCode
	switch {
	case code >= 40100 && code <= 40199:
		return http.StatusUnauthorized
	case code >= 40300 && code <= 40399:
		return http.StatusForbidden
	case code >= 40400 && code <= 40499:
		return http.StatusNotFound
	case code >= 40900 && code <= 40999:
		return http.StatusConflict
	case code >= 42900 && code <= 42999:
		return http.StatusTooManyRequests
	case code >= 50000 && code <= 59999:
		status := code / 100
		if status < 500 || status > 599 || http.StatusText(status) == "" {
			return http.StatusInternalServerError
		}
		return status
	default:
		return 0
	}
}

type patReadCloser struct {
	io.Reader
	io.Closer
}
