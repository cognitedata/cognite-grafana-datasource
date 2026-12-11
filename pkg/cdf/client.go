package cdf

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/build/buildinfo"
)

const maxResponseBytes = 32 << 20

type Client struct {
	http     *http.Client
	base     *url.URL
	settings Settings
	secret   string
	version  string
	tokenMu  chan struct{}
	token    string
	expires  time.Time
	slots    chan struct{}
}

type Error struct {
	Status    int
	Message   string
	RequestID string
}

func (e *Error) Error() string { return e.Message }

func NewClient(s Settings, secret string, transport *http.Client) (*Client, error) {
	if transport == nil {
		return nil, errors.New("CDF HTTP client is required")
	}
	s, err := s.normalized()
	if err != nil {
		return nil, err
	}
	base, err := hostURL(s.APIHost)
	if err != nil {
		return nil, err
	}
	if s.ClientCredentials && !s.PassThrough && secret == "" {
		return nil, errors.New("OAuth client secret is required")
	}
	copyClient := *transport
	if copyClient.Timeout == 0 {
		copyClient.Timeout = 60 * time.Second
	}
	copyClient.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	version := "dev"
	if info, err := buildinfo.GetBuildInfo.GetInfo(); err == nil && info.Version != "" {
		version = info.Version
	}
	return &Client{
		http: &copyClient, base: base, settings: s, secret: secret, version: version,
		tokenMu: make(chan struct{}, 1),
		slots:   make(chan struct{}, 8),
	}, nil
}

func (c *Client) Close() { c.http.CloseIdleConnections() }

// Keep the per-attempt deadline visible through body decoding. On timeout a
// transport may close a stalled body with EOF instead of returning a timeout error.
func (c *Client) doAndRead(req *http.Request, limit int64) (*http.Response, []byte, error) {
	ctx, cancel := context.WithTimeout(req.Context(), c.http.Timeout)
	defer cancel()
	res, err := c.http.Do(req.WithContext(ctx))
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, err
	}
	body, err := readResponse(res, limit)
	if ctx.Err() != nil {
		return res, nil, ctx.Err()
	}
	return res, body, err
}

// A forwarded identity is supplied per operation, never stored on the instance.
func (c *Client) usesClientCredentials() bool {
	return c.settings.ClientCredentials && !c.settings.PassThrough
}

// CacheKey scopes data to the authorization identity used by this client.
// Each data source instance owns its cache, including its service-principal entries.
func (c *Client) CacheKey(forwarded, resource string, parts ...string) string {
	identity := strings.TrimSpace(forwarded)
	if c.usesClientCredentials() {
		identity = ""
	}
	return CacheKey(identity, resource, parts...)
}

func (c *Client) authorization(ctx context.Context, forwarded string) (string, error) {
	if !c.usesClientCredentials() {
		forwarded = strings.TrimSpace(forwarded)
		if forwarded == "" {
			return "", &Error{Status: 401, Message: "Forwarded OAuth identity is missing. Sign in with OAuth; unattended queries require a client-credentials data source."}
		}
		return forwarded, nil
	}
	select {
	case c.tokenMu <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-c.tokenMu }()
	if c.token != "" && time.Now().Add(30*time.Second).Before(c.expires) {
		return "Bearer " + c.token, nil
	}
	values := url.Values{"grant_type": {"client_credentials"}, "client_id": {c.settings.ClientID}, "client_secret": {c.secret}}
	if scope := strings.TrimSpace(c.settings.Scope); scope != "" {
		values.Set("scope", scope)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.settings.TokenURL, strings.NewReader(values.Encode()))
	if err != nil {
		return "", errors.New("Invalid OAuth token URL")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept-Encoding", "gzip")
	res, data, err := c.doAndRead(req, 1<<20)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return "", context.DeadlineExceeded
		}
		if res != nil {
			return "", &Error{Status: http.StatusBadGateway, Message: "Could not decode OAuth response"}
		}
		return "", &Error{Status: http.StatusBadGateway, Message: "OAuth token request failed"}
	}
	if res.StatusCode != http.StatusOK {
		return "", &Error{Status: res.StatusCode, Message: fmt.Sprintf("OAuth token request failed (HTTP %d)", res.StatusCode)}
	}
	var token struct {
		AccessToken string      `json:"access_token"`
		ExpiresIn   json.Number `json:"expires_in"`
	}
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(&token); err != nil || token.AccessToken == "" {
		return "", &Error{Status: http.StatusBadGateway, Message: "OAuth server returned an invalid token response"}
	}
	var seconds int64
	if token.ExpiresIn != "" {
		seconds, err = token.ExpiresIn.Int64()
		if err != nil {
			return "", &Error{Status: http.StatusBadGateway, Message: "OAuth server returned an invalid token lifetime"}
		}
	}
	if seconds <= 0 {
		seconds = 60
	}
	c.token, c.expires = token.AccessToken, time.Now().Add(time.Duration(seconds)*time.Second)
	return "Bearer " + c.token, nil
}

func (c *Client) invalidate(ctx context.Context, auth string) {
	select {
	case c.tokenMu <- struct{}{}:
	case <-ctx.Done():
		return
	}
	defer func() { <-c.tokenMu }()
	if auth == "Bearer "+c.token {
		c.token = ""
	}
}

// Do only performs read operations selected by a query executor or resource handler.
// The path is relative to the configured project; caller input cannot change host.
func (c *Client) Do(ctx context.Context, forwarded, method, path string, query url.Values, body any, output any) error {
	if !strings.HasPrefix(path, "/") {
		return errors.New("Invalid CDF operation path")
	}
	return c.request(ctx, forwarded, method, "/api/v1/projects/"+url.PathEscape(*c.settings.Project)+path, query, body, output)
}

