package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMetadataRetriesOnlyQueries(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut} {
		t.Run(method, func(t *testing.T) {
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if calls == 1 {
					w.Header().Set("Retry-After", "0")
					w.WriteHeader(503)
					return
				}
				fmt.Fprint(w, `{"ok":true}`)
			}))
			defer srv.Close()
			req, _ := http.NewRequest(method, srv.URL, strings.NewReader("body"))
			status, _, err := metadataRequest(newHTTPClient(time.Second), req)
			wantCalls, wantStatus := 1, 503
			if method == http.MethodGet {
				wantCalls, wantStatus = 2, 200
			}
			if err != nil || calls != wantCalls || status != wantStatus {
				t.Fatalf("calls=%d status=%d err=%v", calls, status, err)
			}
		})
	}
}

func TestMetadataRetryCancellation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(429)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	_, _, err := metadataRequest(newHTTPClient(time.Second), req)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected canceled retry, got %v", err)
	}
}

func TestMetadataRejectsOversizedAndTruncatedBodies(t *testing.T) {
	for _, oversized := range []bool{false, true} {
		t.Run(fmt.Sprint(oversized), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if oversized {
					fmt.Fprint(w, strings.Repeat("x", maxMetadataBytes+1))
				} else {
					w.Header().Set("Content-Length", "100")
					fmt.Fprint(w, `{"code":0}`)
				}
			}))
			defer srv.Close()
			req, _ := http.NewRequest(http.MethodPost, srv.URL, nil)
			if _, _, err := metadataRequest(newHTTPClient(time.Second), req); err == nil {
				t.Fatal("expected response body error")
			}
		})
	}
}

func TestHTTPRedirectPolicy(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut} {
		t.Run(method, func(t *testing.T) {
			redirected := 0
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				redirected++
				if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
					t.Error("credentials leaked across origins")
				}
			}))
			defer target.Close()
			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL, 302)
			}))
			defer source.Close()
			req, _ := http.NewRequest(method, source.URL, strings.NewReader("upload"))
			req.Header.Set("Authorization", "Bearer secret")
			req.Header.Set("Cookie", "secret=yes")
			resp, err := newHTTPClient(time.Second).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if method == http.MethodGet {
				if redirected != 1 || resp.StatusCode != 200 {
					t.Fatal("GET redirect failed")
				}
			} else if redirected != 0 || resp.StatusCode != 302 {
				t.Fatal("submission/upload followed a redirect")
			}
		})
	}
}

func TestV1UploadProxyPrefixAndSignedAuthorization(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /proxy/v1/uploads":
			fmt.Fprint(w, `{"id":"u","upload_url":"/proxy/put?signature=a%2Fb","upload_headers":{"Authorization":"Signed storage"}}`)
		case "PUT /proxy/put":
			if r.URL.RawQuery != "signature=a%2Fb" || r.Header.Get("Authorization") != "Signed storage" {
				t.Errorf("upload URL or headers changed: %s %v", r.URL, r.Header)
			}
			io.Copy(io.Discard, r.Body)
			w.WriteHeader(204)
		case "POST /proxy/v1/uploads/u/complete":
			fmt.Fprint(w, `{"status":"completed","file":{"id":"file-1"}}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "a.pdf")
	if err := os.WriteFile(path, []byte("pdf"), 0600); err != nil {
		t.Fatal(err)
	}
	b := NewLocalBackend(srv.URL + "/proxy")
	b.APIKey = "API secret"
	id, err := b.uploadV1(context.Background(), path)
	if err != nil || id != "file-1" {
		t.Fatalf("id=%q err=%v", id, err)
	}
}

func TestCloudRejectsUploadRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(302)
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "a.pdf")
	if err := os.WriteFile(path, []byte("pdf"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := NewCloudBackend(srv.URL, "secret").putFile(context.Background(), srv.URL, path); err == nil {
		t.Fatal("redirect accepted as a successful upload")
	}
}
