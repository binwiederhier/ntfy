//go:build !nofirebase

package server

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
	"heckel.io/ntfy/v2/model"
)

func TestToFirebaseMessage_APNSBodyTruncatesByCharacters(t *testing.T) {
	m := model.NewDefaultMessage("mytopic", strings.Repeat("ж", fcmApnsBodyMessageLimit+20))
	fbm, err := toFirebaseMessage(m, nil)
	require.Nil(t, err)
	body := fbm.APNS.Payload.Aps.Alert.Body
	require.True(t, utf8.ValidString(body))
	require.Equal(t, fcmApnsBodyMessageLimit, utf8.RuneCountInString(body))
	require.True(t, strings.HasSuffix(body, "..."))
}

func TestToFirebaseMessage_APNSBodyAtLimitUnchanged(t *testing.T) {
	message := strings.Repeat("a", fcmApnsBodyMessageLimit)
	m := model.NewDefaultMessage("mytopic", message)
	fbm, err := toFirebaseMessage(m, nil)
	require.Nil(t, err)
	require.Equal(t, message, fbm.APNS.Payload.Aps.Alert.Body)
}
