package store

import (
	"context"
	"errors"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/mongo"
)

// ErrVersionConflict is returned by RunTx when the transaction kept hitting
// write conflicts. Callers map it to 412 version_conflict.
var ErrVersionConflict = errors.New("store: version conflict")

// MaxTxAttempts is the total number of times RunTx runs the callback
// (the first try included).
const MaxTxAttempts = 3

const (
	labelTransient     = "TransientTransactionError"
	labelUnknownCommit = "UnknownTransactionCommitResult"
	codeWriteConflict  = 112
)

// RunTx runs fn inside a transaction. If the transaction fails with a
// transient error (a write conflict, or any error labelled
// TransientTransactionError), the WHOLE callback runs again in a new
// transaction, so it must re-read everything it depends on. After
// MaxTxAttempts attempts RunTx returns an error wrapping ErrVersionConflict.
// Any other error from fn (including duplicate-key errors, see IsDuplicateKey)
// aborts the transaction and is returned unchanged without a retry.
func (s *Store) RunTx(ctx context.Context, fn func(ctx context.Context) error) error {
	var last error
	for attempt := 1; attempt <= MaxTxAttempts; attempt++ {
		err := s.runOnce(ctx, fn)
		if err == nil {
			return nil
		}
		if !isTransient(err) || ctx.Err() != nil {
			return err
		}
		last = err
	}
	return fmt.Errorf("%w (after %d attempts): %w", ErrVersionConflict, MaxTxAttempts, last)
}

func (s *Store) runOnce(ctx context.Context, fn func(ctx context.Context) error) error {
	sess, err := s.client.StartSession()
	if err != nil {
		return err
	}
	defer sess.EndSession(ctx)

	return mongo.WithSession(ctx, sess, func(sc context.Context) error {
		if err := sess.StartTransaction(); err != nil {
			return err
		}
		if err := fn(sc); err != nil {
			_ = sess.AbortTransaction(context.WithoutCancel(ctx))
			return err
		}
		// A commit whose outcome is unknown is retried as a commit; re-running
		// the callback could apply its effects twice.
		var err error
		for i := 0; i < MaxTxAttempts; i++ {
			if err = sess.CommitTransaction(sc); err == nil || !hasLabel(err, labelUnknownCommit) {
				break
			}
		}
		return err
	})
}

func hasLabel(err error, label string) bool {
	var le mongo.LabeledError
	return errors.As(err, &le) && le.HasErrorLabel(label)
}

func isTransient(err error) bool {
	if hasLabel(err, labelTransient) {
		return true
	}
	var ce mongo.CommandError
	if errors.As(err, &ce) && ce.Code == codeWriteConflict {
		return true
	}
	var we mongo.WriteException
	if errors.As(err, &we) {
		for _, e := range we.WriteErrors {
			if e.Code == codeWriteConflict {
				return true
			}
		}
	}
	return false
}

// IsDuplicateKey reports whether err is a unique-index violation.
func IsDuplicateKey(err error) bool { return mongo.IsDuplicateKeyError(err) }
