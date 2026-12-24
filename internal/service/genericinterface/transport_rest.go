package genericinterface

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/webhook"
)

const (
	maxGIResponseBodyBytes = 10 << 20 // 10 MiB
	maxGIErrorPreviewBytes = 512
)

// parseGITimeout parses a configured Timeout: a bare number means seconds
// ("30" -> 30s), anything else is parsed as-is ("30s", "500ms"). The old
// code always appended "s", turning "30s" into the invalid "30ss".
func parseGITimeout(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	if _, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
		return time.ParseDuration(strings.TrimSpace(s) + "s")
	}
	return time.ParseDuration(strings.TrimSpace(s))
}

// readBoundedBody reads at most maxGIResponseBodyBytes and errors when the
// body exceeds it, reading one byte past the limit so an oversized body
// fails instead of being silently truncated.
func readBoundedBody(resp *http.Response) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxGIResponseBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}
	if int64(len(data)) > maxGIResponseBodyBytes {
		return nil, fmt.Errorf("response body exceeds the %d MiB limit", maxGIResponseBodyBytes>>20)
	}
	return data, nil
}

// applyTimeout derives a request-scoped timeout context from config.Timeout.
// An invalid value is an error, not a silently dropped timeout.
func applyTimeout(ctx context.Context, req *http.Request, timeout string) (*http.Request, context.CancelFunc, error) {
	if strings.TrimSpace(timeout) == "" {
		return req, nil, nil
	}
	d, err := parseGITimeout(timeout)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid timeout %q: %w", timeout, err)
	}
	if d <= 0 {
		return req, nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	return req.WithContext(ctx), cancel, nil
}

// RESTTransport implements the Transport interface for HTTP REST APIs.
type RESTTransport struct {
	client *http.Client
}

// NewRESTTransport creates a new REST transport using the SSRF-guarded HTTP client.
func NewRESTTransport() *RESTTransport {
	return &RESTTransport{
		client: webhook.NewHTTPClient(30 * time.Second),
	}
}

// Type returns the transport type.
func (t *RESTTransport) Type() string {
	return "HTTP::REST"
}

// Execute performs an HTTP request to the remote REST API.
func (t *RESTTransport) Execute(ctx context.Context, config models.TransportHTTPConfig, request *Request) (*Response, error) {
	// Build URL
	baseURL := strings.TrimSuffix(config.Host, "/")
	path := t.buildPath(config, request)
	fullURL := baseURL + path

	// Determine HTTP method
	method := t.determineMethod(config, request)

	// Build request body
	var body io.Reader
	var bodyBytes []byte
	if method == "POST" || method == "PUT" || method == "PATCH" {
		var err error
		bodyBytes, err = json.Marshal(request.Data)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal request body: %w", err)
		}
		body = bytes.NewReader(bodyBytes)
	} else if len(request.Data) > 0 {
		// For GET/DELETE, add data as query parameters
		u, err := url.Parse(fullURL)
		if err != nil {
			return nil, fmt.Errorf("failed to parse URL: %w", err)
		}
		q := u.Query()
		for k, v := range request.Data {
			q.Set(k, fmt.Sprintf("%v", v))
		}
		u.RawQuery = q.Encode()
		fullURL = u.String()
	}

	// Create HTTP request
	req, err := http.NewRequestWithContext(ctx, method, fullURL, body)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	// Set headers
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	// Add additional headers from config
	for k, v := range config.AdditionalHeaders {
		req.Header.Set(k, v)
	}

	// Apply authentication
	if err := t.applyAuth(req, config.Authentication); err != nil {
		return nil, fmt.Errorf("failed to apply authentication: %w", err)
	}

	// Apply per-request timeout via context without mutating shared t.client.
	var cancel context.CancelFunc
	req, cancel, err = applyTimeout(ctx, req, config.Timeout)
	if err != nil {
		return nil, err
	}
	if cancel != nil {
		defer cancel()
	}

	// Execute request
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	// Read bounded response body
	respBody, err := readBoundedBody(resp)
	if err != nil {
		return nil, err
	}

	// Build response
	response := &Response{
		StatusCode: resp.StatusCode,
		RawData:    respBody,
		Headers:    make(map[string]string),
		Success:    resp.StatusCode >= 200 && resp.StatusCode < 300,
	}

	// Copy response headers
	for k := range resp.Header {
		response.Headers[k] = resp.Header.Get(k)
	}

	// Parse JSON response if possible
	if len(respBody) > 0 {
		contentType := resp.Header.Get("Content-Type")
		if strings.Contains(contentType, "application/json") {
			var data map[string]interface{}
			if err := json.Unmarshal(respBody, &data); err == nil {
				response.Data = data
			} else {
				// Try parsing as array
				var arrayData []interface{}
				if err := json.Unmarshal(respBody, &arrayData); err == nil {
					response.Data = map[string]interface{}{"items": arrayData}
				}
			}
		}
	}

	if !response.Success {
		preview := string(respBody)
		if len(preview) > maxGIErrorPreviewBytes {
			preview = preview[:maxGIErrorPreviewBytes] + "...(truncated)"
		}
		response.Error = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, preview)
	}

	return response, nil
}

