package model

import "fmt"

type private struct{}

type unit struct{}

// must panics if there is an error.
func must[T any](value T, err error) T {
	if err != nil {
		panic(fmt.Errorf("must: %w", err))
	}
	return value
}

// noCopy may be added to structs which must not be copied
// after the first use.
//
// See https://golang.org/issues/8005#issuecomment-190753527
// for details.
//
// Note that it must not be embedded, due to the Lock and Unlock methods.
type noCopy struct{}

// Lock is a no-op used by -copylocks checker from `go vet`.
func (*noCopy) Lock()   {}
func (*noCopy) Unlock() {}
