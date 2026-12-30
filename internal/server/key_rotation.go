package server

import (
	"context"

	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// RotateSealedValues encrypts the GitHub authorizations and the credentials of cloud accounts with the current key of the box, and returns how many it handled and how many it could not open. Each value changes in one step, so a run that stops can be repeated.
func RotateSealedValues(ctx context.Context, st store.Store, box *secretbox.Box) (count, unreadable int, err error) {
	values, err := st.SealedValues(ctx)
	if err != nil {
		return 0, 0, err
	}
	for _, value := range values {
		plain, err := box.Open(value.Ciphertext)
		if err != nil {
			unreadable++
			continue
		}
		sealed, err := box.Seal(plain)
		if err != nil {
			return count, unreadable, err
		}
		if err := st.ReplaceSealedValue(ctx, value, sealed); err != nil {
			return count, unreadable, err
		}
		count++
	}
	return count, unreadable, nil
}
