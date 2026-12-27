//go:build nofirebase

package server

import (
	"heckel.io/ntfy/v2/device"
	"heckel.io/ntfy/v2/firebase"
	"heckel.io/ntfy/v2/user"
)

// createFirebaseService returns nil: there is no device delivery without Firebase
func createFirebaseService(conf *Config, devices *device.Store, userManager *user.Manager) (*firebase.Service, error) {
	return nil, nil
}
