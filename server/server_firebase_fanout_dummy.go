//go:build nofirebase

package server

import (
	"heckel.io/ntfy/v2/device"
	"heckel.io/ntfy/v2/firebase"
	"heckel.io/ntfy/v2/user"
)

// createFirebaseFanout returns nil: there is no device delivery without Firebase
func createFirebaseFanout(conf *Config, devices *device.Store, userManager *user.Manager) (*firebase.Fanout, error) {
	return nil, nil
}
