// Package client talks to the SVMM REST API (/api/v1) with a bearer token.
package client

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"sort"
	"strings"
	"time"
)

// Config is where the server is and how to prove who we are.
type Config struct {
	Server    string // https://host:port, from SVMM_SERVER
	Token     string // from SVMM_TOKEN
	TokenFile string // read when Token is empty, from SVMM_TOKEN_FILE
	CAFile    string // PEM bundle for a server certificate from a private CA, from SVMM_CA
}

// Client sends requests to one SVMM server.
type Client struct {
	base  *url.URL
	token string
	http  *http.Client
	ctx   context.Context // bounds every request; nil means no bound
}

// WithContext returns a client whose requests all end with ctx.
func (c *Client) WithContext(ctx context.Context) *Client {
	bound := *c
	bound.ctx = ctx
	return &bound
}

func (c *Client) context() context.Context {
	if c.ctx == nil {
		return context.Background()
	}
	return c.ctx
}

// maxBody is the largest answer read; a bigger one is an error rather than cut short.
const maxBody = 64 << 20

// APIError is an answer of 300 or more, with the server's own code, message and, for a 422, the
// fields it refused, when it sent them.
type APIError struct {
	Status  int
	Code    string
	Message string
	Fields  map[string]any
}

func (e *APIError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = http.StatusText(e.Status)
	}
	if len(e.Fields) > 0 {
		names := make([]string, 0, len(e.Fields))
		for k := range e.Fields {
			names = append(names, k)
		}
		sort.Strings(names)
		parts := make([]string, 0, len(names))
		for _, k := range names {
			parts = append(parts, fmt.Sprintf("%s %s", k, fieldText(e.Fields[k])))
		}
		msg += " (" + strings.Join(parts, "; ") + ")"
	}
	if e.Code != "" {
		return fmt.Sprintf("%d %s: %s", e.Status, e.Code, msg)
	}
	return fmt.Sprintf("%d: %s", e.Status, msg)
}

// fieldText prints one refused field: a string as it is, a list joined, anything else as JSON.
func fieldText(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		parts := make([]string, 0, len(t))
		for _, x := range t {
			parts = append(parts, fieldText(x))
		}
		return strings.Join(parts, ", ")
	default:
		b, _ := json.Marshal(t)
		return string(b)
	}
}

// ConfigError is a configuration that cannot work (no server, no token, an unreadable file),
// told apart from a usage mistake and from a failed request.
type ConfigError struct{ Err error }

func (e *ConfigError) Error() string { return e.Err.Error() }
func (e *ConfigError) Unwrap() error { return e.Err }

// New checks cfg and builds a client. Only https is accepted: the token must never travel in clear.
func New(cfg Config) (*Client, error) {
	c, err := build(cfg)
	if err != nil {
		return nil, &ConfigError{Err: err}
	}
	return c, nil
}

func build(cfg Config) (*Client, error) {
	if cfg.Server == "" {
		return nil, errors.New("no server: set SVMM_SERVER, for example https://svmm.example.com:4443")
	}
	u, err := url.Parse(cfg.Server)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("SVMM_SERVER %q is not a URL", cfg.Server)
	}
	if u.Scheme != "https" {
		return nil, fmt.Errorf("SVMM_SERVER must use https, not %q", u.Scheme)
	}
	if u.User != nil {
		return nil, errors.New("SVMM_SERVER must not carry credentials; use SVMM_TOKEN")
	}
	token := cfg.Token
	if token == "" && cfg.TokenFile != "" {
		b, err := os.ReadFile(cfg.TokenFile)
		if err != nil {
			return nil, fmt.Errorf("token file: %w", err)
		}
		token = strings.TrimSpace(string(b))
	}
	if token == "" {
		return nil, errors.New("no token: set SVMM_TOKEN or SVMM_TOKEN_FILE")
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("CA file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("CA file %s holds no PEM certificate", cfg.CAFile)
		}
		tlsCfg.RootCAs = pool
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/v1"
	return &Client{
		base:  u,
		token: token,
		http: &http.Client{
			Timeout:   60 * time.Second,
			Transport: &http.Transport{TLSClientConfig: tlsCfg, Proxy: http.ProxyFromEnvironment},
			// A redirect could send the bearer token to another host: refuse every one.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// CheckPath accepts an API path such as /vms or /commands/ID?x=1, relative to /api/v1. The path
// is taken as already escaped (a segment escaped with url.PathEscape, or %20 typed by hand), and
// is checked both as written and unescaped, so %2e%2e cannot climb out of /api/v1 either.
func CheckPath(p string) error {
	raw, _, _ := strings.Cut(p, "?")
	plain, err := url.PathUnescape(raw)
	if err != nil {
		return fmt.Errorf("API path %q is not correctly escaped", p)
	}
	for _, s := range []string{raw, plain} {
		if !strings.HasPrefix(s, "/") || strings.Contains(s, "//") || strings.Contains(s, "\\") {
			return fmt.Errorf("API path %q must start with / and be relative to /api/v1", p)
		}
		if path.Clean(s) != strings.TrimSuffix(s, "/") && s != "/" {
			return fmt.Errorf("API path %q must not contain . or .. segments", p)
		}
	}
	return nil
}

// Do sends one request and returns the answer body. A JSON body is sent when body is not nil.
// Answers of 300 or more come back as *APIError; redirects are never followed. p is an escaped
// path (see CheckPath): it is sent as written, not escaped a second time.
func (c *Client) Do(method, p string, body []byte) ([]byte, error) {
	return c.do(c.context(), method, p, body, nil)
}

// DoContext is Do that also ends with ctx, for a caller with its own deadline.
func (c *Client) DoContext(ctx context.Context, method, p string, body []byte) ([]byte, error) {
	bound := c.context()
	// AfterFunc alone would let a request start after the end of bound.
	if err := bound.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(bound, cancel)()
	return c.do(ctx, method, p, body, nil)
}

// DoHeader is Do with extra request headers, such as If-Match. They cannot replace
// Authorization, Accept or Content-Type.
func (c *Client) DoHeader(method, p string, body []byte, header http.Header) ([]byte, error) {
	return c.do(c.context(), method, p, body, header)
}

func (c *Client) do(ctx context.Context, method, p string, body []byte, header http.Header) ([]byte, error) {
	if err := CheckPath(p); err != nil {
		return nil, err
	}
	raw, query, _ := strings.Cut(p, "?")
	plain, _ := url.PathUnescape(raw) // CheckPath has checked it
	u := *c.base
	u.RawPath = c.base.EscapedPath() + raw
	u.Path += plain
	u.RawQuery = query
	var rd io.Reader
	if body != nil {
		if !json.Valid(body) {
			return nil, errors.New("the request body is not valid JSON")
		}
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[http.CanonicalHeaderKey(k)] = v
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(out) > maxBody {
		return nil, fmt.Errorf("the answer is larger than %d MiB", maxBody>>20)
	}
	if resp.StatusCode >= 300 {
		apiErr := &APIError{Status: resp.StatusCode}
		var e struct {
			Error struct {
				Code, Message string
				Fields        map[string]any
			} `json:"error"`
		}
		if json.Unmarshal(out, &e) == nil {
			apiErr.Code, apiErr.Message, apiErr.Fields = e.Error.Code, e.Error.Message, e.Error.Fields
		}
		if resp.StatusCode < 400 {
			apiErr.Message = "the server answered with a redirect, which svmmctl does not follow"
		}
		return out, apiErr
	}
	return out, nil
}
