package mimeiter

import (
	"bufio"
	"errors"
	"io"
	"sync"

	"github.com/emersion/go-message/textproto"
)

const (
	maxBoundaryLen = 70

	// MinBufferSize is the exact decision window for a maximal close-delimiter:
	// "\r\n" + "--" + 70-byte boundary + "--". A scratch buffer this large can
	// always classify a complete candidate.
	MinBufferSize = len("\r\n--") + maxBoundaryLen + len("--")

	// maxRetention is what must be kept when a candidate is not yet classifiable:
	// everything except the byte that would complete the window.
	maxRetention = len("\r\n--") + maxBoundaryLen + 1
)

// DefaultBufferSize is the buffer size used when an unbuffered io.Reader is
// given to New or NewFromPool.
const DefaultBufferSize = 4096

// DefaultMaxMultipartNesting is the default maximum number of nested multipart
// frames when WithMaxNesting is not used.
const DefaultMaxMultipartNesting = 6

const (
	defaultMaxHeaderSize        = 1 << 20
	defaultMaxDelimiterLineSize = DefaultBufferSize
)

var iterPool = sync.Pool{
	New: func() interface{} {
		return &Iter{}
	},
}

// Option configures an Iter.
type Option = func(*Iter)

var (
	// ErrTooDeepMultipart is returned by EnterMultipart when the nesting budget
	// is exhausted.
	ErrTooDeepMultipart = errors.New("too deep multipart nesting")

	// ErrInvalidBoundary is returned by EnterMultipart when the boundary is empty
	// or longer than 70 bytes.
	ErrInvalidBoundary = errors.New("invalid multipart boundary")

	// ErrDuplicateBoundary is returned by EnterMultipart when the boundary equals
	// the boundary of an enclosing frame.
	ErrDuplicateBoundary = errors.New("duplicate multipart boundary")

	// ErrDelimiterTooLong is returned when a delimiter line exceeds the configured
	// delimiter-line limit.
	ErrDelimiterTooLong = errors.New("delimiter line too long")

	// ErrTruncatedMultipart is returned when EOF arrives inside a multipart frame
	// that never produced a close-delimiter.
	ErrTruncatedMultipart = errors.New("truncated multipart")

	// ErrHeaderTooLong is returned by ReadHeader when a header block exceeds the
	// configured header-size limit.
	ErrHeaderTooLong = errors.New("header block too long")

	// ErrInvalidState is returned on API lifecycle violations.
	ErrInvalidState = errors.New("invalid iterator state")

	// ErrInvalidLimit is returned by New, NewFromPool or Reset when a configured
	// limit is unusable.
	ErrInvalidLimit = errors.New("invalid iterator limit")
)

// WithMaxNesting sets the maximum number of nested multipart frames. The root
// message is not counted. Exceeding the limit makes EnterMultipart return
// ErrTooDeepMultipart.
func WithMaxNesting(maxDepth int) Option {
	return func(iter *Iter) {
		iter.maxNesting = maxDepth
	}
}

// WithMaxHeaderSize sets the maximum number of bytes accumulated for a single
// header block. Exceeding it makes ReadHeader return ErrHeaderTooLong.
func WithMaxHeaderSize(maxSize int) Option {
	return func(iter *Iter) {
		iter.maxHeaderSize = maxSize
	}
}

// WithMaxDelimiterLineSize sets the maximum length of a whole delimiter line,
// including leading newline, dashes, boundary, transport padding and terminator.
// Values below MinBufferSize make New, NewFromPool or Reset return
// ErrInvalidLimit. Exceeding the limit makes iteration return
// ErrDelimiterTooLong.
func WithMaxDelimiterLineSize(maxSize int) Option {
	return func(iter *Iter) {
		iter.maxDelimiterLineSize = maxSize
	}
}

// PartBegin reports the framing bytes consumed by NextPart.
type PartBegin struct {
	// Final reports that a close-delimiter was consumed; the next Read yields
	// epilogue or enclosing-body bytes.
	Final bool
	// RawDelimiter is every byte consumed as framing. It is valid until the next
	// NextPart or Reset.
	RawDelimiter []byte
	// DelimiterOffset is the input offset of RawDelimiter[0].
	DelimiterOffset int64
}

type frameState struct {
	boundary string
	depth    int
}

// Iter reads a MIME tree from an io.Reader.
//
// It is intentionally low-level and strives to reduce memory allocations as
// much as possible.
type Iter struct {
	// owned is the iterator-allocated buffer, reused across resets.
	owned *bufio.Reader
	// borrowed is a caller-supplied buffer. It is read from but never Reset,
	// so the caller keeps its buffered bytes and its own source.
	borrowed *bufio.Reader
	r        *bufio.Reader
	offset   int64
	lines    int

	maxNesting           int
	maxHeaderSize        int
	maxDelimiterLineSize int

	frames       []frameState
	hdrScratch   []byte
	delimScratch []byte
}

