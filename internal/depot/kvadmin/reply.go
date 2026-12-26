package kvadmin

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"strconv"
)

// maxReplyBytes bounds one reply of depot-kv (Spec 6.5). The largest genuine
// reply has less than 1 MiB: 1000 names of namesScript.
const maxReplyBytes = 2 << 20

// valueBytes is the memory of one value of a reply beside its text.
const valueBytes = 64

// ErrReplyTooLarge is the error of a command whose reply has more than
// maxReplyBytes.
var ErrReplyTooLarge = fmt.Errorf("the reply of depot-kv has more than %d MiB", maxReplyBytes>>20)

// replyConn is a connection to depot-kv that ends with ErrReplyTooLarge at a
// reply above maxReplyBytes. valkey-go makes room for the announced length
// of a string and of an array before it reads them. So replyConn reads the
// headers of RESP (https://valkey.io/topics/protocol/) and counts what they
// announce before it gives them to valkey-go.
type replyConn struct {
	net.Conn
	size   int64  // the reply so far, with what its headers announce
	values int64  // the values of the reply that are still to come
	skip   int64  // the bytes of the string that are still to come
	header []byte // the start of a header whose end is still to come
	err    error
}

// headerBytes is enough for the type and the length in a header.
const headerBytes = 32

func (c *replyConn) Read(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	n, err := c.Conn.Read(p)
	if c.err = c.count(p[:n]); c.err != nil {
		return 0, c.err
	}
	return n, err
}

// count counts the next bytes b of the stream.
func (c *replyConn) count(b []byte) error {
	for len(b) > 0 {
		if c.skip > 0 {
			n := min(c.skip, int64(len(b)))
			c.skip -= n
			b = b[n:]
			continue
		}
		if c.values == 0 && len(c.header) == 0 {
			c.size, c.values = 0, 1 // the next reply
		}
		n := bytes.IndexByte(b, '\n') + 1
		whole := n > 0
		if !whole {
			n = len(b)
		}
		c.header = append(c.header, b[:min(n, headerBytes-len(c.header))]...)
		c.size += int64(n)
		b = b[n:]
		if whole {
			if err := c.value(); err != nil {
				return err
			}
			c.header = c.header[:0]
		}
		if c.size > maxReplyBytes {
			return ErrReplyTooLarge
		}
	}
	return nil
}

// value counts the value of the header.
func (c *replyConn) value() error {
	c.values--
	switch c.header[0] {
	case '$', '=', '!', '*', '~', '>', '%', '|':
	default:
		return nil // the header is the value
	}
	n, err := strconv.ParseInt(string(bytes.TrimSpace(c.header[1:])), 10, 64)
	switch {
	case err != nil || n < -1:
		return errors.New("depot-kv sent a reply that is not valid")
	case n == -1: // null
		return nil
	case n > maxReplyBytes:
		return ErrReplyTooLarge
	}
	switch c.header[0] {
	case '$', '=', '!':
		c.skip = n + 2
		c.size += n
		return nil
	case '%':
		n *= 2
	case '|': // attributes, then the value that has them
		n = 2*n + 1
	}
	c.values += n
	c.size += n * valueBytes
	return nil
}
