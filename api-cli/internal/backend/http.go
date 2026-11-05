package backend

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"
)

const maxMetadataBytes = 8 << 20

func newHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// A redirected submission/upload can change method or lose its body.
			if via[0].Method != http.MethodGet && via[0].Method != http.MethodHead {
				return http.ErrUseLastResponse
			}
			if len(via) >= 10 {
				return fmt.Errorf("stopped after 10 redirects")
			}
			// Go otherwise forwards credentials to subdomains, even across ports.
			if !sameOrigin(via[0].URL, req.URL) {
				req.Header.Del("Authorization")
				req.Header.Del("Cookie")
				req.Header.Del("Proxy-Authorization")
			}
			return nil
		},
	}
}

// metadataRequest retries only read-only requests, including interrupted bodies.
// A POST may already have created a billable job when its response is lost.
func metadataRequest(client *http.Client, req *http.Request) (int, []byte, error) {
	attempts := 1
	if req.Method == http.MethodGet || req.Method == http.MethodHead {
		attempts = 3
	}
	for attempt := 0; attempt < attempts; attempt++ {
		resp, err := client.Do(req)
		var raw []byte
		status := 0
		delay := time.Duration(attempt+1) * 250 * time.Millisecond
		if err == nil {
			status = resp.StatusCode
			raw, err = io.ReadAll(io.LimitReader(resp.Body, maxMetadataBytes+1))
			resp.Body.Close()
			if len(raw) > maxMetadataBytes {
				return status, nil, fmt.Errorf("HTTP metadata response exceeds %d bytes", maxMetadataBytes)
			}
			if seconds, parseErr := strconv.Atoi(resp.Header.Get("Retry-After")); parseErr == nil && seconds >= 0 {
				delay = time.Duration(min(seconds, 30)) * time.Second
			} else if date, parseErr := http.ParseTime(resp.Header.Get("Retry-After")); parseErr == nil {
				delay = max(0, min(time.Until(date), 30*time.Second))
			}
		}
		var networkError net.Error
		retry := status == 408 || status == 429 || status == 502 || status == 503 || status == 504
		if err != nil {
			retry = errors.As(err, &networkError) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
		}
		if !retry || attempt == attempts-1 || req.Context().Err() != nil {
			return status, raw, err
		}
		timer := time.NewTimer(delay)
		select {
		case <-req.Context().Done():
			timer.Stop()
			return status, nil, req.Context().Err()
		case <-timer.C:
		}
	}
	panic("unreachable")
}
