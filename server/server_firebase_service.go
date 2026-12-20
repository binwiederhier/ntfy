//go:build !nofirebase

package server

import (
	"heckel.io/ntfy/v2/device"
	"heckel.io/ntfy/v2/firebase"
	"heckel.io/ntfy/v2/user"
)

// createFirebaseService returns the Firebase service whenever there is a device registry (which needs Firebase),
// or nil. It does not depend on the default delivery: a device whose app reports "device" gets device sends
// whatever the server wants for it.
func createFirebaseService(conf *Config, devices *device.Store, userManager *user.Manager) (*firebase.Service, error) {
	if devices == nil {
		return nil, nil
	}
	sender, err := firebase.NewSender(conf.FirebaseKeyFile)
	if err != nil {
		return nil, err
	}
	var users firebase.Users // Stays a nil interface without auth, not a nil *user.Manager
	if userManager != nil {
		users = userManager
	}
	return firebase.NewService(sender, devices, users, conf.BaseURL), nil
}
