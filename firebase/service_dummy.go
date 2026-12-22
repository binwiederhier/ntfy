//go:build nofirebase

package firebase

import (
	"time"

	"heckel.io/ntfy/v2/model"
)

// Service is never created without Firebase: the device registry needs a Firebase key, which fails to
// load in this build
type Service struct {
}

// Send does nothing, see Service
func (s *Service) Send(m *model.Message, publisher Publisher) {
	// Never created, see Service
}

// ProbeStale does nothing, see Service
func (s *Service) ProbeStale(before time.Time, limit int) (removed, kept int) {
	return 0, 0 // Never created, see Service
}

// Close does nothing, see Service
func (s *Service) Close() {
	// Never created, see Service
}
