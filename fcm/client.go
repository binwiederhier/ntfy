// Package fcm is a client for the FCM HTTP v1 API (Firebase Cloud Messaging), with what ntfy needs of it:
// sending a message to a topic or to a Firebase installation ID (FID), as a service account.
//
// It sends what the Firebase Admin SDK sent before it, byte for byte, and retries like it.
package fcm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"time"
)

const (
	defaultEndpoint = "https://fcm.googleapis.com/v1"
	sendURLFormat   = "%s/projects/%s/messages:send"

	// Network errors and 503s are retried right away, then after 1, 2 and 4 seconds, or after what the
	// Retry-After header asks for, if that is longer
	maxRetries    = 4
	maxRetryDelay = 2 * time.Minute // A send is not retried if FCM asks to wait for longer
	backoffUnit   = time.Second

	requestTimeout      = 30 * time.Second // Of one attempt, or of getting an access token
	idleConnsPerHost    = 100              // Go keeps 2 by default, far too few for concurrent sends on HTTP/1.1
	http2PingTimeout    = 31 * time.Second // A silent HTTP/2 connection is pinged, and closed if it is dead
	responseLimit       = 64 * 1024
	headerAPIFormat     = "X-GOOG-API-FORMAT-VERSION"
	headerAPIFormatV2   = "2" // Error responses in the v1 format, with the FCM error code in the details
	headerRetryAfter    = "Retry-After"
	headerContentType   = "Content-Type"
	headerAuthorization = "Authorization"
	contentTypeJSON     = "application/json"
	fcmErrorType        = "type.googleapis.com/google.firebase.fcm.v1.FcmError"
)

var (
	topicRegex = regexp.MustCompile(`^[a-zA-Z0-9-_.~%]+$`)

	errNoMessage      = errors.New("message must not be nil")
	errNoSingleTarget = errors.New("exactly one of fid or topic must be specified")
	errMalformedTopic = errors.New("malformed topic name")
)

// Client sends messages to FCM. All sends share one HTTP client, so they reuse its connections.
type Client struct {
	endpoint string
	url      string // Of the send requests of the service account's project
	tokens   *tokenSource
	http     *http.Client
	backoff  time.Duration // Unit of the delays between retries
}

// Option configures a Client
type Option func(c *Client)

// NewClient creates a client that sends as the service account of the given key file, to its project.
// It fails if the key file is not usable, but talks to no one yet.
func NewClient(keyFile string, opts ...Option) (*Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = idleConnsPerHost
	transport.HTTP2 = &http.HTTP2Config{
		SendPingTimeout: http2PingTimeout,
	}
	httpClient := &http.Client{
		Transport: transport,
		Timeout:   requestTimeout,
	}
	tokens, err := newTokenSource(keyFile, httpClient)
	if err != nil {
		return nil, err
	}
	c := &Client{
		endpoint: defaultEndpoint,
		tokens:   tokens,
		http:     httpClient,
		backoff:  backoffUnit,
	}
	for _, opt := range opts {
		opt(c)
	}
	c.url = fmt.Sprintf(sendURLFormat, c.endpoint, tokens.projectID)
	return c, nil
}

// WithEndpoint sets the URL of the FCM API, for tests
func WithEndpoint(endpoint string) Option {
	return func(c *Client) {
		c.endpoint = endpoint
	}
}

// Send sends the message. An error response of FCM is returned as an *Error. The context limits the
// whole send, including the retries; when it ends, the error is the context's.
func (c *Client) Send(ctx context.Context, m *Message) error {
	return c.send(ctx, m, false)
}

// Validate has FCM check the message without delivering it (a dry run), see Send
func (c *Client) Validate(ctx context.Context, m *Message) error {
	return c.send(ctx, m, true)
}

func (c *Client) send(ctx context.Context, m *Message, validateOnly bool) error {
	if err := validate(m); err != nil {
		return err
	}
	body, err := json.Marshal(&sendRequest{
		ValidateOnly: validateOnly,
		Message:      m,
	})
	if err != nil {
		return err
	}
	for retries := 0; ; retries++ {
		header, retryable, err := c.attempt(ctx, body)
		if err == nil || !retryable {
			return err
		}
		delay, retry := c.retryDelay(retries, header)
		if !retry {
			return err
		} else if err := wait(ctx, delay); err != nil {
			return err
		}
	}
}

// attempt sends the request once. It returns the response headers, if there was a response, and
// whether to try again: after network errors and 503s.
func (c *Client) attempt(ctx context.Context, body []byte) (http.Header, bool, error) {
	token, err := c.tokens.Token(ctx)
	if err != nil {
		return nil, false, err // The token source decides when to ask again
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	req.Header.Set(headerAuthorization, "Bearer "+token)
	req.Header.Set(headerContentType, contentTypeJSON)
	req.Header.Set(headerAPIFormat, headerAPIFormatV2)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, true, fmt.Errorf("unable to send to FCM: %w", err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, responseLimit)) // Read in full, to reuse the connection
	if err != nil {
		return resp.Header, true, fmt.Errorf("unable to send to FCM: %w", err)
	} else if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
		return resp.Header, false, nil
	}
	fcmErr := newError(resp, respBody)
	if resp.StatusCode == http.StatusUnauthorized && fcmErr.Code == "" {
		c.tokens.Invalidate(token) // Not an FCM error (e.g. about APNs), so it is about our token
	}
	return resp.Header, resp.StatusCode == http.StatusServiceUnavailable, fcmErr
}

// retryDelay returns how long to wait before the next attempt, and false if there is none
func (c *Client) retryDelay(retries int, header http.Header) (time.Duration, bool) {
	if retries >= maxRetries {
		return 0, false
	}
	var delay time.Duration
	if retries > 0 {
		delay = time.Duration(1<<(retries-1)) * c.backoff
	}
	if retryAfter := parseRetryAfter(header.Get(headerRetryAfter)); retryAfter > delay {
		delay = retryAfter
	}
	if delay > maxRetryDelay {
		return 0, false
	}
	return delay, true
}

// validate checks what FCM would reject anyway, without asking it
func validate(m *Message) error {
	if m == nil {
		return errNoMessage
	} else if (m.Topic == "") == (m.FID == "") {
		return errNoSingleTarget
	} else if m.Topic != "" && !topicRegex.MatchString(m.Topic) {
		return errMalformedTopic
	}
	return nil
}

// newError turns an error response into an Error: the message and the FCM error code if it has them
func newError(resp *http.Response, body []byte) *Error {
	e := &Error{
		HTTPStatus: resp.StatusCode,
		Message:    fmt.Sprintf("unexpected http response with status: %d\n%s", resp.StatusCode, string(body)),
		RetryAfter: resp.Header.Get(headerRetryAfter),
		Body:       string(body),
	}
	var response errorResponse
	if err := json.Unmarshal(body, &response); err != nil || response.Error == nil {
		return e
	}
	if response.Error.Message != "" {
		e.Message = response.Error.Message
	}
	for _, detail := range response.Error.Details {
		if detail.Type == fcmErrorType {
			e.Code = detail.ErrorCode
			break
		}
	}
	return e
}

// parseRetryAfter returns the delay that a Retry-After header asks for (seconds or a date), or 0
func parseRetryAfter(value string) time.Duration {
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		return time.Duration(min(seconds, int64(maxRetryDelay/time.Second)+1)) * time.Second // No overflow
	} else if date, err := http.ParseTime(value); err == nil {
		return time.Until(date)
	}
	return 0
}

// wait waits for the delay, and returns the context's error if it ended by then
func wait(ctx context.Context, delay time.Duration) error {
	if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
	}
	return ctx.Err()
}
