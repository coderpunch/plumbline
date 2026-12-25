package events

import (
	"context"
	"errors"
	"fmt"
	"net"
)

// The fixed code values of plumbline_events_sink_errors_total that more
// than one sink uses (Spec 10.4.7; Design choice: M5 Q-55).
const (
	CodeNetwork = "network"
	CodeTimeout = "timeout"
	CodeOther   = "other"
	CodeDecode  = "decode" // a raw chunk that does not decode (kafka, Spec 7.9 poison items)
	CodeWrite   = "write"  // the log sink could not write its line
)

// SinkError is the error of a failed Publish call: Code is the value of the
// label code of plumbline_events_sink_errors_total and of
// event_outbox.last_error (Spec 7.9 "Failure records", Spec 10.4.7). The
// text of Err never holds a secret.
type SinkError struct {
	Code string
	Err  error
}

func (e *SinkError) Error() string { return fmt.Sprintf("sink error %s: %v", e.Code, e.Err) }
func (e *SinkError) Unwrap() error { return e.Err }

// PoisonError is the result of a Publish call in which the destination
// accepted every item except the items at Index: they were refused with an
// error that a retry cannot fix (Spec 7.9 "Poison items"; for kafka
// MESSAGE_TOO_LARGE and INVALID_RECORD). The publisher counts them as
// dropped and clears their pending entry; the other items count as
// published. Each item counts, and records last_error, with its own code
// (Spec 7.9 "Failure records", Spec 10.4.7; M5 review kafka-poison-code).
type PoisonError struct {
	Code  string   // the code of the first item (Error, ErrorCode)
	Index []int    // indexes into the batch of the call, ascending
	Codes []string // the code of each item of Index; nil: Code for each
}

// CodeAt returns the code of the item Index[i].
func (e *PoisonError) CodeAt(i int) string {
	if len(e.Codes) == len(e.Index) {
		return e.Codes[i]
	}
	return e.Code
}

// ByCode returns the items of Index grouped by their code, in the order of
// the first item of each code.
func (e *PoisonError) ByCode() (codes []string, items map[string][]int) {
	items = map[string][]int{}
	for i, x := range e.Index {
		c := e.CodeAt(i)
		if _, ok := items[c]; !ok {
			codes = append(codes, c)
		}
		items[c] = append(items[c], x)
	}
	return codes, items
}

func (e *PoisonError) Error() string {
	return fmt.Sprintf("sink refused %d item(s) for good: %s", len(e.Index), e.Code)
}

// ErrorCode returns the code label of a failed Publish call: the code of a
// SinkError or a PoisonError, timeout for a deadline, network for a network
// error, else other.
func ErrorCode(err error) string {
	var se *SinkError
	if errors.As(err, &se) {
		return se.Code
	}
	var pe *PoisonError
	if errors.As(err, &pe) {
		return pe.Code
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return CodeTimeout
	}
	var ne net.Error
	if errors.As(err, &ne) {
		if ne.Timeout() {
			return CodeTimeout
		}
		return CodeNetwork
	}
	var oe *net.OpError
	if errors.As(err, &oe) {
		return CodeNetwork
	}
	return CodeOther
}
