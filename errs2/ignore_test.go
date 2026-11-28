package errs2_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	errsv1 "github.com/zeebo/errs"
	"github.com/zeebo/errs/v2"

	"gitlab.internal/tuan.quang.tran/aioz-common/errs2"
)

func TestIgnoreCanceledDropsOnlyCancellation(t *testing.T) {
	t.Parallel()

	for name, err := range map[string]error{
		"bare":            context.Canceled,
		"errs/v2 wrapped": testError.Wrap(context.Canceled),
		"errs/v1 wrapped": testErrorV1.Wrap(context.Canceled),
		"fmt wrapped":     fmt.Errorf("stop: %w", context.Canceled),
		"all members":     errs.Combine(context.Canceled, testError.Wrap(context.Canceled)),
		"joined":          errors.Join(context.Canceled, fmt.Errorf("x: %w", context.Canceled)),
		"wrapped group":   fmt.Errorf("stop: %w", errs.Combine(context.Canceled, context.Canceled)),
	} {
		require.NoError(t, errs2.IgnoreCanceled(err), name)
	}
}

func TestIgnoreCanceledKeepsOtherErrors(t *testing.T) {
	t.Parallel()

	require.NoError(t, errs2.IgnoreCanceled(nil))

	failure := errors.New("database failed")
	require.Same(t, failure, errs2.IgnoreCanceled(failure))

	deadline := fmt.Errorf("dial: %w", context.DeadlineExceeded)
	require.Equal(t, deadline, errs2.IgnoreCanceled(deadline))
}

// The bug this guards: errors.Is reports a group as canceled when any member
// is, so a real failure collected next to a cancellation used to vanish.
func TestIgnoreCanceledKeepsFailuresBesideCancellation(t *testing.T) {
	t.Parallel()

	db := errors.New("database failed")
	queue := errors.New("queue failed")

	for name, tc := range map[string]struct {
		err  error
		want []error
	}{
		"errs/v2 group": {errs.Combine(context.Canceled, db), []error{db}},
		"errs/v1 group": {errsv1.Combine(db, context.Canceled), []error{db}},
		"errors.Join":   {errors.Join(context.Canceled, db, queue), []error{db, queue}},
		"nested group": {
			errs.Combine(errors.Join(context.Canceled, db), testError.Wrap(context.Canceled), queue),
			[]error{db, queue},
		},
	} {
		got := errs2.IgnoreCanceled(tc.err)
		require.Error(t, got, name)
		require.False(t, errs2.IsCanceled(got), "%s: %v", name, got)
		for _, want := range tc.want {
			require.ErrorIs(t, got, want, name)
		}
	}

	require.Same(
		t,
		db,
		errs2.IgnoreCanceled(errs.Combine(context.Canceled, db)),
	)
}

// A wrapper cannot be rebuilt around fewer members, so a wrapped mixed group
// comes back whole rather than losing the failure inside it.
func TestIgnoreCanceledKeepsWrappedMixedGroup(t *testing.T) {
	t.Parallel()

	db := errors.New("database failed")
	err := fmt.Errorf("shutdown: %w", errs.Combine(context.Canceled, db))

	require.Equal(t, err, errs2.IgnoreCanceled(err))
}
