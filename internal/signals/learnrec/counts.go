package learnrec

import "sync/atomic"

// counts is how much of a recording the process has read since it started:
// the JSON checked (a line read, or data decoded, checked as JSON first) and
// the values decoded (Unmarshal, and the decode of an event's data). They
// cost an atomic add each; Counts reads them.
var counts struct {
	checked, decoded atomic.Int64
}

// ReadCounts is how much of a recording was read: Checked is the times a
// line or a value was checked as JSON, Decoded the values decoded into a
// type.
type ReadCounts struct {
	Checked, Decoded int64
}

// Counts is how much of a recording the process has read since it started.
// A test reads it before and after a read to count what one read did; it
// counts every reader in the process, so such a test must not run beside
// another that reads a recording.
func Counts() ReadCounts {
	return ReadCounts{Checked: counts.checked.Load(), Decoded: counts.decoded.Load()}
}

// Sub is c less before: what was read between the two.
func (c ReadCounts) Sub(before ReadCounts) ReadCounts {
	return ReadCounts{Checked: c.Checked - before.Checked, Decoded: c.Decoded - before.Decoded}
}
