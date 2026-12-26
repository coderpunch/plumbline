package events

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

// RawMinLevel is the lowest level of a line of the raw stream: info (30)
// (Spec 7.9 "Streams").
const RawMinLevel = 30

// PrepareRawLine checks one stdout line of a job for the raw stream and
// sets its field org (Spec 7.9 "Streams", "Run rules of the publisher"):
// only a JSON object with a numeric level of 30 or higher passes; a cut
// line and a line that is not JSON give ok false (skipped without a count,
// as in the live log). The member org gets the organization name: its
// value is replaced if the line has it, else the member is added at the
// end. A line that has the top-level member org more than one time keeps
// the first one; each further one is removed with the comma before it, so
// the line grows by one organization name at most (Spec 7.9 "Streams",
// Spec 10.2.3; M5 review m5s4 raw-batch-oom). All other bytes of the line
// stay as they are.
func PrepareRawLine(line []byte, org string) (out []byte, ok bool) {
	line = bytes.TrimRight(line, "\r\n")
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	// orgSpans are the bytes to change: the value of the first member org,
	// then each further member org from the comma before it to the end of
	// its value.
	type span struct{ start, end int64 }
	var orgSpans []span
	levelOK := false
	for dec.More() {
		// More has skipped the spaces: the offset is at the comma before
		// this member (at its key for the first member of the object).
		before := dec.InputOffset()
		t, err := dec.Token()
		if err != nil {
			return nil, false
		}
		key, isKey := t.(string)
		if !isKey {
			return nil, false
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, false
		}
		end := dec.InputOffset()
		switch key {
		case "org":
			if len(orgSpans) == 0 {
				before = end - int64(len(raw)) // the first one: only its value
			}
			orgSpans = append(orgSpans, span{before, end})
		case "level":
			var n json.Number
			// A string level ("30") is not numeric: the line does not pass.
			levelOK = json.Unmarshal(raw, &n) == nil && raw[0] != '"' && numberAtLeast(n, RawMinLevel)
		}
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false // trailing data after the object
	}
	if !levelOK {
		return nil, false
	}
	value, err := json.Marshal(org)
	if err != nil {
		return nil, false
	}
	// out has the exact length of the result: the publisher bounds a call
	// by the length of its lines, so a line that lost members org must not
	// hold a buffer of the size of the input line.
	if len(orgSpans) == 0 {
		end := bytes.LastIndexByte(line, '}')
		head := bytes.TrimRight(line[:end], " \t")
		comma := !bytes.HasSuffix(head, []byte("{"))
		n := len(head) + len(`"org":`) + len(value) + len(line[end:])
		if comma {
			n++
		}
		out = make([]byte, 0, n)
		out = append(out, head...)
		if comma {
			out = append(out, ',')
		}
		out = append(out, `"org":`...)
		out = append(out, value...)
		return append(out, line[end:]...), true
	}
	n := int64(len(line) + len(value))
	for _, s := range orgSpans {
		n -= s.end - s.start
	}
	out = make([]byte, 0, n)
	prev := int64(0)
	for i, s := range orgSpans {
		out = append(out, line[prev:s.start]...)
		if i == 0 {
			out = append(out, value...)
		}
		prev = s.end
	}
	return append(out, line[prev:]...), true
}

// numberAtLeast reports whether the JSON number n is at least min.
func numberAtLeast(n json.Number, min int64) bool {
	if i, err := n.Int64(); err == nil {
		return i >= min
	}
	f, err := n.Float64()
	return err == nil && f >= float64(min)
}

// MaxRawKey is the longest record key of a raw line in bytes (Spec 7.9 "Raw
// key", initial 4096). The code of a job writes the line, so it chooses the
// length of the value (M5 review m5s4 raw-batch-oom).
const MaxRawKey = 4096

// RawKey returns the record key of a raw line (Spec 7.9 "Streams", "Raw
// key"): the value of the first candidate that the line has as a top-level
// member. A string value is the key as it is; a number or a boolean gives
// its JSON text; null, an object, an array or a key longer than MaxRawKey
// bytes counts as absent, and the next candidate applies. The length of a
// string counts after the decode (an escape, or a byte that is not UTF-8
// and becomes U+FFFD, can make it longer than its JSON text). Spaces around
// a candidate are removed, and a candidate that holds commas is split (the
// environment form of events.kafka.partitionKeyCandidates). nil: no
// candidate applies (the key is null).
func RawKey(line []byte, candidates []string) []byte {
	if len(candidates) == 0 {
		return nil
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(line, &members) != nil {
		return nil
	}
	for _, c := range SplitCandidates(candidates) {
		raw, ok := members[c]
		// One byte of a key has at most 6 bytes of JSON text (\u00XX), so a
		// longer text cannot give a key of MaxRawKey bytes; it is not decoded.
		if !ok || len(raw) == 0 || len(raw) > 6*MaxRawKey+2 {
			continue
		}
		switch raw[0] {
		case '"':
			var s string
			if json.Unmarshal(raw, &s) == nil && len(s) <= MaxRawKey {
				return []byte(s)
			}
		case 'n', '{', '[':
			continue
		default: // a number, true or false
			if len(raw) <= MaxRawKey {
				return []byte(raw)
			}
		}
	}
	return nil
}

// SplitCandidates returns the candidate keys without spaces and empty
// entries, each comma-separated entry split.
func SplitCandidates(candidates []string) []string {
	var out []string
	for _, c := range candidates {
		for _, p := range strings.Split(c, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}
