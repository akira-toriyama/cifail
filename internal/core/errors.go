// Package core holds the exit-code contract and the structured error. It imports no
// other internal package, so every one of them can import it.
package core

import (
	"errors"
	"fmt"
	"time"
)

// Code is a process exit code. Scripts and agents branch on it: a code keeps its
// meaning.
type Code int

const (
	CodeOK        Code = 0 // a red run, or a failed or cancelled job of a run that has not finished, was found, and its log or its cause printed
	CodeNoFailure Code = 1 // no red run for the target, or it has not finished and no job of it has failed or was cancelled (a soft miss, not an error)
	CodeUsage     Code = 2 // bad usage or invalid input — fix the args, do not retry
	CodeAPI       Code = 3 // GitHub API / network / IO failure

	// CodeNotConcluded is for `wait` only. The JSON conclusion says whether to
	// resume (pending) or give up (timed_out). In `wait`, code 1 means CI went red.
	CodeNotConcluded Code = 124

	// CodeInterrupted is the conventional 128+SIGINT. It prints no error, because
	// the abort is the user's own doing.
	CodeInterrupted Code = 130
)

// Error is what stderr carries as {"error":{"code","message"[,"details"]}}.
type Error struct {
	Code Code
	Msg  string
	// Details is for an error whose message alone is not enough to act on.
	Details any
	// Silent drops the stderr envelope. `wait` sets it, because its verdict is
	// already on stdout and only the exit code is left to report.
	Silent bool
}

func (e *Error) Error() string { return e.Msg }

// RateLimitError is a request GitHub refused because the account's REST quota is
// used up. It is typed because `wait` sleeps until ResetAt instead of failing. Every
// other command exits on the wrapped Error.
type RateLimitError struct {
	Err     *Error
	ResetAt time.Time
}

func (e *RateLimitError) Error() string { return e.Err.Error() }
func (e *RateLimitError) Unwrap() error { return e.Err }

// TransientError is a request that failed in a way that can pass by itself: GitHub
// answered 5xx, or the connection failed or timed out. It is typed because `wait`
// asks again at its next poll. Every other command exits on the wrapped Error.
type TransientError struct{ Err *Error }

func (e *TransientError) Error() string { return e.Err.Error() }
func (e *TransientError) Unwrap() error { return e.Err }

// UnfinishedRunError is the soft miss for a run named by its id that has not finished.
// It is typed because `cifail --run` does not exit on it: a job of such a run can have
// failed or been cancelled already, and the command prints the log of the one and the
// reason of the other. Every other caller exits on the wrapped Error.
type UnfinishedRunError struct{ Err *Error }

func (e *UnfinishedRunError) Error() string { return e.Err.Error() }
func (e *UnfinishedRunError) Unwrap() error { return e.Err }

// StartedAgainError says that a run is not, or is no longer, the attempt that the caller
// saw finish red: the run was started again since. Status and Conclusion are the ones
// GitHub gives the run now, so Conclusion is empty while the new attempt is going. Only
// `wait` asks in a way that gets this error, and it goes on waiting. The wrapped Error has
// the code of an API failure, because one that ended a command would be a bug, and in
// `wait` code 1 says that CI is red.
type StartedAgainError struct {
	Err        *Error
	Status     string
	Conclusion string
}

func (e *StartedAgainError) Error() string { return e.Err.Error() }
func (e *StartedAgainError) Unwrap() error { return e.Err }

func Usagef(format string, a ...any) *Error {
	return &Error{Code: CodeUsage, Msg: fmt.Sprintf(format, a...)}
}

func APIf(format string, a ...any) *Error {
	return &Error{Code: CodeAPI, Msg: fmt.Sprintf(format, a...)}
}

func NoFailuref(format string, a ...any) *Error {
	return &Error{Code: CodeNoFailure, Msg: fmt.Sprintf(format, a...)}
}

// ExitCode treats an unclassified error as an API or IO failure.
func ExitCode(err error) int {
	if err == nil {
		return int(CodeOK)
	}
	var ce *Error
	if errors.As(err, &ce) {
		return int(ce.Code)
	}
	return int(CodeAPI)
}

func AsError(err error) *Error {
	var ce *Error
	if errors.As(err, &ce) {
		return ce
	}
	return nil
}
