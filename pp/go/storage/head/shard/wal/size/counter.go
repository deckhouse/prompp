// Package size tracks WAL file sizes independently of file handles.
package size

import "sync/atomic"

// Counter tracks the number of bytes written to a WAL file.
type Counter struct {
	bytes atomic.Int64
}

// NewCounter initializes a counter with the existing file size in bytes.
func NewCounter(initialBytes int64) *Counter {
	c := &Counter{}
	c.bytes.Store(initialBytes)

	return c
}

// Add records the number of bytes actually written to the file by the writer.
func (c *Counter) Add(writtenBytes int64) {
	c.bytes.Add(writtenBytes)
}

// Bytes returns the current file size in bytes. A nil counter reports zero.
func (c *Counter) Bytes() int64 {
	if c == nil {
		return 0
	}

	return c.bytes.Load()
}
