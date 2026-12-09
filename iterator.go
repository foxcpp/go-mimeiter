package mimeiter

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/emersion/go-message/textproto"
)

var iterPool = sync.Pool{
	New: func() interface{} {
		return &Iter{}
	},
}

// MinBufferSize specifies the minimum buffer needed for the iterator
// to work correctly. If
const MinBufferSize = 76

const DefaultBufferSize = 4096

// DefaultMaxMultipartNesting is the default value if WithMaxMultipartNesting
// is not used.
const DefaultMaxMultipartNesting = 6

type Option = func(*Iter)

var ErrTooDeepMultipart = errors.New("too deep multipart nesting")

// ErrTruncatedMultipart may be returned by Iter.Read if boundary is encountered.
var ErrTruncatedMultipart = errors.New("truncated multipart encountered")

// WithMaxMultipartNesting specifies the maximum amount of nested multiparts.
// If a message with more multipart layers is encountered, ErrTooDeepMultipart
// is returned.
func WithMaxMultipartNesting(maxDepth int) Option {
	return func(iter *Iter) {
		iter.maxMultipartNesting = maxDepth
	}
}

type partState struct {
	boundary string
}

// Iter is the MIME tree iterator that can read arbitrarily nested MIME multipart
// messages.
//
// It is intentionally low-level and strives to reduce memory allocations
// as much as possible.
type Iter struct {
	r         *bufio.Reader
	ownBuffer bool
	offset    int
	lines     int

	maxMultipartNesting int
	partsStack          []partState
}

// NewFromPool is equivalent to New but uses package-level sync.Pool
// to efficiently reuse underlying buffers and Iter objects.
//
// When NewFromPool it is recommended to not pass bufio.Reader
// as r and let Iter manage its own buffer.
func NewFromPool(r io.Reader, opts ...Option) *Iter {
	iter := iterPool.Get().(*Iter)
	iter.init(r, opts...)
	return iter
}

// New creates Iter reading MIME tree from io.Reader.
//
// If provided Reader is buffered (bufio.Reader), it is used as is, otherwise
// bufio.Reader is created (available via Iter.Buffered method).
//
// Provided Option objects can be used to customize Iter limits. If none
// are provided - reasonably safe defaults are used.
func New(r io.Reader, opts ...Option) *Iter {
	iter := &Iter{}
	iter.init(r, opts...)
	return iter
}

func (iter *Iter) init(r io.Reader, opts ...Option) {
	iter.maxMultipartNesting = DefaultMaxMultipartNesting
	for _, opt := range opts {
		opt(iter)
	}

	iter.Reset(r)
}

// Free returns the Iter object to package internal pool. It does not
// affect used Reader in any way. It is optional to call Free.
func (iter *Iter) Free() {
	iterPool.Put(iter)
}

func (iter *Iter) Read(p []byte) (n int, err error) {
	panic("TODO")
}

func (iter *Iter) Buffered() *bufio.Reader {
	return iter.r
}

func (iter *Iter) Reset(r io.Reader) {
	if iter.ownBuffer {
		iter.r.Reset(r)
	} else {
		buf, ok := r.(*bufio.Reader)
		if !ok {
			buf = bufio.NewReaderSize(r, DefaultBufferSize)
			iter.ownBuffer = true
		}
		if buf.Size() < MinBufferSize {
			panic("Provided buffer is smaller than MinBufferSize")
		}
		iter.r = buf
	}

	iter.lines = 0
	iter.offset = 0
	if iter.partsStack == nil {
		iter.partsStack = make([]partState, 0, DefaultMaxMultipartNesting)
	} else {
		iter.partsStack = iter.partsStack[:0]
	}
}

func (iter *Iter) Offset() int {
	return iter.offset
}

func (iter *Iter) Lines() int {
	return iter.lines
}

func (iter *Iter) ResetLines() {
	iter.lines = 0
}

func (iter *Iter) ReadHeader() (textproto.Header, error) {
	hdr, err := textproto.ReadHeader(iter.r)
	if err != nil {
		// TODO: Reader here may be in an inconsistent state. Check if it is a parse error
		// and try to recover.
		return hdr, fmt.Errorf("read header: %w", err)
	}
	// TODO: Update offset. Possibly by calculating header size of hdr.
	return hdr, nil
}

// EnterMultipart starts reading multipart body using specified boundary.
// If Iter is already reading from a multipart, this starts reading
// the nested multipart - boundary and part separators for outer
// multipart are still considered and remembered.
//
// If EnterMultipart fails, the Iter is left in a consistent state before
// it is called but some amount of message data may be discarded
//
// After EnterMultipart completes, Iter will be reading multipart
// prologue - that is, data before first boundary. To start reading
// first part, NextPart should be called.
func (iter *Iter) EnterMultipart(boundary string) error {
	if len(iter.partsStack) == iter.maxMultipartNesting {
		return ErrTooDeepMultipart
	}
	panic("TODO")
}

// NextPart switches to reading the next part, skipping remaining data of
// the current part if necessary. Returned boolean indicates whether
// NextPart there is a part to read - if false is returned it means
// the final boundary was consumed and there is nothing to read - Read
// will return io.EOF. Note that ExitMultipart must still be called
// in this case.
//
// NextPart does nothing to consume part header, if any. Iter.ReadHeader
// should be used for this immediately after successful NextPart.
func (iter *Iter) NextPart() (bool, error) {
	panic("TODO")
}

// ExitMultipart finishes reading the current multipart entity, skipping
// remaining data if necessary.
// It must be called after one or more NextPart calls.
func (iter *Iter) ExitMultipart() error {
	panic("TODO")
}
