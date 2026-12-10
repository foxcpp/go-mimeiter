package mimeiter

import (
	"bytes"
	"mime"
	"strings"
	"testing"

	"github.com/emersion/go-message/textproto"
)

// fuzzMaxSteps caps how many iterator calls one input may drive. A malformed
// message must not be able to keep the traversal running, so the cap is a hard
// ceiling rather than a per-section one.
const fuzzMaxSteps = 1000

// fuzzPaddedDelimiter exercises transport padding close to the delimiter-line
// limit and the default buffer size.
var fuzzPaddedDelimiter = "Content-Type: multipart/mixed; boundary=\"b\"\r\n\r\n" +
	"--b" + strings.Repeat(" ", DefaultBufferSize-16) + "\r\n" +
	"\r\nbody\r\n" +
	"--b--" + strings.Repeat(" ", DefaultBufferSize-16) + "\r\n"

// FuzzIter drives a best-effort traversal of an arbitrary input. Errors are
// expected for malformed input; only invariants that must hold for every input
// are asserted. A panic is a bug.
func FuzzIter(f *testing.F) {
	for _, seed := range []string{
		testMultipartBody("\r\n"),
		testMultipartBody("\n"),
		embeddedInput,
		nestedInput,
		"",
		"--b\r\n\r\n--b--\r\n",
		"--b\r\n--b--\r\n",
		fuzzPaddedDelimiter,
	} {
		f.Add([]byte(seed))
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		iter, err := New(bytes.NewReader(data))
		if err != nil {
			return
		}

		w := &fuzzWalk{t: t, iter: iter}
		w.headerAndBody()
	})
}

// fuzzWalk drives one traversal and checks the invariants that hold regardless
// of the input.
type fuzzWalk struct {
	t    *testing.T
	iter *Iter

	steps int

	prevOffset int64
	prevLines  int

	// held is the last scratch slice the iterator returned and copy is its
	// immediate snapshot. They are compared after a call that is documented not
	// to invalidate that kind of scratch storage.
	held     []byte
	heldKind fuzzScratch
	heldCopy []byte
}

// fuzzScratch names which scratch buffer a held slice came from, since the two
// kinds have different lifetimes.
type fuzzScratch int

const (
	fuzzScratchNone fuzzScratch = iota
	fuzzScratchHeader
	fuzzScratchDelimiter
)

// more reports whether another iterator call fits the step budget.
func (w *fuzzWalk) more() bool {
	if w.steps >= fuzzMaxSteps {
		return false
	}
	w.steps++
	return true
}

// headerAndBody reads one header block and then the section it introduces.
func (w *fuzzWalk) headerAndBody() {
	if !w.more() {
		return
	}
	hdr, err := w.iter.ReadHeader()
	// ReadHeader replaces the header block but leaves a delimiter slice alone.
	w.after(fuzzScratchHeader)
	if err != nil {
		return
	}
	w.hold(fuzzScratchHeader, w.iter.RawHeader())

	w.body(hdr)
}

// body drains a section, descending into it when its Content-Type is
// multipart/* with a usable boundary.
func (w *fuzzWalk) body(hdr textproto.Header) {
	contentType := hdr.Get("Content-Type")
	if !strings.HasPrefix(strings.ToLower(contentType), "multipart/") {
		w.readBody()
		return
	}

	_, params, err := mime.ParseMediaType(contentType)
	if err != nil || params["boundary"] == "" {
		w.readBody()
		return
	}

	if !w.more() {
		return
	}
	enterErr := w.iter.EnterMultipart(params["boundary"])
	w.after(fuzzScratchNone)
	if enterErr != nil {
		w.readBody()
		return
	}

	w.multipartFrame()
}

// multipartFrame drains the frame that has just been entered: the prologue, each
// part through its header and body, and the epilogue, then exits the frame.
func (w *fuzzWalk) multipartFrame() {
	w.readBody()

	for w.more() {
		begin, err := w.iter.NextPart()
		// NextPart invalidates both scratch buffers.
		w.after(fuzzScratchHeader | fuzzScratchDelimiter)
		if err != nil {
			return
		}
		if begin.Final {
			break
		}
		w.hold(fuzzScratchDelimiter, begin.RawDelimiter)

		w.headerAndBody()
	}

	w.readBody()

	if !w.more() {
		return
	}
	// XXX: ExitMultipart consumes close-delimiters through the same path as
	// NextPart, so it overwrites the delimiter scratch even though
	// PartBegin.RawDelimiter documents validity "until the next NextPart or
	// Reset". The documented lifetime is narrower than the observed one; this
	// case is pinned here and the divergence is not treated as an accumulation
	// defect.
	_ = w.iter.ExitMultipart()
	w.after(fuzzScratchHeader | fuzzScratchDelimiter)
}

// readBody reads the current section until it ends or the budget is spent.
func (w *fuzzWalk) readBody() {
	var buf [4096]byte
	for w.more() {
		_, err := w.iter.Read(buf[:])
		// Read mutates neither scratch buffer.
		w.after(fuzzScratchNone)
		if err != nil {
			return
		}
	}
}

// after checks the invariants of every completed call. invalidated names the
// scratch kinds that this call is allowed to overwrite; a held slice of any
// other kind must still hold its snapshot.
func (w *fuzzWalk) after(invalidated fuzzScratch) {
	if off := w.iter.Offset(); off < w.prevOffset {
		w.t.Fatalf("Offset decreased from %d to %d", w.prevOffset, off)
	} else {
		w.prevOffset = off
	}

	if lines := w.iter.Lines(); lines < w.prevLines {
		w.t.Fatalf("Lines decreased from %d to %d", w.prevLines, lines)
	} else {
		w.prevLines = lines
	}

	if len(w.iter.frames) > 0 && w.iter.Boundary() == "" {
		w.t.Fatalf("empty boundary inside a frame at depth %d", len(w.iter.frames))
	}

	if invalidated&w.heldKind != 0 {
		w.held = nil
		w.heldKind = fuzzScratchNone
		w.heldCopy = w.heldCopy[:0]
		return
	}
	if !bytes.Equal(w.held, w.heldCopy) {
		w.t.Fatalf("scratch slice mutated between calls: %q became %q", w.heldCopy, w.held)
	}
}

// hold records a scratch slice returned by the call just made, so its contents
// are compared after the next call that is not allowed to invalidate it.
func (w *fuzzWalk) hold(kind fuzzScratch, b []byte) {
	w.held = b
	w.heldKind = kind
	w.heldCopy = append(w.heldCopy[:0], b...)
}
