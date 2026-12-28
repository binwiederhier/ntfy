//go:build !nofirebase

package firebase

import (
	"context"
	"errors"
	"time"

	"heckel.io/ntfy/v2/fcm"
)

const (
	sendTimeout = 10 * time.Second // For one send, including the client's retries
)

// Sender sends a message to one device (by FID) and classifies the result (Result*).
// In tests, this is a fake.
type Sender interface {
	// Send sends the message
	Send(m *fcm.Message) (string, error)

	// Validate has FCM check the message without delivering it (a dry run), to tell whether a FID is valid
	Validate(m *fcm.Message) (string, error)
}

// deviceSender is a Sender that talks to Firebase, with its own client, so that the
// topic path's 429s and retries never affect device sends
type deviceSender struct {
	client  *fcm.Client
	timeout time.Duration
}

// NewSender creates a Sender that talks to Firebase with the given service account credentials
func NewSender(credentialsFile string) (Sender, error) {
	client, err := fcm.NewClient(credentialsFile)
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
func (s *deviceSender) Send(m *fcm.Message) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()
	err := s.client.Send(ctx, m)
	return classifyError(err), err
}

// Validate checks the message with FCM without delivering it, see Sender
func (s *deviceSender) Validate(m *fcm.Message) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()
	err := s.client.Validate(ctx, m)
	return classifyError(err), err
}

// classifyError maps an FCM error to a result by its error code, never by its message text
func classifyError(err error) string {
	var fcmErr *fcm.Error
	switch {
	case err == nil:
		return ResultOK
	case errors.Is(err, context.DeadlineExceeded):
		return ResultTimeout
	case !errors.As(err, &fcmErr):
		return ResultOther
	}
	switch fcmErr.Code {
	case fcm.CodeUnregistered:
		return ResultUnregistered
	case fcm.CodeInvalidArgument:
		return ResultInvalidArgument
	case fcm.CodeSenderIDMismatch:
		return ResultSenderIDMismatch
	case fcm.CodeQuotaExceeded:
		return ResultQuotaExceeded
	case fcm.CodeUnavailable:
		return ResultUnavailable
	case fcm.CodeInternal:
		return ResultInternal
	case fcm.CodeThirdPartyAuthError, fcm.CodeAPNSAuthError:
		return ResultThirdPartyAuth
	default:
		return ResultOther
	}
}