// buildPath constructs the request path.
func (t *RESTTransport) buildPath(config models.TransportHTTPConfig, request *Request) string {
	// If request has explicit path, use it
	if request.Path != "" {
		return t.substitutePlaceholders(request.Path, request.Data)
	}

	// Look up controller mapping for the operation
	if config.InvokerControllerMapping != nil {
		if mapping, ok := config.InvokerControllerMapping[request.Operation]; ok {
			return t.substitutePlaceholders(mapping.Controller, request.Data)
		}
	}

	// Default to operation name as path
	return "/" + request.Operation
}

// substitutePlaceholders replaces :param placeholders in the path with actual values.
func (t *RESTTransport) substitutePlaceholders(path string, data map[string]interface{}) string {
	// Match :paramName patterns
	re := regexp.MustCompile(`:(\w+)`)
	result := re.ReplaceAllStringFunc(path, func(match string) string {
		paramName := strings.TrimPrefix(match, ":")
		if val, ok := data[paramName]; ok {
			return url.PathEscape(fmt.Sprintf("%v", val))
		}
		return match
	})
	return result
}

// determineMethod determines the HTTP method to use.
func (t *RESTTransport) determineMethod(config models.TransportHTTPConfig, request *Request) string {
	// If request has explicit method, use it
	if request.Method != "" {
		return strings.ToUpper(request.Method)
	}

	// Look up method from controller mapping
	if config.InvokerControllerMapping != nil {
		if mapping, ok := config.InvokerControllerMapping[request.Operation]; ok {
			if mapping.Command != "" {
				return strings.ToUpper(mapping.Command)
			}
		}
	}

	// Use default command from config
	if config.DefaultCommand != "" {
		return strings.ToUpper(config.DefaultCommand)
	}

	// Default to GET
	return "GET"
}

// applyAuth applies authentication to the request.
func (t *RESTTransport) applyAuth(req *http.Request, auth models.AuthConfig) error {
	switch auth.AuthType {
	case "BasicAuth":
		if auth.BasicAuthUser != "" {
			credentials := base64.StdEncoding.EncodeToString(
				[]byte(auth.BasicAuthUser + ":" + auth.BasicAuthPassword),
			)
			req.Header.Set("Authorization", "Basic "+credentials)
		}

	case "APIKey":
		if auth.APIKey != "" {
			header := auth.APIKeyHeader
			if header == "" {
				header = "X-API-Key"
			}
			req.Header.Set(header, auth.APIKey)
		}

	case "Bearer":
		// A pre-fetched bearer token is carried in APIKey; there is no
		// token-exchange flow in this transport.
		if auth.APIKey == "" {
			return fmt.Errorf("Bearer authentication configured but no token (set api_key to a pre-fetched token)")
		}
		req.Header.Set("Authorization", "Bearer "+auth.APIKey)

	case "OAuth2":
		return fmt.Errorf("OAuth2 authentication is not supported by this transport: fetch a token and use Bearer instead")

	case "JWT":
		return fmt.Errorf("JWT authentication is not supported by this transport")

	case "":
		// No authentication

	default:
		return fmt.Errorf("unsupported authentication type %q", auth.AuthType)
	}

	return nil
}

// ExecuteRaw performs a raw HTTP request with minimal processing.
// Useful for testing and debugging.
func (t *RESTTransport) ExecuteRaw(ctx context.Context, method, url string, headers map[string]string, body []byte) (*Response, error) {
	var bodyReader io.Reader
	if len(body) > 0 {
		bodyReader = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, method, url, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := readBoundedBody(resp)
	if err != nil {
		return nil, err
	}

	response := &Response{
		StatusCode: resp.StatusCode,
		RawData:    respBody,
		Headers:    make(map[string]string),
		Success:    resp.StatusCode >= 200 && resp.StatusCode < 300,
	}

	for k := range resp.Header {
		response.Headers[k] = resp.Header.Get(k)
	}

	// Try to parse JSON
	if len(respBody) > 0 {
		var data map[string]interface{}
		if err := json.Unmarshal(respBody, &data); err == nil {
			response.Data = data
		}
	}

	return response, nil
}

// TestConnection tests connectivity to the remote host.
func (t *RESTTransport) TestConnection(ctx context.Context, config models.TransportHTTPConfig) error {
	// Build a simple HEAD request to the base URL
	req, err := http.NewRequestWithContext(ctx, "HEAD", config.Host, nil)
	if err != nil {
		return fmt.Errorf("failed to create test request: %w", err)
	}

	// Apply authentication
	if err := t.applyAuth(req, config.Authentication); err != nil {
		return fmt.Errorf("failed to apply authentication: %w", err)
	}

	// Use SSRF-guarded HTTP client with short timeout for connection test
	client := webhook.NewHTTPClient(10 * time.Second)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("connection failed: %w", err)
	}
	defer resp.Body.Close()

	// Any response (even 404) means we connected successfully
	return nil
}
