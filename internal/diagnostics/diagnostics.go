// Package diagnostics executes connectivity probes (PRD §16):
//
//   - RequestTest — simulate an inbound data-plane request (path match →
//     rewrite → transport), the Diagnostics console use case.
//   - RouteTest   — probe a named route end-to-end (Routes page "Test").
//   - TransportTest — probe an absolute URL through a named transport
//     (Transports page "Test").
//
// Each probe uses the real pipeline pieces (route table rewrite, transport
// pool RoundTripper) with a bounded overall timeout, no redirect following,
// and at most 64 KiB of the response body read and discarded. Bodies and
// authentication header values are never logged or persisted. Diagnostics may
// return the caller's outbound body for inspection; proxy URLs are redacted.
package diagnostics

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/kites262/piperouter/internal/config"
	"github.com/kites262/piperouter/internal/router"
	"github.com/kites262/piperouter/internal/runtime"
	"github.com/kites262/piperouter/internal/transport"
)

// Timeout bounds one whole probe: connect, TLS handshake, response
// headers and body drain (PRD §16).
const Timeout = 15 * time.Second

// maxBodyRead caps how much response body a probe drains before closing.
const maxBodyRead int64 = 64 << 10

// Error stages reported in Result.ErrorStage.
const (
	StageResolve  = "resolve"  // probe request could not be built (route/transport/path/method)
	StageConnect  = "connect"  // DNS, TCP dial or proxy CONNECT failed
	StageTLS      = "tls"      // TLS handshake with the target failed
	StageResponse = "response" // connected, but no usable HTTP response arrived
)

