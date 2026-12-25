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
// value is replaced if the line has it (each top-level occurrence), else
// the member is added at the end. All other bytes of the line stay as they
// are.
func PrepareRawLine(line []byte, org string) (out []byte, ok bool) {
	line = bytes.TrimRight(line, "\r\n")
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	type span struct{ start, end int64 }
	var orgSpans []span
	levelOK := false
	for dec.More() {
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
			orgSpans = append(orgSpans, span{end - int64(len(raw)), end})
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
	var b bytes.Buffer
	b.Grow(len(line) + len(value) + 8)
	if len(orgSpans) == 0 {
		end := bytes.LastIndexByte(line, '}')
		head := bytes.TrimRight(line[:end], " \t")
		b.Write(head)
		if !bytes.HasSuffix(head, []byte("{")) {
			b.WriteByte(',')
		}
		b.WriteString(`"org":`)
		b.Write(value)
		b.Write(line[end:])
		return b.Bytes(), true
	}
	prev := int64(0)
	for _, s := range orgSpans {
		b.Write(line[prev:s.start])
		b.Write(value)
		prev = s.end
	}
	b.Write(line[prev:])
	return b.Bytes(), true
}

// numberAtLeast reports whether the JSON number n is at least min.
func numberAtLeast(n json.Number, min int64) bool {
	if i, err := n.Int64(); err == nil {
		return i >= min
	}
	f, err := n.Float64()
	return err == nil && f >= float64(min)
}

// RawKey returns the record key of a raw line (Spec 7.9 "Streams", "Raw
// key"): the value of the first candidate that the line has as a top-level
// member. A string value is the key as it is; a number or a boolean gives
// its JSON text; null, an object or an array counts as absent, and the next
// candidate applies. Spaces around a candidate are removed, and a candidate
// that holds commas is split (the environment form of
// events.kafka.partitionKeyCandidates). nil: no candidate applies (the key
// is null).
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
		if !ok || len(raw) == 0 {
			continue
		}
		switch raw[0] {
		case '"':
			var s string
			if json.Unmarshal(raw, &s) == nil {
				return []byte(s)
			}
		case 'n', '{', '[':
			continue
		default: // a number, true or false
			return []byte(raw)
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