func (c *Client) Inspect(ctx context.Context, forwarded string, output any) error {
	return c.request(ctx, forwarded, http.MethodGet, "/api/v1/token/inspect", nil, nil, output)
}

func (c *Client) request(ctx context.Context, forwarded, method, path string, query url.Values, body any, output any) error {
	ref, err := url.Parse(path)
	if err != nil || !strings.HasPrefix(path, "/api/v1/") || ref.IsAbs() || ref.Host != "" || ref.ForceQuery || ref.RawQuery != "" || ref.Fragment != "" {
		return errors.New("Invalid CDF operation path")
	}
	for _, segment := range strings.Split(ref.Path, "/") {
		if segment == "." || segment == ".." {
			return errors.New("Invalid CDF operation path")
		}
	}
	target := c.base.ResolveReference(ref)
	target.RawQuery = query.Encode()
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	var payload []byte
	if body != nil {
		payload, err = json.Marshal(body)
		if err != nil {
			return errors.New("Could not encode CDF request")
		}
	}
	datapoints, wantsProtobuf := output.(*DatapointsResponse)
	var selection aggregateSelection
	if wantsProtobuf && len(payload) > 0 {
		if err := json.Unmarshal(payload, &selection); err != nil {
			return errors.New("Invalid datapoint request")
		}
	}
	payload, compressed, err := compressRequest(payload)
	if err != nil {
		return errors.New("Could not compress CDF request")
	}
	refreshed := false
	for attempt := 0; attempt < 4; attempt++ {
		auth, err := c.authorization(ctx, forwarded)
		if err != nil {
			return err
		}
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, target.String(), reader)
		if err != nil {
			return errors.New("Could not construct CDF request")
		}
		req.Header.Set("Authorization", auth)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if wantsProtobuf {
			req.Header.Set("Accept", "application/protobuf")
		} else {
			req.Header.Set("Accept", "application/json")
		}
		req.Header.Set("Accept-Encoding", "gzip")
		if compressed {
			req.Header.Set("Content-Encoding", "gzip")
		}
		req.Header.Set("x-cdp-sdk", "CogniteGrafanaDatasource:"+c.version)
		// Keep backend traffic distinct from the existing frontend proxy routes.
		req.Header.Set("x-cdp-app", "Cognite Grafana Datasource (Go)")
		res, data, err := c.doAndRead(req, maxResponseBytes)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, context.DeadlineExceeded) {
				return context.DeadlineExceeded
			}
			if res != nil {
				return &Error{Status: http.StatusBadGateway, Message: err.Error()}
			}
			return &Error{Status: http.StatusBadGateway, Message: "CDF request failed; check cluster connectivity and TLS configuration"}
		}
		if res.StatusCode >= 200 && res.StatusCode < 300 {
			if output == nil {
				return nil
			}
			if wantsProtobuf {
				if err := datapoints.decode(data, res.Header.Get("Content-Type"), selection); err != nil {
					return &Error{Status: http.StatusBadGateway, Message: err.Error()}
				}
				return nil
			}
			decoder := json.NewDecoder(bytes.NewReader(data))
			decoder.UseNumber()
			if err := decoder.Decode(output); err != nil {
				return &Error{Status: http.StatusBadGateway, Message: "CDF returned an invalid JSON response"}
			}
			return nil
		}
		if res.StatusCode == 401 && c.usesClientCredentials() && !refreshed && attempt < 3 {
			c.invalidate(ctx, auth)
			refreshed = true
			continue
		}
		transient := res.StatusCode == 429 || res.StatusCode == 502 || res.StatusCode == 503 || res.StatusCode == 504
		if transient && attempt < 3 {
			delay := time.Duration(200*(1<<attempt)+rand.IntN(100)) * time.Millisecond
			if seconds, e := strconv.Atoi(res.Header.Get("Retry-After")); e == nil && seconds > 0 {
				if seconds > 30 {
					return &Error{Status: res.StatusCode, RequestID: res.Header.Get("x-request-id"), Message: "CDF requested a retry beyond this query's retry budget"}
				}
				delay = time.Duration(seconds) * time.Second
			} else if at, e := http.ParseTime(res.Header.Get("Retry-After")); e == nil && time.Until(at) > delay {
				delay = time.Until(at)
			}
			if delay > 30*time.Second {
				return &Error{Status: res.StatusCode, RequestID: res.Header.Get("x-request-id"), Message: "CDF requested a retry beyond this query's retry budget"}
			}
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
			continue
		}
		var envelope struct {
			Error struct {
				Message string            `json:"message"`
				Missing []json.RawMessage `json:"missing"`
			} `json:"error"`
		}
		_ = json.Unmarshal(data, &envelope)
		message := envelope.Error.Message
		if message == "" {
			message = fmt.Sprintf("CDF request failed (HTTP %d)", res.StatusCode)
		}
		if len(envelope.Error.Missing) > 0 {
			var items []string
			for _, item := range envelope.Error.Missing {
				var compact bytes.Buffer
				if json.Compact(&compact, item) == nil {
					items = append(items, compact.String())
				}
			}
			message += " Missing: " + strings.Join(items, ", ")
		}
		secrets := []string{auth, c.secret}
		if fields := strings.Fields(auth); len(fields) == 2 {
			secrets = append(secrets, fields[1])
		}
		for _, sensitive := range secrets {
			if sensitive != "" {
				message = strings.ReplaceAll(message, sensitive, "[redacted]")
			}
		}
		return &Error{Status: res.StatusCode, Message: message, RequestID: res.Header.Get("x-request-id")}
	}
	return errors.New("CDF retry budget exhausted")
}
