package provider

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func testClient(url string) *Client {
	c := NewClient("sk_test_x", url, "1.2.3")
	c.maxBackoff = 10 * time.Millisecond
	return c
}

// statusServer answers each request with the next status in seq (the last
// one repeats) and counts the requests.
func statusServer(t *testing.T, seq ...int) (*httptest.Server, *int32) {
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(atomic.AddInt32(&n, 1)) - 1
		if i >= len(seq) {
			i = len(seq) - 1
		}
		status := seq[i]
		if status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "1")
		}
		w.WriteHeader(status)
		if status >= 400 {
			_, _ = w.Write([]byte(`{"error":"nope","code":"x_code"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func TestClientRetriesRateLimitForAnyMethod(t *testing.T) {
	srv, n := statusServer(t, 429, 429, 201)
	var out struct{ OK bool }
	if err := testClient(srv.URL).do(context.Background(), "POST", "/x", map[string]int{"a": 1}, &out); err != nil {
		t.Fatalf("do: %v", err)
	}
	if !out.OK || *n != 3 {
		t.Fatalf("ok=%v requests=%d, want ok after 3", out.OK, *n)
	}
}

func TestClientRetriesServerErrorsOnlyWhenIdempotent(t *testing.T) {
	srv, n := statusServer(t, 503, 200)
	if err := testClient(srv.URL).do(context.Background(), "GET", "/x", nil, nil); err != nil {
		t.Fatalf("GET: %v", err)
	}
	if *n != 2 {
		t.Fatalf("GET requests=%d, want 2", *n)
	}

	srv, n = statusServer(t, 503, 200)
	err := testClient(srv.URL).do(context.Background(), "POST", "/x", nil, nil)
	if err == nil || *n != 1 {
		t.Fatalf("POST err=%v requests=%d, want a 503 error after 1 request (a retry could create twice)", err, *n)
	}
}

func TestClientGivesUpAfterMaxAttempts(t *testing.T) {
	srv, n := statusServer(t, 429)
	err := testClient(srv.URL).do(context.Background(), "GET", "/x", nil, nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 429 {
		t.Fatalf("err=%v, want APIError 429", err)
	}
	if *n != 4 {
		t.Fatalf("requests=%d, want 4", *n)
	}
}

func TestClientErrorsCarryStatusAndCode(t *testing.T) {
	srv, _ := statusServer(t, 404)
	err := testClient(srv.URL).do(context.Background(), "GET", "/x", nil, nil)
	if !IsNotFound(err) {
		t.Fatalf("IsNotFound(%v) = false", err)
	}
	if got, want := err.Error(), "poststack api 404 (x_code): nope"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}

	srv, _ = statusServer(t, 400)
	if err := testClient(srv.URL).do(context.Background(), "GET", "/x", nil, nil); IsNotFound(err) {
		t.Fatalf("IsNotFound(400) = true")
	}
}

func TestClientStopsWaitingWhenContextEnds(t *testing.T) {
	srv, n := statusServer(t, 429)
	c := testClient(srv.URL)
	c.maxBackoff = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := c.do(ctx, "GET", "/x", nil, nil); err == nil {
		t.Fatal("want an error")
	}
	if time.Since(start) > 5*time.Second || *n != 1 {
		t.Fatalf("took %v with %d requests; the retry wait ignored the context", time.Since(start), *n)
	}
}

func TestClientSendsHeaders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != "terraform-provider-poststack/1.2.3" {
			t.Errorf("User-Agent = %q", got)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sk_test_x" {
			t.Errorf("Authorization = %q", got)
		}
		if r.Method == "GET" && r.Header.Get("Content-Type") != "" {
			t.Errorf("GET sent a Content-Type")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	if err := testClient(srv.URL+"/").do(context.Background(), "GET", "/x", nil, nil); err != nil {
		t.Fatal(err)
	}
}
