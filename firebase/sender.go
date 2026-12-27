//go:build !nofirebase

package firebase

import (
	"context"
	"errors"
	"time"

	fbapp "firebase.google.com/go/v4"
	"firebase.google.com/go/v4/messaging"
	"google.golang.org/api/option"
)

const (
	sendTimeout = 10 * time.Second // For one send, including the SDK's retries
)

// Sender sends a message to one device (by FID) and classifies the result (Result*).
// In tests, this is a fake.
type Sender interface {
	// Send sends the message
	Send(m *messaging.Message) (string, error)

	// Validate has FCM check the message without delivering it (a dry run), to tell whether a FID is valid
	Validate(m *messaging.Message) (string, error)
}

// deviceSender is a Sender that talks to Firebase, with its own client, so that the
// topic path's 429s and retries never affect device sends
type deviceSender struct {
	client  *messaging.Client
	timeout time.Duration
}

// NewSender creates a Sender that talks to Firebase with the given service account credentials
func NewSender(credentialsFile string) (Sender, error) {
	fb, err := fbapp.NewApp(context.Background(), nil, option.WithAuthCredentialsFile(option.ServiceAccount, credentialsFile))
	if err != nil {
		return nil, err
	}
	client, err := fb.Messaging(context.Background())
	if err != nil {
		return nil, err
	}
	return &deviceSender{
		client:  client,
		timeout: sendTimeout,
	}, nil
}

// Send sends the message and classifies the result, see Result*. The client retries network errors
// and 503s on its own; the timeout covers all of that, so a stalled send cannot hold up its worker.
func (s *deviceSender) Send(m *messaging.Message) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()
	_, err := s.client.Send(ctx, m)
	return classifyError(err), err
}

// Validate checks the message with FCM without delivering it, see Sender
func (s *deviceSender) Validate(m *messaging.Message) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()
	_, err := s.client.SendDryRun(ctx, m)
	return classifyError(err), err
}

// classifyError maps an FCM error to a result by its error code, never by its message text
func classifyError(err error) string {
	switch {
	case err == nil:
		return ResultOK
	case errors.Is(err, context.DeadlineExceeded):
		return ResultTimeout
	case messaging.IsUnregistered(err):
		return ResultUnregistered
	case messaging.IsInvalidArgument(err):
		return ResultInvalidArgument
	case messaging.IsSenderIDMismatch(err):
		return ResultSenderIDMismatch
	case messaging.IsQuotaExceeded(err):
		return ResultQuotaExceeded
	case messaging.IsUnavailable(err):
		return ResultUnavailable
	case messaging.IsInternal(err):
		return ResultInternal
	case messaging.IsThirdPartyAuthError(err):
		return ResultThirdPartyAuth
	default:
		return ResultOther
	}
}
