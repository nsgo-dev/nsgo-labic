//go:build !darwin || !cgo

package main

import "errors"

func exportIdentity([]byte, string) ([]byte, error) {
	return nil, errors.New("authorize Apple signing from the Mac that owns this app")
}
