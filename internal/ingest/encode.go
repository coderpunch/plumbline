package ingest

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// Marshal encodes a value of Decode as JSON: an Object keeps the order of
// its members, a json.Number keeps its literal. The ingest stores the
// report values that pass their checks without change of value (Spec 7.6
// "LibYears": the repository value is the CLI value without change).
func Marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	if err := encodeValue(&b, v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func encodeValue(b *bytes.Buffer, v any) error {
	switch t := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if t {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case json.Number:
		b.WriteString(t.String())
	case string:
		s, err := json.Marshal(t)
		if err != nil {
			return err
		}
		b.Write(s)
	case Object:
		b.WriteByte('{')
		for i, m := range t {
			if i > 0 {
				b.WriteByte(',')
			}
			k, err := json.Marshal(m.Key)
			if err != nil {
				return err
			}
			b.Write(k)
			b.WriteByte(':')
			if err := encodeValue(b, m.Value); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	case []any:
		b.WriteByte('[')
		for i, e := range t {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := encodeValue(b, e); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	default:
		return fmt.Errorf("ingest: cannot encode %T", v)
	}
	return nil
}
