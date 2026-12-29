package launcher

import (
	"errors"

	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
)

// Place is where a machine can be made. A container has none.
type Place struct {
	Zone        string
	MachineType string
}

// Refused reports that Google Cloud surely made no machine. After any other failure, the machine may exist or appear later.
func Refused(err error) bool {
	return errors.Is(err, gcp.ErrCapacity) || errors.Is(err, gcp.ErrQuota) || errors.Is(err, gcp.ErrConfiguration)
}

// FirstPlace tries one place after another until one has room. It stops at a failure that is not a refusal, because the name of a machine that may exist must not be used in another zone. When all refuse, it returns the refusal that is most likely to pass: missing room before wrong settings.
func FirstPlace(places []Place, try func(Place) error) error {
	refused := errors.New("launcher: no zone is configured")
	for i, place := range places {
		err := try(place)
		if !Refused(err) {
			return err
		}
		if i == 0 || errors.Is(refused, gcp.ErrConfiguration) {
			refused = err
		}
	}
	return refused
}