// RequestTest asks for a probe of a full inbound request path and inbound
// Host (`listen`), matched against the live route table exactly like the data
// plane (host-first, longest-prefix, wildcard "*" fallback). Listen is
// required ("*" probes wildcard matching; otherwise a host[:port] value).
// Path must be empty or start with "/"; empty is treated as "/". Method
// defaults to GET; only GET, HEAD and POST are allowed.
type RequestTest struct {
	Listen  string            `json:"listen"`
	Path    string            `json:"path"`
	Method  string            `json:"method"`
	Body    string            `json:"body,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// RouteTest asks for a probe of a configured route by name. Path is an
// extra path appended below the route prefix ("" or starting with "/");
// the synthetic request path prefix+path then runs through the real rewrite.
// Method defaults to GET; only GET, HEAD and POST are allowed. Probes
// never carry a request body (PRD §16.1).
type RouteTest struct {
	Route  string `json:"route"`
	Path   string `json:"path"`
	Method string `json:"method"`
}

// TransportTest asks for a probe of an absolute http/https URL through a
// named transport; "direct" addresses the built-in transport (PRD §16.2).
type TransportTest struct {
	Transport string `json:"transport"`
	URL       string `json:"url"`
	Method    string `json:"method"`
}

// Result is the outcome of one probe. Receiving an upstream HTTP
// response of any status — explicitly including 401, 403 and 404 —
// means the network link works, so OK is true (PRD §16.1).
type Result struct {
	OK               bool    `json:"ok"`
	Route            string  `json:"route"`            // matched/named route; empty when N/A
	Listen           string  `json:"listen,omitempty"` // computed inbound listen used for matching
	TargetURL        string  `json:"target_url"`
	Transport        string  `json:"transport"`
	Status           int     `json:"status"`      // 0 if no HTTP response
	ErrorStage       string  `json:"error_stage"` // ""|"resolve"|"connect"|"tls"|"response"
	Error            string  `json:"error"`       // sanitized message, "" on success
	HeaderDurationMs float64 `json:"header_duration_ms"`
	TotalDurationMs  float64 `json:"total_duration_ms"`
	RequestBody      *string `json:"request_body,omitempty"`
	BodyChanged      bool    `json:"body_changed,omitempty"`
}

// AllowedMethod reports whether m may be used for a probe: empty
// (defaults to GET), GET, HEAD or POST, case-insensitive.
func AllowedMethod(m string) bool {
	_, ok := normalizeMethod(m)
	return ok
}

func normalizeMethod(m string) (string, bool) {
	switch strings.ToUpper(strings.TrimSpace(m)) {
	case "", http.MethodGet:
		return http.MethodGet, true
	case http.MethodHead:
		return http.MethodHead, true
	case http.MethodPost:
		return http.MethodPost, true
	default:
		return "", false
	}
}

// TestRequest probes as if a client hit the data plane: Match on the
// request path (escaped, segment-boundary longest-prefix), then rewrite
// and forward through the matched route's transport. A path that matches
// no enabled route is a resolve-stage failure.
func TestRequest(ctx context.Context, snap *runtime.Snapshot, t RequestTest) Result {
	method, ok := normalizeMethod(t.Method)
	if !ok {
		return resolveFailure("", "", "", fmt.Sprintf("unsupported method %q (allowed: GET, HEAD, POST)", t.Method))
	}
	if snap == nil || snap.Table == nil || snap.Pool == nil {
		return resolveFailure("", "", "", "no active configuration")
	}

	reqHost := strings.TrimSpace(t.Listen)
	if reqHost == "" {
		return resolveFailure("", "", "", `listen is required (use "*" or host[:port])`)
	}
	if reqHost == config.ListenAll {
		reqHost = ""
	} else {
		if strings.ContainsAny(reqHost, "/?#@ \t\r\n") || strings.Contains(reqHost, "://") {
			return resolveFailure("", "", "", "listen must be \"*\" or host[:port]")
		}
	}

	path := t.Path
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") {
		return resolveFailure("", "", "", `path must start with "/"`)
	}
	reqURL, err := requestURL(path)
	if err != nil {
		return resolveFailure("", "", "", err.Error())
	}

	route, computedListen := snap.Table.MatchHost(reqHost, reqURL.EscapedPath())
	if route == nil {
		res := resolveFailure("", "", "", "no route matched")
		res.Listen = computedListen
		return res
	}
	if t.Body != "" && method != http.MethodPost {
		res := resolveFailure(route.Name, "", route.TransportName, "a request body requires POST")
		res.Listen = computedListen
		return res
	}
	seenHeaders := make(map[string]bool, len(t.Headers))
	for name, value := range t.Headers {
		if !validHeader(name, value) {
			res := resolveFailure(route.Name, "", route.TransportName, "invalid request header")
			res.Listen = computedListen
			return res
		}
		canonical := http.CanonicalHeaderKey(name)
		if seenHeaders[canonical] {
			res := resolveFailure(route.Name, "", route.TransportName, "duplicate request header")
			res.Listen = computedListen
			return res
		}
		seenHeaders[canonical] = true
		switch http.CanonicalHeaderKey(name) {
		case "Host", "Content-Length", "Transfer-Encoding", "Connection", "Proxy-Connection", "Upgrade", "Trailer", "Te", "Proxy-Authorization", "Proxy-Authenticate":
			res := resolveFailure(route.Name, "", route.TransportName, "protocol-managed headers cannot be set")
			res.Listen = computedListen
			return res
		}
	}
	if t.Body != "" {
		for name, value := range t.Headers {
			if strings.EqualFold(name, "Content-Encoding") && value != "" && !strings.EqualFold(strings.TrimSpace(value), "identity") {
				res := resolveFailure(route.Name, "", route.TransportName, "JSON body must not be content-encoded")
				res.Listen = computedListen
				return res
			}
			if strings.EqualFold(name, "Content-Type") {
				media, _, err := mime.ParseMediaType(value)
				media = strings.ToLower(media)
				if err != nil || !(media == "application/json" || strings.HasPrefix(media, "application/") && strings.HasSuffix(media, "+json")) {
					res := resolveFailure(route.Name, "", route.TransportName, "body requires a JSON content type")
					res.Listen = computedListen
					return res
				}
			}
		}
	}
	res := probeRoute(ctx, snap, route, method, reqURL, t)
	res.Listen = computedListen
	return res
}

func validHeader(name, value string) bool {
	if name == "" {
		return false
	}
	for _, c := range []byte(name) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c))) {
			return false
		}
	}
	for _, c := range []byte(value) {
		if c < 32 && c != '\t' || c == 127 {
			return false
		}
	}
	return true
}

// TestRoute probes a route end-to-end: it resolves the ENABLED route by
// name from the snapshot's table (a disabled or unknown route is a
// resolve-stage failure), builds the synthetic request path
// prefix+Path, rewrites it exactly like the data plane would and sends
// the probe through the route's transport entry.
func TestRoute(ctx context.Context, snap *runtime.Snapshot, t RouteTest) Result {
	method, ok := normalizeMethod(t.Method)
	if !ok {
		return resolveFailure("", "", "", fmt.Sprintf("unsupported method %q (allowed: GET, HEAD, POST)", t.Method))
	}
	if snap == nil || snap.Table == nil || snap.Pool == nil {
		return resolveFailure("", "", "", "no active configuration")
	}

	var route *router.Route
	for _, r := range snap.Table.Routes() {
		if r.Name == t.Route {
			route = r
			break
		}
	}
	if route == nil {
		return resolveFailure("", "", "", "route disabled or not found")
	}

	if t.Path != "" && !strings.HasPrefix(t.Path, "/") {
		return resolveFailure(route.Name, "", route.TransportName, `path must be empty or start with "/"`)
	}
	if route.Exact && t.Path != "" {
		// The data plane would never route prefix+extra to this route, so a
		// probe of it would be a lie about connectivity.
		return resolveFailure(route.Name, "", route.TransportName,
			"route matches its prefix exactly; an appended path never matches")
	}
	// The synthetic request path is prefix+path; the root prefix "/" is
	// trimmed first so it never produces a spurious "//" head.
	syntheticPath := strings.TrimSuffix(route.Prefix, "/") + t.Path
	if syntheticPath == "" {
		syntheticPath = "/"
	}
	reqURL, err := requestURL(syntheticPath)
	if err != nil {
		return resolveFailure(route.Name, "", route.TransportName, err.Error())
	}
	res := probeRoute(ctx, snap, route, method, reqURL)
	res.Listen = route.Listen
	return res
}

// TestTransport probes an absolute http/https URL through the named
// transport entry of the snapshot's pool.
func TestTransport(ctx context.Context, snap *runtime.Snapshot, t TransportTest) Result {
	method, ok := normalizeMethod(t.Method)
	if !ok {
		return resolveFailure("", "", t.Transport, fmt.Sprintf("unsupported method %q (allowed: GET, HEAD, POST)", t.Method))
	}
	if snap == nil || snap.Pool == nil {
		return resolveFailure("", "", t.Transport, "no active configuration")
	}
	entry, found := snap.Pool.Get(t.Transport)
	if !found {
		return resolveFailure("", "", t.Transport, "transport not found")
	}
	u, err := url.Parse(t.URL)
	if err != nil || !u.IsAbs() || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return resolveFailure("", "", t.Transport, "url must be an absolute http or https URL")
	}
	if u.User != nil {
		return resolveFailure("", "", t.Transport, "url must not contain userinfo")
	}
	return probe(ctx, entry, method, u)
}

// requestURL builds a path-only URL from an escaped path string without
// treating a leading "//" as an authority (never url.Parse on the raw path).
func requestURL(escapedPath string) (*url.URL, error) {
	unescaped, err := url.PathUnescape(escapedPath)
	if err != nil {
		return nil, errors.New("path contains an invalid percent escape")
	}
	u := &url.URL{Path: unescaped}
	if unescaped != escapedPath {
		u.RawPath = escapedPath
	}
	return u, nil
}

func probeRoute(ctx context.Context, snap *runtime.Snapshot, route *router.Route, method string, reqURL *url.URL, inputs ...RequestTest) Result {
	if route.IsStatic() {
		return probeStatic(route)
	}
	target := route.Rewrite(reqURL)
	entry, found := snap.Pool.Get(route.TransportName)
	if !found {
		return resolveFailure(route.Name, target.String(), route.TransportName,
			fmt.Sprintf("transport %q not found", route.TransportName))
	}
	input := RequestTest{}
	if len(inputs) > 0 {
		input = inputs[0]
	}
	body := []byte(input.Body)
	if len(body) > 0 && route.Overwrite != nil {
		var err error
		body, err = route.Overwrite.Replace(body)
		if err != nil {
			return resolveFailure(route.Name, target.String(), route.TransportName, "request body could not be processed by Overwrite")
		}
	}
	// Match the ordinary proxy's header behavior for supplied diagnostics headers.
	headers := make(http.Header)
	for name, value := range input.Headers {
		headers.Set(name, value)
	}
	if len(body) > 0 && headers.Get("Content-Type") == "" {
		headers.Set("Content-Type", "application/json")
	}
	if route.StripForwardHeaders {
		for _, name := range []string{"Forwarded", "Via", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
			headers.Del(name)
		}
	}
	changed := !bytes.Equal(body, []byte(input.Body))
	if changed {
		for _, name := range []string{"Content-MD5", "Digest", "Content-Digest", "Repr-Digest"} {
			headers.Del(name)
		}
	}
	res := probe(ctx, entry, method, target, probeInput{body: body, headers: headers})
	res.Route = route.Name
	if input.Body != "" {
		text := string(body)
		res.RequestBody = &text
		res.BodyChanged = changed
	}
	return res
}

// probeStatic checks that the configured file is present and a regular file.
// No HTTP round-trip is performed; TargetURL is the absolute file path.
func probeStatic(route *router.Route) Result {
	res := Result{Route: route.Name, TargetURL: route.File}
	fi, err := os.Stat(route.File)
	if err != nil {
		res.ErrorStage = StageConnect
		if os.IsNotExist(err) {
			res.Error = "static file not found"
		} else {
			res.Error = "static file not accessible"
		}
		return res
	}
	if fi.IsDir() || !fi.Mode().IsRegular() {
		res.ErrorStage = StageResolve
		res.Error = "static target is not a regular file"
		return res
	}
	res.OK = true
	res.Status = http.StatusOK
	return res
}

func resolveFailure(routeName, targetURL, transportName, msg string) Result {
	return Result{
		Route:      routeName,
		TargetURL:  targetURL,
		Transport:  transportName,
		ErrorStage: StageResolve,
		Error:      msg,
	}
}

// traceState collects httptrace signals for error-stage attribution.
// Callbacks may fire on transport-internal goroutines, hence the mutex.
type traceState struct {
	mu         sync.Mutex
	gotConn    bool // a connection (new or pooled) was obtained
	tlsStarted bool
	tlsDone    bool // TLS handshake completed successfully
	firstByte  time.Time
}

func (s *traceState) update(fn func(*traceState)) {
	s.mu.Lock()
	fn(s)
	s.mu.Unlock()
}

// stage attributes a RoundTrip error to the phase it happened in.
func (s *traceState) stage() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.tlsStarted && !s.tlsDone:
		return StageTLS
	case !s.gotConn:
		return StageConnect
	default:
		return StageResponse
	}
}

func (s *traceState) firstByteTime() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.firstByte
}

type probeInput struct {
	body    []byte
	headers http.Header
}

// probe sends a request through entry without following redirects, and drains
// at most maxBodyRead of the response. Request bodies are never logged.
func probe(ctx context.Context, entry *transport.Entry, method string, target *url.URL, inputs ...probeInput) Result {
	res := Result{TargetURL: target.String(), Transport: entry.Name}

	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()

	st := &traceState{}
	trace := &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) {
			st.update(func(s *traceState) { s.gotConn = true })
		},
		TLSHandshakeStart: func() {
			st.update(func(s *traceState) { s.tlsStarted = true })
		},
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			if err == nil {
				st.update(func(s *traceState) { s.tlsDone = true })
			}
		},
		GotFirstResponseByte: func() {
			now := time.Now()
			st.update(func(s *traceState) { s.firstByte = now })
		},
	}

	var body io.Reader
	if len(inputs) > 0 && len(inputs[0].body) > 0 {
		body = bytes.NewReader(inputs[0].body)
	}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), method, target.String(), body)
	if err != nil {
		res.ErrorStage = StageResolve
		res.Error = "failed to build probe request"
		return res
	}
	if len(inputs) > 0 {
		req.Header = inputs[0].headers
	}
	req.GetBody = nil

	client := &http.Client{
		Transport: entry.RoundTripper,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse // report redirects, never follow them
		},
	}

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		res.TotalDurationMs = msSince(start)
		res.ErrorStage = st.stage()
		res.Error = sanitizeError(err, entry.ProxyURL)
		return res
	}
	defer resp.Body.Close()

	headerAt := st.firstByteTime()
	if headerAt.IsZero() {
		headerAt = time.Now()
	}
	res.HeaderDurationMs = float64(headerAt.Sub(start)) / float64(time.Millisecond)
	res.Status = resp.StatusCode

	// Drain a bounded slice of the body so the connection can be reused;
	// the content itself is never stored or logged (PRD §16.2). A body
	// read error does not flip OK: the HTTP link was established.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBodyRead))
	res.TotalDurationMs = msSince(start)
	res.OK = true
	return res
}

func msSince(t time.Time) float64 {
	return float64(time.Since(t)) / float64(time.Millisecond)
}

// sanitizeError renders err for the client without ever exposing the
// proxy URL (credentials/topology, §23.12); the target URL is already
// part of the result.
func sanitizeError(err error, proxyURL string) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "probe timed out"
	}
	if errors.Is(err, context.Canceled) {
		return "probe canceled"
	}
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		err = ue.Err // drop the "METHOD url:" wrapper
	}
	msg := err.Error()
	if proxyURL != "" {
		msg = strings.ReplaceAll(msg, proxyURL, "[proxy]")
		if u, perr := url.Parse(proxyURL); perr == nil && u.Host != "" {
			msg = strings.ReplaceAll(msg, u.Host, "[proxy]")
		}
	}
	const maxLen = 200
	if len(msg) > maxLen {
		msg = msg[:maxLen]
	}
	return msg
}
