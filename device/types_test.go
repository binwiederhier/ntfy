package device_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"heckel.io/ntfy/v2/device"
)

func TestTargetContextMasksSecrets(t *testing.T) {
	target := &device.Target{
		DeviceID: "d_abcdefghijklmnopqrstuvwx",
		FCMToken: "secret-token",
		Platform: device.PlatformIOS,
	}
	ctx := target.Context()
	require.Equal(t, "d_abcdef...", ctx["device_id"])
	require.NotContains(t, ctx, "fcm_token")
}
