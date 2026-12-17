//go:build !nofirebase

package firebase

import (
	"context"
	"strings"

	fbapp "firebase.google.com/go/v4"
	"firebase.google.com/go/v4/messaging"
	"google.golang.org/api/option"
)

const (
	fcmErrorRegistrationToken = "registration token" // FCM's wording for a bad send target, to be checked against real FID responses
	fcmErrorInstallationID    = "installation id"
	fcmErrorDevice            = "device"
)

// Sender sends a message to one device (by FID) and classifies the result (Result*).
// In tests, this is a fake.
type Sender interface {
	Send(m *messaging.Message) (string, error)
}

// deviceSender is a Sender that talks to Firebase, with its own client, so that the
// topic path's 429s and retries never affect device sends
type deviceSender struct {
	client *messaging.Client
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
		client: client,
	}, nil
}

// Send sends the message and classifies the result, see Result*
func (s *deviceSender) Send(m *messaging.Message) (string, error) {
	_, err := s.client.Send(context.Background(), m)
	return classifyError(err), err
}

// classifyError maps an FCM error to a result. FCM uses QUOTA_EXCEEDED for the project and a
// single device alike; the message says which.
func classifyError(err error) string {
	switch {
	case err == nil:
		return ResultOK
	case messaging.IsUnregistered(err):
		return ResultUnregistered
	case messaging.IsInvalidArgument(err) && namesTarget(err):
		return ResultInvalidFID
	case messaging.IsInvalidArgument(err):
		return ResultInvalidArgument
	case messaging.IsSenderIDMismatch(err):
		return ResultSenderIDMismatch
	case messaging.IsQuotaExceeded(err) && strings.Contains(strings.ToLower(err.Error()), fcmErrorDevice):
		return ResultDeviceQuotaExceeded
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

// namesTarget returns whether an INVALID_ARGUMENT error is about the FID, not our payload
func namesTarget(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, fcmErrorRegistrationToken) || strings.Contains(msg, fcmErrorInstallationID)
}
