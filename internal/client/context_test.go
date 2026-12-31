package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestWithContextBoundsEveryRequest(t *testing.T) {
	arrived, release := make(chan struct{}, 1), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		select {
		case arrived <- struct{}{}:
			<-release
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)
	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{base: base, http: srv.Client()}

	for name, request := range map[string]func(*Client, context.Context) error{
		"Do":        func(c *Client, _ context.Context) error { _, err := c.Do("GET", "/x", nil); return err },
		"DoHeader":  func(c *Client, _ context.Context) error { _, err := c.DoHeader("GET", "/x", nil, nil); return err },
		"DoContext": func(c *Client, ctx context.Context) error { _, err := c.DoContext(ctx, "GET", "/x", nil); return err },
	} {
		bound, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- request(c.WithContext(bound), context.Background()) }()
		<-arrived
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("%s: %v", name, err)
			}
		case <-time.After(3 * time.Second):
			t.Errorf("%s goes on after the context of the client ended", name)
		}
	}

	// Once it has ended, nothing is sent at all.
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	for range 300 {
		if _, err := c.WithContext(ended).DoContext(context.Background(), "GET", "/x", nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("after the end: %v", err)
		}
	}
	if len(arrived) != 0 {
		t.Error("a request was sent after the context of the client ended")
	}

	// The context of the call still counts on a client with one of its own.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := c.WithContext(context.Background()).DoContext(ctx, "GET", "/x", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the deadline of the call: %v", err)
	}
}
