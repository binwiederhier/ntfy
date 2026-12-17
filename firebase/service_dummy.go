//go:build nofirebase

package firebase

import (
	"heckel.io/ntfy/v2/model"
)

// Fanout is never created without Firebase: the device registry needs a Firebase key, which fails to
// load in this build
type Fanout struct {
}

// Send does nothing, see Fanout
func (f *Fanout) Send(m *model.Message) {
	// Never created, see Fanout
}

// Close does nothing, see Fanout
func (f *Fanout) Close() {
	// Never created, see Fanout
}
