// Copyright (C) 2019 Storj Labs, Inc.
// See LICENSE for copying information.

package errs2

import (
	"context"
	"errors"

	"github.com/zeebo/errs/v2"
)

// IsCanceled returns true, when the error is a cancellation.
//
// [errors.Is] walks a wrap chain and a multi-error alike, and errs/v2's group
// type implements both Unwrap and Is, so a cancellation stays visible through
// an [errs.Combine]. The errs.IsFunc this used to call predates errors.Is and
// no longer exists in v2.
//
// A multi-error counts as canceled when any one member is, so this is not the
// test for "nothing but a cancellation happened"; [IgnoreCanceled] is.
func IsCanceled(err error) bool {
	return errors.Is(err, context.Canceled)
}

// IgnoreCanceled returns nil when err is only a cancellation, and otherwise
// keeps every failure in it.
//
// The canceled members of a multi-error (errs.Combine, errors.Join) are
// dropped and the rest are returned, combined again when more than one
// survives. A wrapped error is returned unchanged unless everything it wraps
// is a cancellation, because its wrapper cannot be rebuilt around fewer
// members.
func IgnoreCanceled(err error) error {
	if !IsCanceled(err) {
		return err
	}

	if group, ok := err.(interface{ Unwrap() []error }); ok {
		members := group.Unwrap()
		kept := make([]error, 0, len(members))
		for _, member := range members {
			if member = IgnoreCanceled(member); member != nil {
				kept = append(kept, member)
			}
		}

		return errs.Combine(kept...)
	}

	if onlyCanceled(err) {
		return nil
	}

	return err
}

// onlyCanceled reports whether every error at the bottom of err's tree is a
// cancellation.
func onlyCanceled(err error) bool {
	switch e := err.(type) {
	case interface{ Unwrap() []error }:
		members := e.Unwrap()
		for _, member := range members {
			if !onlyCanceled(member) {
				return false
			}
		}

		return len(members) > 0
	case interface{ Unwrap() error }:
		if inner := e.Unwrap(); inner != nil {
			return onlyCanceled(inner)
		}
	}

	return errors.Is(err, context.Canceled)
}
