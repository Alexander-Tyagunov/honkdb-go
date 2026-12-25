package lobsterdb

import (
	"context"
	"errors"
	"time"
)

// callerContext is the context of a caller. Its methods can be code of the program, and the standard library also calls
// them in its own goroutines and after the answer. So a panic in one of them must not hide the result of a write.
type callerContext struct {
	context.Context
	done        <-chan struct{}
	deadline    time.Time
	hasDeadline bool
}

// fromCaller calls Done and Deadline one time, before anything is sent. A panic in them goes to the caller.
func fromCaller(ctx context.Context) *callerContext {
	c := &callerContext{Context: ctx, done: ctx.Done()}
	c.deadline, c.hasDeadline = ctx.Deadline()
	return c
}

func (c *callerContext) Done() <-chan struct{}       { return c.done }
func (c *callerContext) Deadline() (time.Time, bool) { return c.deadline, c.hasDeadline }

// Err returns only nil or one of the two errors of the standard library, because the methods of another error are code
// of the program too.
func (c *callerContext) Err() (err error) {
	defer func() {
		if recover() != nil {
			err = context.Canceled
		}
	}()
	switch err := c.Context.Err(); {
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case err != nil:
		return context.Canceled
	}
	select {
	case <-c.done:
		return context.Canceled
	default:
		return nil
	}
}

func (c *callerContext) Value(key any) (value any) {
	defer func() {
		if recover() != nil {
			value = nil
		}
	}()
	return c.Context.Value(key)
}
