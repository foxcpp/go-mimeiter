package mimeiter

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"sync"

	"github.com/emersion/go-message/textproto"
)

const (
	maxBoundaryLen = 70

	// MinBufferSize is the longest legal delimiter line: CRLF, "--", a maximal
	// boundary, "--", and a terminating CRLF. It is both the floor for
	// WithMaxDelimiterLineSize and the smallest buffer a delimiter can be
	// classified from, so a maximal close-delimiter is always accepted and always
	// visible inside one peek.
	MinBufferSize = len("\r\n--") + maxBoundaryLen + len("--\r\n")

	// maxRetention is what must be kept when a candidate is not yet classifiable:
	// the newline, dashes and boundary prefix, plus the byte that decides how the
	// line continues.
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

// delimKind classifies a delimiter candidate.
type delimKind int

const (
	// delimNone reports that no delimiter starts at the scan position.
	delimNone delimKind = iota
	// delimPart reports a delimiter that opens another part.
	delimPart
	// delimFinal reports a close-delimiter.
	delimFinal
)

var iterPool = sync.Pool{
	New: func() any {
		return &Iter{
			frames:     make([]frameState, 0, 4),
			hdrScratch: make([]byte, 0, 16*1024),
		}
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
//
// The limit also sizes the buffer used to classify a delimiter: an
// iterator-owned buffer grows to at least maxSize, and a caller-supplied
// *bufio.Reader smaller than maxSize makes New, NewFromPool or Reset return
// ErrInvalidLimit. Values below MinBufferSize are rejected for the same reason.
// Exceeding the limit makes iteration return ErrDelimiterTooLong.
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
	// RawDelimiter is every byte consumed as framing. It is a scratch slice,
	// valid until the next NextPart, ExitMultipart, ReadHeader or Reset.
	RawDelimiter []byte
	// DelimiterOffset is the input offset of RawDelimiter[0].
	DelimiterOffset int64
}

// section identifies which part of a multipart frame Read emits.
type section int

const (
	// sectionPrologue precedes the first delimiter of a multipart frame.
	sectionPrologue section = iota
	// sectionBody spans a part between two delimiters.
	sectionBody
	// sectionEpilogue follows a close-delimiter.
	sectionEpilogue
)

// frameState is one open multipart frame.
type frameState struct {
	boundary string
	section  section
	// allowBare reports that a delimiter may begin at the current position
	// without a preceding line break. It holds at a section start, where the
	// line break before the delimiter is either absent or already consumed as
	// framing, and is cleared by the first byte emitted or discarded.
	allowBare bool
}

// Iter reads a MIME tree from an io.Reader.
//
// It is intentionally low-level and strives to reduce memory allocations as
// much as possible.
type Iter struct {
	// owned is the buffer the iterator allocates for itself, reused across
	// resets.
	owned *bufio.Reader
	// r is the buffer currently read from: either owned or a caller-supplied
	// buffer. A caller-supplied one is never Reset, so the caller keeps its
	// buffered bytes and its own source.
	r      *bufio.Reader
	offset int64
	lines  int
	// pendingCR reports that the last consumed byte was '\r'. A '\n' at the
	// start of the next chunk then completes a CRLF pair split across calls.
	pendingCR bool

	maxNesting           int
	maxHeaderSize        int
	maxDelimiterLineSize int

	frames       []frameState
	hdrScratch   []byte
	delimScratch []byte

	// hdrValid reports that hdrScratch holds the last header block read and may
	// be returned by RawHeader.
	hdrValid bool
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
// If r is a *bufio.Reader at least as large as the delimiter-line limit, it is
// read from directly and left otherwise untouched; otherwise r is wrapped in an
// iterator-owned reader sized to that limit. Options customize the iterator
// limits; reasonably safe defaults are used when none are given.
func New(r io.Reader, opts ...Option) (*Iter, error) {
	iter := &Iter{
		frames:     make([]frameState, 0, 4),
		hdrScratch: make([]byte, 0, 16*1024),
	}
	if err := iter.init(r, opts...); err != nil {
		return nil, err
	}
	return iter, nil
}

func (iter *Iter) init(r io.Reader, opts ...Option) error {
	// A pooled Iter must not carry a buffer from a previous message into a new
	// one, or a later Reset would write through the old caller's buffer.
	iter.owned = nil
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
//
// A delimiter is classified from the peek window, and Peek cannot see past the
// buffer, so the buffer must cover the whole delimiter-line limit: an owned
// buffer grows to at least maxDelimiterLineSize, and a borrowed one smaller than
// that is rejected.
func (iter *Iter) Reset(r io.Reader) error {
	if iter.maxDelimiterLineSize < MinBufferSize {
		return ErrInvalidLimit
	}

	if br, ok := r.(*bufio.Reader); ok {
		if br.Size() < iter.maxDelimiterLineSize {
			return ErrInvalidLimit
		}
		iter.r = br
	} else {
		if iter.owned == nil || iter.owned.Size() < iter.maxDelimiterLineSize {
			iter.owned = bufio.NewReaderSize(r, iter.maxDelimiterLineSize)
		} else {
			iter.owned.Reset(r)
		}
		iter.r = iter.owned
	}

	iter.offset = 0
	iter.lines = 0
	iter.pendingCR = false
	iter.frames = iter.frames[:0]
	iter.hdrValid = false
	return nil
}

// Free returns the Iter to the package-level pool. It does not affect the
// underlying io.Reader.
//
// An owned buffer larger than DefaultBufferSize is dropped rather than pooled,
// so a message that raised WithMaxDelimiterLineSize does not keep its larger
// buffer alive for later messages. The next Reset allocates a buffer sized to
// its own limit.
func (iter *Iter) Free() {
	if iter.owned != nil && iter.owned.Size() > DefaultBufferSize {
		iter.owned = nil
	}
	iter.r = nil
	iterPool.Put(iter)
}

// Read reads body bytes of the current section. It returns io.EOF at a section
// end, leaving the delimiter that ends the section unconsumed for NextPart.
//
// A section bounded by a frame's delimiter cannot end at EOF: when the input is
// exhausted before that delimiter, every available byte is emitted and the
// following call returns ErrTruncatedMultipart. The root body and the outermost
// epilogue are unbounded and end with plain io.EOF.
func (iter *Iter) Read(p []byte) (n int, err error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(iter.frames) == 0 {
		return iter.readRaw(p)
	}

	f := &iter.frames[len(iter.frames)-1]
	boundary, bounded := iter.sectionBoundary(f)
	if !bounded {
		return iter.readRaw(p)
	}

	written := 0
	for written < len(p) {
		bodyLen, kind, scanErr := iter.scanDelimiter(boundary, f.allowBare)
		if scanErr != nil {
			if scanErr == io.EOF {
				// The section is bounded by a frame delimiter, so exhausting the
				// input here means the frame never closed.
				if written == 0 {
					return 0, ErrTruncatedMultipart
				}
				return written, nil
			}
			return written, scanErr
		}

		if bodyLen > 0 {
			buf, peekErr := iter.peek()
			if peekErr != nil && peekErr != io.EOF {
				return written, peekErr
			}
			emitted := copy(p[written:], buf[:bodyLen])
			iter.consume(buf[:emitted])
			if _, discErr := iter.r.Discard(emitted); discErr != nil {
				return written + emitted, discErr
			}
			written += emitted
			f.allowBare = false

			// The delimiter lies beyond the remaining body, so filling p ends the
			// call without a section end.
			if emitted < bodyLen {
				return written, nil
			}
		}

		if kind != delimNone {
			return written, io.EOF
		}
		if bodyLen == 0 {
			return written, nil
		}
	}
	return written, nil
}

// readRaw copies bytes straight out of the input buffer until EOF. It serves the
// root body and the outermost epilogue, which no delimiter ends.
func (iter *Iter) readRaw(p []byte) (int, error) {
	n, err := iter.r.Read(p)
	iter.consume(p[:n])
	return n, err
}

// sectionBoundary returns the boundary that ends the current section of f and
// whether such a boundary exists. A frame's own boundary ends its prologue and
// body; the enclosing frame's boundary ends its epilogue, and the outermost
// epilogue runs to EOF.
//
// f must be the innermost frame.
func (iter *Iter) sectionBoundary(f *frameState) (string, bool) {
	if f.section != sectionEpilogue {
		return f.boundary, true
	}
	if len(iter.frames) < 2 {
		return "", false
	}
	return iter.frames[len(iter.frames)-2].boundary, true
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

// ResetLines resets the line counter without touching the byte offset. A CRLF
// whose '\r' was already consumed is discarded with the counter, so a '\n' that
// follows the reset does not count a line for a pair that began before it.
func (iter *Iter) ResetLines() {
	iter.lines = 0
	iter.pendingCR = false
}

// ReadHeader reads and parses one header block at the current position.
//
// The block is accumulated incrementally into iterator-owned storage and parsed
// from a throwaway reader, so every consumed byte is counted by Offset and Lines
// and the input reader is never handed to textproto.
//
// A block ends at a blank line, at a delimiter at the start of a line (an empty
// header; the delimiter stays unconsumed for NextPart) or at EOF.
//
// ReadHeader may be called repeatedly: each call starts a new block where the
// previous one ended. This is how an embedded message is read, as a second
// header block followed by its body inside the current section; the iterator
// cannot tell the two blocks apart, so a call where body bytes live consumes
// them as a header block. Deciding that a second block follows belongs to the
// caller, who knows the content type. A section may be read without calling
// ReadHeader at all.
//
// It returns ErrHeaderTooLong when the block exceeds WithMaxHeaderSize and
// ErrDelimiterTooLong when a delimiter candidate at a header position exceeds
// WithMaxDelimiterLineSize.
func (iter *Iter) ReadHeader() (textproto.Header, error) {
	iter.hdrValid = false
	iter.hdrScratch = iter.hdrScratch[:0]

	boundary, bounded := "", false
	if n := len(iter.frames); n > 0 {
		boundary, bounded = iter.sectionBoundary(&iter.frames[n-1])
	}

	for {
		// A delimiter at a line start ends the block without a blank line. The
		// zero-length case is just the first iteration: the delimiter belongs to
		// the framing and stays unconsumed for NextPart.
		if bounded {
			hit, err := iter.headerDelimiter(boundary)
			if err != nil {
				return textproto.Header{}, err
			}
			if hit {
				break
			}
		}

		blank, complete, err := iter.readHeaderLine()
		if err != nil {
			return textproto.Header{}, err
		}
		if blank || !complete {
			break
		}
	}

	return iter.parseHeader()
}

// parseHeader turns the accumulated block into a textproto.Header and marks it
// as the current RawHeader value.
func (iter *Iter) parseHeader() (textproto.Header, error) {
	hdr, err := textproto.ReadHeader(bufio.NewReader(bytes.NewReader(iter.hdrScratch)))
	if err != nil {
		return textproto.Header{}, err
	}
	iter.hdrValid = true
	return hdr, nil
}

// RawHeader returns the exact bytes of the last header block read, including
// the terminating blank line.
//
// Line endings are left as they appeared in the input and folded lines stay
// folded, so the result reproduces the source bytes rather than the normalised
// form textproto.WriteHeader would produce. Each ReadHeader replaces the block,
// so the most recent call is what RawHeader holds. The slice aliases
// iterator-owned storage: it is valid until the next ReadHeader, NextPart or
// Reset and is nil before the first ReadHeader call.
func (iter *Iter) RawHeader() []byte {
	if !iter.hdrValid {
		return nil
	}
	return iter.hdrScratch
}

// headerDelimiter reports whether a delimiter that ends the current section
// starts exactly at the current position, where a header block may end without
// accumulating a byte. The delimiter itself is not consumed.
//
// At a header position the preceding line break is already part of the consumed
// framing or header, so the candidate is bare: classification starts at the
// dashes, matching allowBare in the section scanner.
func (iter *Iter) headerDelimiter(boundary string) (bool, error) {
	dash := "--" + boundary
	buf, peekErr := iter.peek()
	atEOF := peekErr == io.EOF
	if peekErr != nil && !atEOF {
		return false, peekErr
	}
	if !bytes.HasPrefix(buf, []byte(dash)) {
		return false, nil
	}

	_, _, status := classifyDelimiter(buf, dash, iter.maxDelimiterLineSize, atEOF)
	switch status {
	case statusMatch:
		return true, nil
	case statusTooLong:
		return false, ErrDelimiterTooLong
	case statusNeedMore:
		// A candidate that fills the window cannot grow into a delimiter.
		if !atEOF && len(buf) >= iter.delimiterWindow() {
			return false, ErrDelimiterTooLong
		}
		return false, nil
	}
	return false, nil
}

// readHeaderLine accumulates one header line, its ending included. blank
// reports that the line is empty and complete reports that a line break ended
// it rather than EOF. Nothing is accumulated when the input is exhausted at a
// line boundary.
func (iter *Iter) readHeaderLine() (blank, complete bool, err error) {
	continued := false
	for {
		endLen := lineEndingLen(iter.bufferedChunk())

		line, more, err := iter.r.ReadLine()
		if err == io.EOF {
			// End of input is a legal header termination, not a failure.
			return false, false, nil
		}
		if err != nil {
			return false, false, err
		}
		if more {
			// A fragment never carries the line ending.
			endLen = 0
		}
		if !iter.appendHeader(line, endLen) {
			return false, false, ErrHeaderTooLong
		}
		if more {
			continued = true
			continue
		}
		// A long line can leave an empty final fragment; that is a line ending,
		// not a blank line.
		return !continued && len(line) == 0 && endLen > 0, endLen > 0, nil
	}
}

// appendHeader appends a consumed header line fragment and its ending to the
// header block and accounts for both. It reports false when the block would
// exceed WithMaxHeaderSize, in which case the bytes are counted but not kept.
func (iter *Iter) appendHeader(line []byte, endLen int) bool {
	ending := crlf[len(crlf)-endLen:]
	iter.consume(line)
	iter.consume(ending)

	if len(iter.hdrScratch)+len(line)+len(ending) > iter.maxHeaderSize {
		return false
	}
	iter.hdrScratch = append(iter.hdrScratch, line...)
	iter.hdrScratch = append(iter.hdrScratch, ending...)
	return true
}

// bufferedChunk returns the whole buffered window without consuming it. The
// peek covers the buffer, not just the delimiter window, so the first line
// break of the current line is visible whenever it fits the buffer.
func (iter *Iter) bufferedChunk() []byte {
	buf, _ := iter.r.Peek(iter.r.Size())
	return buf
}

// lineEndingLen returns the length of the line break ending the first line of
// chunk, or zero when chunk holds no line break.
func lineEndingLen(chunk []byte) int {
	i := bytes.IndexByte(chunk, '\n')
	switch {
	case i < 0:
		return 0
	case i > 0 && chunk[i-1] == '\r':
		return 2
	}
	return 1
}

// EnterMultipart starts reading a multipart body using boundary. Nested calls
// enter nested multiparts on the same iterator.
//
// It validates before touching the reader: a boundary that is empty, longer
// than maxBoundaryLen, or equal to an enclosing frame's is rejected and no
// frame is pushed. Trailing linear whitespace is stripped, matching the
// receiver rule for boundary parameters.
func (iter *Iter) EnterMultipart(boundary string) error {
	end := len(boundary)
	for end > 0 && (boundary[end-1] == ' ' || boundary[end-1] == '\t') {
		end--
	}
	boundary = boundary[:end]

	if len(boundary) < 1 || len(boundary) > maxBoundaryLen {
		return ErrInvalidBoundary
	}
	for _, f := range iter.frames {
		if f.boundary == boundary {
			return ErrDuplicateBoundary
		}
	}
	if len(iter.frames) >= iter.maxNesting {
		return ErrTooDeepMultipart
	}

	// Entering a nested multipart means the enclosing body has content, so a
	// delimiter without a preceding newline can no longer start there.
	if n := len(iter.frames); n > 0 {
		iter.frames[n-1].allowBare = false
	}
	iter.frames = append(iter.frames, frameState{
		boundary:  boundary,
		section:   sectionPrologue,
		allowBare: true,
	})
	return nil
}

// NextPart advances to the next part, discarding unread bytes of the current
// section, and reports the consumed framing bytes.
//
// It returns ErrInvalidState when no frame is open or when the frame's
// close-delimiter has already been consumed; ExitMultipart must be called in the
// latter case.
func (iter *Iter) NextPart() (PartBegin, error) {
	if len(iter.frames) == 0 {
		return PartBegin{}, ErrInvalidState
	}

	f := &iter.frames[len(iter.frames)-1]
	if f.section == sectionEpilogue {
		return PartBegin{}, ErrInvalidState
	}
	if err := iter.discardSection(f, f.boundary); err != nil {
		if err == io.EOF {
			return PartBegin{}, ErrTruncatedMultipart
		}
		return PartBegin{}, err
	}

	offset := iter.Offset()
	raw, kind, err := iter.consumeDelimiter(f.boundary)
	if err != nil {
		return PartBegin{}, err
	}

	f.section = sectionBody
	if kind == delimFinal {
		f.section = sectionEpilogue
	}
	f.allowBare = true
	iter.hdrValid = false
	return PartBegin{
		Final:           kind == delimFinal,
		RawDelimiter:    raw,
		DelimiterOffset: offset,
	}, nil
}

// ExitMultipart finishes the current multipart frame, discarding unread bytes.
// The frame is popped even when the input ends without a close-delimiter, so the
// iterator stays usable; that case is reported as ErrTruncatedMultipart.
//
// ExitMultipart returns ErrInvalidState when no frame is open.
func (iter *Iter) ExitMultipart() error {
	if len(iter.frames) == 0 {
		return ErrInvalidState
	}

	truncated := false
	f := &iter.frames[len(iter.frames)-1]
	for f.section != sectionEpilogue {
		if err := iter.discardSection(f, f.boundary); err != nil {
			if err == io.EOF {
				truncated = true
				break
			}
			return err
		}

		_, kind, err := iter.consumeDelimiter(f.boundary)
		if err != nil {
			return err
		}
		f.section = sectionBody
		if kind == delimFinal {
			f.section = sectionEpilogue
		}
		f.allowBare = true
	}

	if !truncated {
		boundary, bounded := iter.sectionBoundary(f)
		if bounded {
			if err := iter.discardSection(f, boundary); err != nil && err != io.EOF {
				return err
			}
		} else if err := iter.drainRaw(); err != nil {
			return err
		}
	}

	iter.popFrame()
	if truncated {
		return ErrTruncatedMultipart
	}
	return nil
}

// popFrame drops the innermost frame. The enclosing section resumes at a
// delimiter framing start, where the inner close-delimiter may already have
// consumed the preceding line break, so bare recognition is enabled there.
func (iter *Iter) popFrame() {
	iter.frames = iter.frames[:len(iter.frames)-1]
	if n := len(iter.frames); n > 0 {
		iter.frames[n-1].allowBare = true
	}
}

// discardSection drops bytes of f's current section until the delimiter that
// ends it, without copying them anywhere. The section boundary is the frame's
// own boundary, or the enclosing frame's for an epilogue. io.EOF is returned when
// the input ends before the boundary.
func (iter *Iter) discardSection(f *frameState, boundary string) error {
	for {
		bodyLen, kind, err := iter.scanDelimiter(boundary, f.allowBare)
		if err != nil {
			return err
		}

		// Progress invariant: a scan either consumes body bytes or reports a
		// delimiter. A non-EOF peek never yields zero bytes and a candidate is
		// retained until it can be classified, so an iteration that does neither
		// would spin forever. Report the broken invariant instead.
		if bodyLen == 0 && kind == delimNone {
			return ErrInvalidState
		}

		if bodyLen > 0 {
			buf, peekErr := iter.peek()
			if peekErr != nil && peekErr != io.EOF {
				return peekErr
			}
			iter.consume(buf[:bodyLen])
			if _, discErr := iter.r.Discard(bodyLen); discErr != nil {
				return discErr
			}
			f.allowBare = false
		}

		if kind != delimNone {
			return nil
		}
	}
}

// drainRaw drops the rest of the input, which no delimiter bounds.
func (iter *Iter) drainRaw() error {
	for {
		buf, err := iter.peek()
		if len(buf) > 0 {
			iter.consume(buf)
			if _, discErr := iter.r.Discard(len(buf)); discErr != nil {
				return discErr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// Boundary returns the innermost frame's boundary, or an empty string outside a
// frame.
func (iter *Iter) Boundary() string {
	if len(iter.frames) == 0 {
		return ""
	}
	return iter.frames[len(iter.frames)-1].boundary
}

// crlf is the byte sequence counted by Lines.
var crlf = []byte("\r\n")

// consume accounts for p having been read from the input. CRLF pairs are counted
// even when the '\r' and '\n' land in different calls. An empty p leaves the
// pending flag untouched.
func (iter *Iter) consume(p []byte) {
	iter.offset += int64(len(p))
	if len(p) == 0 {
		return
	}

	start := 0
	if iter.pendingCR && p[0] == '\n' {
		iter.lines++
		start = 1
	}
	iter.lines += bytes.Count(p[start:], crlf)

	iter.pendingCR = p[len(p)-1] == '\r'
}

// delimStatus is the outcome of classifying a single delimiter candidate.
type delimStatus int

const (
	// statusNoMatch means the candidate is body bytes, not a delimiter.
	statusNoMatch delimStatus = iota
	// statusMatch means the candidate is a delimiter of the returned kind.
	statusMatch
	// statusNeedMore means more buffered input is required to decide.
	statusNeedMore
	// statusTooLong means the delimiter line exceeds the configured limit.
	statusTooLong
)

// classifyDelimiter classifies buf, which must begin exactly at a candidate
// framing start: either a bare "--boundary", or a newline followed by it.
//
// On statusMatch it returns the kind and the number of leading bytes that form
// the delimiter. For delimPart that span ends after the terminating line break;
// for delimFinal it ends after the closing "--" and any transport padding, so
// the caller may still consume an optional trailing line break. limit bounds the
// whole delimiter line and atEOF reports that buf is the entire remaining input.
func classifyDelimiter(buf []byte, dash string, limit int, atEOF bool) (delimKind, int, delimStatus) {
	framing := 0
	switch {
	case bytes.HasPrefix(buf, []byte("\r\n"+dash)):
		framing = 2
	case bytes.HasPrefix(buf, []byte("\n"+dash)):
		framing = 1
	case bytes.HasPrefix(buf, []byte(dash)):
		framing = 0
	default:
		return delimNone, 0, statusNoMatch
	}

	rest := buf[framing+len(dash):]

	pad := 0
	for pad < len(rest) && (rest[pad] == ' ' || rest[pad] == '\t') {
		pad++
	}

	lineLen := framing + len(dash) + pad
	if lineLen > limit {
		return delimNone, 0, statusTooLong
	}

	if pad == len(rest) {
		if atEOF {
			return delimNone, 0, statusNoMatch
		}
		// A line that already fills the limit cannot take a terminator.
		if lineLen >= limit {
			return delimNone, 0, statusTooLong
		}
		return delimNone, 0, statusNeedMore
	}

	switch rest[pad] {
	case '\n':
		if lineLen+1 > limit {
			return delimNone, 0, statusTooLong
		}
		return delimPart, framing + len(dash) + pad + 1, statusMatch

	case '\r':
		if pad+1 >= len(rest) {
			if atEOF {
				return delimNone, 0, statusNoMatch
			}
			return delimNone, 0, statusNeedMore
		}
		if rest[pad+1] != '\n' {
			return delimNone, 0, statusNoMatch
		}
		if lineLen+2 > limit {
			return delimNone, 0, statusTooLong
		}
		return delimPart, framing + len(dash) + pad + 2, statusMatch

	case '-':
		// A close-delimiter is dash-boundary "--" without padding in between.
		if pad != 0 {
			return delimNone, 0, statusNoMatch
		}
		if pad+1 >= len(rest) {
			if atEOF {
				return delimNone, 0, statusNoMatch
			}
			return delimNone, 0, statusNeedMore
		}
		if rest[pad+1] != '-' {
			return delimNone, 0, statusNoMatch
		}
		core := framing + len(dash) + 2
		if core > limit {
			return delimNone, 0, statusTooLong
		}

		// Only linear whitespace may follow the closing "--", and the line must
		// end there or at the end of the input. Anything else is body bytes, not
		// a close-delimiter.
		tail := rest[pad+2:]
		pad2 := 0
		for pad2 < len(tail) && (tail[pad2] == ' ' || tail[pad2] == '\t') {
			pad2++
		}
		if core+pad2 > limit {
			return delimNone, 0, statusTooLong
		}
		if pad2 == len(tail) {
			if atEOF {
				return delimFinal, core, statusMatch
			}
			return delimNone, 0, statusNeedMore
		}
		switch tail[pad2] {
		case '\n':
			if core+pad2+1 > limit {
				return delimNone, 0, statusTooLong
			}
			return delimFinal, core, statusMatch
		case '\r':
			if pad2+1 >= len(tail) {
				if atEOF {
					return delimNone, 0, statusNoMatch
				}
				return delimNone, 0, statusNeedMore
			}
			if tail[pad2+1] != '\n' {
				return delimNone, 0, statusNoMatch
			}
			if core+pad2+2 > limit {
				return delimNone, 0, statusTooLong
			}
			return delimFinal, core, statusMatch
		}
		return delimNone, 0, statusNoMatch
	}

	return delimNone, 0, statusNoMatch
}

// delimiterWindow is the number of bytes inspected at once when classifying a
// delimiter. Reset guarantees the input buffer is at least maxDelimiterLineSize
// bytes, so the whole delimiter line limit is always visible in one peek.
//
// Looking further than the limit would accept a line the limit is meant to
// reject, and looking less would classify a legal padded delimiter as body.
func (iter *Iter) delimiterWindow() int {
	return iter.maxDelimiterLineSize
}

// retainedSuffix returns the length of the longest suffix of buf that could be
// the beginning of a delimiter split by a buffer refill.
func retainedSuffix(buf []byte, dash string) int {
	p1 := []byte("\r\n" + dash)
	p2 := []byte("\n" + dash)

	max := len(p1)
	if len(buf) < max {
		max = len(buf)
	}
	for l := max; l > 0; l-- {
		suffix := buf[len(buf)-l:]
		if bytes.HasPrefix(p1, suffix) || bytes.HasPrefix(p2, suffix) {
			return l
		}
	}
	return 0
}

// peek returns up to delimiterWindow buffered bytes without consuming them.
// A nil error means the window is full; io.EOF means buf is all that remains.
// Any other error is returned as-is so a failing reader cannot spin the scanner.
func (iter *Iter) peek() ([]byte, error) {
	b, err := iter.r.Peek(iter.delimiterWindow())
	if err == bufio.ErrBufferFull {
		return b, nil
	}
	return b, err
}

// scanDelimiter reports where the next delimiter begins relative to the current
// position, without consuming anything.
//
// bodyLen is the number of leading bytes that are body. When kind is delimNone
// the caller should consume bodyLen bytes and call again, or stop on io.EOF;
// kind is never a delimiter at that point. allowBare permits a delimiter with no
// preceding newline, which is valid only at the very start of a section.
//
// The scanner peeks the input buffer only; it never relays body bytes through a
// scratch buffer. An undecidable candidate is retained from its framing start,
// so the caller makes progress before a refill. A candidate that fills the
// window without resolving cannot grow further inside the buffer and is
// reported as ErrDelimiterTooLong.
func (iter *Iter) scanDelimiter(boundary string, allowBare bool) (bodyLen int, kind delimKind, err error) {
	dash := "--" + boundary
	dashBytes := []byte(dash)
	window := iter.delimiterWindow()

	buf, peekErr := iter.peek()
	atEOF := peekErr == io.EOF
	if peekErr != nil && !atEOF {
		return 0, delimNone, peekErr
	}
	if len(buf) == 0 {
		if atEOF {
			return 0, delimNone, io.EOF
		}
		return 0, delimNone, nil
	}

	for from := 0; ; {
		k := bytes.Index(buf[from:], dashBytes)
		if k < 0 {
			break
		}
		k += from

		framing := -1
		switch {
		case allowBare && k == 0:
			framing = 0
		case k >= 2 && buf[k-2] == '\r' && buf[k-1] == '\n':
			framing = k - 2
		case k >= 1 && buf[k-1] == '\n':
			framing = k - 1
		}
		if framing < 0 {
			from = k + 1
			continue
		}

		hit, _, status := classifyDelimiter(buf[framing:], dash, iter.maxDelimiterLineSize, atEOF)
		switch status {
		case statusMatch:
			return framing, hit, nil
		case statusTooLong:
			return 0, delimNone, ErrDelimiterTooLong
		case statusNeedMore:
			if framing > 0 {
				return framing, delimNone, nil
			}
			if !atEOF && len(buf) >= window {
				return 0, delimNone, ErrDelimiterTooLong
			}
			return 0, delimNone, nil
		default:
			from = k + 1
		}
	}

	if atEOF {
		return len(buf), delimNone, nil
	}

	keep := retainedSuffix(buf, dash)
	if allowBare && len(buf) < len(dashBytes) && bytes.HasPrefix(dashBytes, buf) {
		keep = len(buf)
	}
	if keep >= len(buf) {
		return 0, delimNone, nil
	}
	return len(buf) - keep, delimNone, nil
}

// consumeDelimiter consumes the delimiter at the current position, which a prior
// scanDelimiter call must have reported. It returns the framing bytes in scratch
// storage and their kind. For a close-delimiter it also consumes trailing
// transport padding and an optional line break.
func (iter *Iter) consumeDelimiter(boundary string) (raw []byte, kind delimKind, err error) {
	dash := "--" + boundary

	buf, peekErr := iter.peek()
	atEOF := peekErr == io.EOF
	if peekErr != nil && !atEOF {
		return nil, delimNone, peekErr
	}
	kind, core, status := classifyDelimiter(buf, dash, iter.maxDelimiterLineSize, atEOF)
	switch status {
	case statusMatch:
	case statusTooLong:
		return nil, delimNone, ErrDelimiterTooLong
	default:
		return nil, delimNone, ErrInvalidState
	}

	// Copy the framing out of the peek window before discarding it. This reuses
	// the scratch capacity across calls and copies each framing byte once.
	iter.delimScratch = append(iter.delimScratch[:0], buf[:core]...)
	iter.consume(iter.delimScratch)
	if _, err := iter.r.Discard(core); err != nil {
		return nil, kind, err
	}

	if kind == delimFinal {
		iter.delimScratch, err = iter.consumeFinalTail(iter.delimScratch)
		if err != nil {
			return nil, kind, err
		}
	}
	return iter.delimScratch, kind, nil
}

// consumeFinalTail consumes the transport padding and optional line break that
// may follow a close-delimiter, appending them to raw. Padding and the line
// break together count against the delimiter-line limit.
func (iter *Iter) consumeFinalTail(raw []byte) ([]byte, error) {
	for {
		buf, peekErr := iter.peek()
		if peekErr != nil && peekErr != io.EOF {
			return raw, peekErr
		}

		n := 0
		for n < len(buf) && (buf[n] == ' ' || buf[n] == '\t') {
			n++
		}
		if n > 0 {
			if len(raw)+n > iter.maxDelimiterLineSize {
				return raw, ErrDelimiterTooLong
			}
			raw = append(raw, buf[:n]...)
			iter.consume(buf[:n])
			if _, err := iter.r.Discard(n); err != nil {
				return raw, err
			}
			continue
		}

		// No padding: a line break ends the framing, otherwise the input is done.
		end := 0
		switch {
		case len(buf) >= 2 && buf[0] == '\r' && buf[1] == '\n':
			end = 2
		case len(buf) >= 1 && buf[0] == '\n':
			end = 1
		}
		if end == 0 {
			return raw, nil
		}
		if len(raw)+end > iter.maxDelimiterLineSize {
			return raw, ErrDelimiterTooLong
		}
		raw = append(raw, buf[:end]...)
		iter.consume(buf[:end])
		if _, err := iter.r.Discard(end); err != nil {
			return raw, err
		}
		return raw, nil
	}
}
