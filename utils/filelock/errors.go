package filelock

import (
	"errors"
	"fmt"
)

type ErrAlreadyLocked struct {
	Err     error
	BufErr  error
	Fname   string
	Pidfile string
	Owner   string
}

func (e *ErrAlreadyLocked) Error() string {
	msg := fmt.Sprintf("lock %s: already locked", e.Fname)
	if e.Owner != "" {
		msg = fmt.Sprintf("%s by %s", msg, e.Owner)
	}
	if e.Pidfile != "" {
		if e.BufErr != nil {
			msg = fmt.Sprintf("%s: failed to read pidfile %s: %v", msg, e.Pidfile, e.BufErr)
		}
	}
	return msg
}

func (e *ErrAlreadyLocked) Unwrap() error {
	return e.Err
}

func (e *ErrAlreadyLocked) Is(target error) bool {
	return errors.Is(e.Err, target)
}