// NewFromPool is equivalent to New but reuses Iter objects and scratch buffers
// from a package-level sync.Pool.
func NewFromPool(r io.Reader, opts ...Option) (*Iter, error) {
	iter := iterPool.Get().(*Iter)
	if err := iter.init(r, opts...); err != nil {
		iterPool.Put(iter)
		return nil, err
	}
	return iter, nil
}

// New creates an Iter reading a MIME tree from r.
//
// If r is a *bufio.Reader with Size() >= MinBufferSize, it is read from
// directly and left otherwise untouched; otherwise r is wrapped in an
// iterator-owned reader. Options customize the iterator limits; reasonably safe
// defaults are used when none are given.
func New(r io.Reader, opts ...Option) (*Iter, error) {
	iter := &Iter{}
	if err := iter.init(r, opts...); err != nil {
		return nil, err
	}
	return iter, nil
}

func (iter *Iter) init(r io.Reader, opts ...Option) error {
	// A pooled Iter must not carry a buffer borrowed for a previous message into
	// a new one, or a later Reset would write through the old caller's buffer.
	iter.owned = nil
	iter.borrowed = nil
	iter.r = nil

	iter.maxNesting = DefaultMaxMultipartNesting
	iter.maxHeaderSize = defaultMaxHeaderSize
	iter.maxDelimiterLineSize = defaultMaxDelimiterLineSize
	for _, opt := range opts {
		opt(iter)
	}

	return iter.Reset(r)
}

// Reset discards the current position and starts reading from r.
//
// A caller-supplied *bufio.Reader of sufficient size is read from directly but
// is never Reset, so the caller's buffered bytes and source stay intact. Later
// Reset calls with a plain io.Reader use the iterator's own buffer instead.
func (iter *Iter) Reset(r io.Reader) error {
	if iter.maxDelimiterLineSize < MinBufferSize {
		return ErrInvalidLimit
	}

	if br, ok := r.(*bufio.Reader); ok {
		if br.Size() < MinBufferSize {
			return ErrInvalidLimit
		}
		iter.borrowed = br
		iter.r = br
	} else {
		iter.borrowed = nil
		if iter.owned == nil {
			iter.owned = bufio.NewReaderSize(r, DefaultBufferSize)
		} else {
			iter.owned.Reset(r)
		}
		iter.r = iter.owned
	}

	iter.offset = 0
	iter.lines = 0
	iter.frames = iter.frames[:0]
	return nil
}

// Free returns the Iter to the package-level pool. It does not affect the
// underlying io.Reader.
func (iter *Iter) Free() {
	iter.borrowed = nil
	iter.r = nil
	iterPool.Put(iter)
}

// Read reads body bytes of the current section. It returns io.EOF at a section
// end.
func (iter *Iter) Read(p []byte) (n int, err error) {
	// TODO(Task 5): implement section reads.
	return 0, io.EOF
}

// Offset returns the number of input bytes consumed since the message start,
// including bytes discarded by NextPart and ExitMultipart.
func (iter *Iter) Offset() int64 {
	return iter.offset
}

// Lines returns the number of CRLF line endings consumed since the message
// start, including bytes discarded by NextPart and ExitMultipart.
func (iter *Iter) Lines() int {
	return iter.lines
}

// ResetLines resets the line counter without touching the byte offset.
func (iter *Iter) ResetLines() {
	iter.lines = 0
}

// ReadHeader reads and parses the current section's header block.
func (iter *Iter) ReadHeader() (textproto.Header, error) {
	// TODO(Task 4): implement header scanning.
	return textproto.Header{}, ErrInvalidState
}

// RawHeader returns the exact bytes of the last header block read, including
// the terminating blank line. It is valid until the next NextPart or Reset.
func (iter *Iter) RawHeader() []byte {
	// TODO(Task 4): implement header scanning.
	return nil
}

// EnterMultipart starts reading a multipart body using boundary. Nested calls
// enter nested multiparts on the same iterator.
func (iter *Iter) EnterMultipart(boundary string) error {
	// TODO(Task 5): implement multipart frame entry.
	return ErrInvalidState
}

// NextPart advances to the next part, discarding unread bytes of the current
// section, and reports the consumed framing bytes.
func (iter *Iter) NextPart() (PartBegin, error) {
	// TODO(Task 5): implement multipart frame advancement.
	return PartBegin{}, ErrInvalidState
}

// ExitMultipart finishes the current multipart frame, discarding unread bytes.
func (iter *Iter) ExitMultipart() error {
	// TODO(Task 5): implement multipart frame exit.
	return ErrInvalidState
}

// Boundary returns the innermost frame's boundary, or an empty string outside a
// frame.
func (iter *Iter) Boundary() string {
	// TODO(Task 5): implement multipart frame entry.
	return ""
}
