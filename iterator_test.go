package mimeiter

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"mime"
	"strings"
	"testing"

	"github.com/emersion/go-message/textproto"
	"github.com/stretchr/testify/require"
)

// readerView exposes the current reader for tests without exporting internals.
func (iter *Iter) readerView() *bufio.Reader {
	return iter.r
}

var longLine = strings.Repeat("\n\n\r\r\r\n\r\000", (1<<20)/8)

func testMultipartBody(sep string) string {
	testBody := `
This is a multi-part message.  This line is ignored.
--MyBoundary
Header1: value1
HEADER2: value2
foo-bar: baz

My value
The end.
--MyBoundary
name: bigsection

[longline]
--MyBoundary
Header1: value1b
HEADER2: value2b
foo-bar: bazb

Line 1
Line 2
Line 3 ends in a newline, but just one.

--MyBoundary

never read data
--MyBoundary--


useless trailer
`
	testBody = strings.ReplaceAll(testBody, "\n", sep)
	return strings.Replace(testBody, "[longline]", longLine, 1)
}

func TestMultipart(t *testing.T) {
	bodyReader := strings.NewReader(testMultipartBody("\r\n"))
	testMultipart(t, bodyReader, false)
}

func TestMultipartOnlyNewlines(t *testing.T) {
	bodyReader := strings.NewReader(testMultipartBody("\n"))
	testMultipart(t, bodyReader, true)
}

func TestMultipartSlowInput(t *testing.T) {
	bodyReader := strings.NewReader(testMultipartBody("\r\n"))
	testMultipart(t, &slowReader{bodyReader}, false)
}

// slowReader delivers at most one input byte per Read, forcing the delimiter
// scanner to rebuild every candidate across many buffer refills.
type slowReader struct {
	r io.Reader
}

func (r *slowReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	n, err := r.r.Read(p[:1])
	return n, err
}

func testMultipart(t *testing.T, r io.Reader, onlyNewlines bool) {
	t.Parallel()

	iter, err := New(r)
	require.NoError(t, err)
	require.NoError(t, iter.EnterMultipart("MyBoundary"))

	buf := new(bytes.Buffer)

	// Part1
	begin, err := iter.NextPart()
	require.NoError(t, err)
	require.False(t, begin.Final)

	hdr, err := iter.ReadHeader()
	require.NoError(t, err)
	require.Equal(t, hdr.Get("Header1"), "value1", "part.Header.Get(Header1) is not value1")
	require.Equal(t, hdr.Get("foo-bar"), "baz", "part.Header.Get(foo-bar) is not baz")
	require.Equal(t, hdr.Get("Foo-Bar"), "baz", "part.Header.Get(Foo-Bar) is not baz")
	buf.Reset()
	_, err = io.Copy(buf, iter)
	require.NoError(t, err)

	adjustNewlines := func(s string) string {
		if onlyNewlines {
			return strings.ReplaceAll(s, "\r\n", "\n")
		}
		return s
	}

	require.Equal(t, adjustNewlines("My value\r\nThe end."), buf.String(), "Value of first part")

	// Part2
	begin, err = iter.NextPart()
	require.NoError(t, err)
	require.False(t, begin.Final)

	hdr, err = iter.ReadHeader()
	require.NoError(t, err)
	require.Equal(t, hdr.Get("name"), "bigsection")

	buf.Reset()
	_, err = io.Copy(buf, iter)
	require.NoError(t, err)
	s := buf.String()
	require.Len(t, s, len(longLine))
	require.Equal(t, s, longLine, "part2 long body didn't match")
	if s != longLine {
		t.Errorf("part2 long body didn't match")
	}

	// Part3
	begin, err = iter.NextPart()
	require.NoError(t, err)
	require.False(t, begin.Final)

	hdr, err = iter.ReadHeader()
	require.NoError(t, err)
	require.Equal(t, hdr.Get("foo-bar"), "bazb", "part.Header.Get(foo-bar) is not bazb")

	buf.Reset()
	_, err = io.Copy(buf, iter)
	require.NoError(t, err)
	require.Equal(
		t,
		adjustNewlines("Line 1\r\nLine 2\r\nLine 3 ends in a newline, but just one.\r\n"),
		buf.String(),
		"body of part 3",
	)

	// Part4
	begin, err = iter.NextPart()
	require.NoError(t, err)
	require.False(t, begin.Final)

	// Non-existent part5
	begin, err = iter.NextPart()
	require.NoError(t, err)
	require.True(t, begin.Final)

	require.NoError(t, iter.ExitMultipart())
}

// onePartMultipart builds a root multipart/mixed message holding a single
// text/plain part whose body is bodySize bytes.
func onePartMultipart(bodySize int) string {
	return "Content-Type: multipart/mixed; boundary=\"b\"\r\n\r\n" +
		"--b\r\n" +
		"Content-Type: text/plain\r\n" +
		"\r\n" +
		strings.Repeat("x", bodySize) +
		"\r\n--b--\r\n"
}

// drainOnePart walks one part, reads its body through Read to its end, then
// advances past the close-delimiter.
func drainOnePart(input string) error {
	iter, err := NewFromPool(strings.NewReader(input))
	if err != nil {
		return err
	}
	defer iter.Free()

	if _, err := iter.ReadHeader(); err != nil {
		return err
	}
	if err := iter.EnterMultipart("b"); err != nil {
		return err
	}

	begin, err := iter.NextPart()
	if err != nil {
		return err
	}
	if begin.Final {
		return errors.New("close-delimiter before the single part")
	}
	if _, err := iter.ReadHeader(); err != nil {
		return err
	}
	if _, err := io.Copy(io.Discard, iter); err != nil {
		return err
	}

	begin, err = iter.NextPart()
	if err != nil {
		return err
	}
	if !begin.Final {
		return errors.New("missing close-delimiter after the single part")
	}
	return iter.ExitMultipart()
}

// skipOnePart reads the single part header and lets NextPart discard the body
// without it ever reaching Read.
func skipOnePart(input string) error {
	iter, err := NewFromPool(strings.NewReader(input))
	if err != nil {
		return err
	}
	defer iter.Free()

	if _, err := iter.ReadHeader(); err != nil {
		return err
	}
	if err := iter.EnterMultipart("b"); err != nil {
		return err
	}

	begin, err := iter.NextPart()
	if err != nil {
		return err
	}
	if begin.Final {
		return errors.New("close-delimiter before the single part")
	}
	if _, err := iter.ReadHeader(); err != nil {
		return err
	}

	// The unread body is discarded here rather than streamed out.
	begin, err = iter.NextPart()
	if err != nil {
		return err
	}
	if !begin.Final {
		return errors.New("missing close-delimiter after the single part")
	}
	return iter.ExitMultipart()
}

// allocSlack is the growth allowed between a 1 KiB body and a 1 MiB body. The
// streaming path allocates only the iterator, its buffer, the header scratch and
// the parsed header, so the two sizes measure equal; the slack absorbs run-to-run
// noise from the allocation counter without admitting a per-byte or per-chunk
// allocation, which would add hundreds of allocations for a thousandfold body.
const allocSlack = 2

// TestStreamingAllocsIndependentOfBodySize pins that draining a body does not
// accumulate it: a thousandfold larger body must not cost proportionally more
// allocations.
func TestStreamingAllocsIndependentOfBodySize(t *testing.T) {
	small := onePartMultipart(1 << 10)
	large := onePartMultipart(1 << 20)

	measure := func(input string) float64 {
		return testing.AllocsPerRun(10, func() {
			if err := drainOnePart(input); err != nil {
				t.Fatalf("drain: %v", err)
			}
		})
	}

	smallAllocs := measure(small)
	largeAllocs := measure(large)
	t.Logf("streaming allocations: 1 KiB body = %.0f, 1 MiB body = %.0f", smallAllocs, largeAllocs)

	require.LessOrEqual(t, largeAllocs, smallAllocs+allocSlack,
		"draining a 1 MiB body must not allocate more than a 1 KiB body plus slack")
}

// TestSkippingAllocsIndependentOfBodySize pins that NextPart discards an unread
// body without buffering it: skipping a thousandfold larger body must not cost
// proportionally more allocations.
func TestSkippingAllocsIndependentOfBodySize(t *testing.T) {
	small := onePartMultipart(1 << 10)
	large := onePartMultipart(1 << 20)

	measure := func(input string) float64 {
		return testing.AllocsPerRun(10, func() {
			if err := skipOnePart(input); err != nil {
				t.Fatalf("skip: %v", err)
			}
		})
	}

	smallAllocs := measure(small)
	largeAllocs := measure(large)
	t.Logf("skipping allocations: 1 KiB body = %.0f, 1 MiB body = %.0f", smallAllocs, largeAllocs)

	require.LessOrEqual(t, largeAllocs, smallAllocs+allocSlack,
		"skipping a 1 MiB body must not allocate more than skipping a 1 KiB body plus slack")
}

func TestShortBufferRejected(t *testing.T) {
	short := bufio.NewReaderSize(strings.NewReader("x"), MinBufferSize-1)
	_, err := New(short, WithMaxDelimiterLineSize(MinBufferSize))
	require.ErrorIs(t, err, ErrInvalidLimit)
}

// TestLimitAboveDefaultBuffer pins that WithMaxDelimiterLineSize is not silently
// capped: a limit larger than DefaultBufferSize must be honoured, which means
// an iterator-owned buffer grows to cover it.
func TestLimitAboveDefaultBuffer(t *testing.T) {
	const limit = 4 * DefaultBufferSize
	pad := strings.Repeat(" ", limit-5)
	input := "--b" + pad + "\r\nbody\r\n--b--\r\n"

	iter, err := New(strings.NewReader(input), WithMaxDelimiterLineSize(limit))
	require.NoError(t, err)
	require.GreaterOrEqual(t, iter.readerView().Size(), limit)

	body, kind, raw, err := scanStep(t, iter, "b", true)
	require.NoError(t, err)
	require.Empty(t, body)
	require.Equal(t, delimPart, kind)
	require.Equal(t, "--b"+pad+"\r\n", string(raw))
}

// TestBorrowedBufferBelowLimitRejected pins the other half of the contract: a
// caller buffer smaller than the configured limit cannot classify a legal
// delimiter, so it is rejected rather than silently narrowing the limit.
func TestBorrowedBufferBelowLimitRejected(t *testing.T) {
	const limit = 2 * DefaultBufferSize
	br := bufio.NewReaderSize(strings.NewReader("x"), DefaultBufferSize)
	_, err := New(br, WithMaxDelimiterLineSize(limit))
	require.ErrorIs(t, err, ErrInvalidLimit)
}

func TestResetDoesNotMutateCallerBuffer(t *testing.T) {
	// The caller's reader already holds buffered bytes; a Reset must not repoint
	// it, or those bytes are lost.
	caller := bufio.NewReaderSize(strings.NewReader("A: v\r\n\r\nbody"), DefaultBufferSize)
	_, err := caller.Peek(1)
	require.NoError(t, err)

	iter, err := NewFromPool(caller)
	require.NoError(t, err)
	require.Same(t, caller, iter.readerView())

	// Switching to a raw reader must move off the caller's buffer, not re-Reset it.
	require.NoError(t, iter.Reset(strings.NewReader("other")))
	require.NotSame(t, caller, iter.readerView())

	// The caller's buffer must still have its buffered bytes and its own source.
	got, err := caller.Peek(1)
	require.NoError(t, err)
	require.Equal(t, "A", string(got))

	// Re-adopting works again.
	require.NoError(t, iter.Reset(caller))
	require.Same(t, caller, iter.readerView())
}

func TestFreeReleasesAdoptedReader(t *testing.T) {
	caller := bufio.NewReaderSize(strings.NewReader("A: v\r\n\r\nbody"), DefaultBufferSize)
	iter, err := NewFromPool(caller)
	require.NoError(t, err)
	iter.Free()

	// A pooled iterator handed out for a new message must not still be pointed at
	// the previous message's caller buffer.
	other, err := NewFromPool(strings.NewReader("B: w\r\n\r\nbody"))
	require.NoError(t, err)
	require.NotSame(t, caller, other.readerView())
	other.Free()
}

// TestFreeDropsOversizedBuffer pins that a buffer grown for a raised
// delimiter-line limit is not retained by the pool: it is dropped so the next
// Reset allocates at its own size, while a default-sized buffer is kept.
func TestFreeDropsOversizedBuffer(t *testing.T) {
	const limit = 2 * DefaultBufferSize

	iter, err := NewFromPool(strings.NewReader("x"), WithMaxDelimiterLineSize(limit))
	require.NoError(t, err)
	require.GreaterOrEqual(t, iter.owned.Size(), limit)
	iter.Free()
	require.Nil(t, iter.owned)

	iter, err = NewFromPool(strings.NewReader("x"))
	require.NoError(t, err)
	require.NotNil(t, iter.owned)
	iter.Free()
	require.NotNil(t, iter.owned, "a default-sized buffer is reused by the pool")
}

func TestDelimiterLineLimitBelowBufferFloorRejected(t *testing.T) {
	_, err := New(strings.NewReader("x"), WithMaxDelimiterLineSize(MinBufferSize-1))
	require.ErrorIs(t, err, ErrInvalidLimit)
}

// TestBufferSizeCoversMaxRetention pins the progress guarantee: a candidate that
// spans a refill is retained up to maxRetention bytes, so the classification
// window must leave at least one further byte to advance on.
func TestBufferSizeCoversMaxRetention(t *testing.T) {
	require.Greater(t, MinBufferSize, maxRetention)
}

// scanStep drives the scanner without the public API. It repeatedly asks for a
// delimiter, consumes the body bytes that precede it, then consumes the
// delimiter itself. body accumulates every body byte seen, including bytes
// produced across buffer refills. allowBare stays in force until a body byte is
// consumed, so a candidate straddling a refill at the section start is still
// eligible.
func scanStep(t *testing.T, iter *Iter, boundary string, allowBare bool) (body []byte, kind delimKind, raw []byte, err error) {
	t.Helper()

	bare := allowBare
	for {
		bodyLen, k, scanErr := iter.scanDelimiter(boundary, bare)
		if scanErr != nil {
			return body, k, nil, scanErr
		}

		if bodyLen > 0 {
			b := make([]byte, bodyLen)
			if _, err := io.ReadFull(iter.r, b); err != nil {
				t.Fatalf("read body: %v", err)
			}
			iter.consume(b)
			body = append(body, b...)
			bare = false
		}

		if k == delimNone {
			if bodyLen == 0 {
				return body, delimNone, nil, io.EOF
			}
			continue
		}

		raw, kind, err = iter.consumeDelimiter(boundary)
		return body, kind, raw, err
	}
}

// chunkReader returns one byte per Read to force repeated buffer refills.
type chunkReader struct {
	data string
}

func (r *chunkReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	p[0] = r.data[0]
	r.data = r.data[1:]
	return 1, nil
}

func TestDelimiterStrictRecognition(t *testing.T) {
	const input = "--b\r\n\r\nbody--bExtra\r\n\r\nmore\r\n--b  \r\n\r\nlast\r\n--b--\r\n"
	iter, err := New(strings.NewReader(input))
	require.NoError(t, err)

	body, kind, raw, err := scanStep(t, iter, "b", true)
	require.NoError(t, err)
	require.Empty(t, body)
	require.Equal(t, delimPart, kind)
	require.Equal(t, "--b\r\n", string(raw))

	// "--bExtra" is mid-line: it must stay body. The padded delimiter is
	// recognized and its padding is part of the framing bytes.
	body, kind, raw, err = scanStep(t, iter, "b", false)
	require.NoError(t, err)
	require.Equal(t, "\r\nbody--bExtra\r\n\r\nmore", string(body))
	require.Equal(t, delimPart, kind)
	require.Equal(t, "\r\n--b  \r\n", string(raw))

	body, kind, raw, err = scanStep(t, iter, "b", true)
	require.NoError(t, err)
	require.Equal(t, "\r\nlast", string(body))
	require.Equal(t, delimFinal, kind)
	require.Equal(t, "\r\n--b--\r\n", string(raw))
}

func TestDelimiterRequiresLineStart(t *testing.T) {
	t.Run("mid-line", func(t *testing.T) {
		iter, err := New(strings.NewReader("x--b\r\n--b\r\n"))
		require.NoError(t, err)

		body, kind, raw, err := scanStep(t, iter, "b", true)
		require.NoError(t, err)
		require.Equal(t, "x--b", string(body))
		require.Equal(t, delimPart, kind)
		require.Equal(t, "\r\n--b\r\n", string(raw))
	})

	t.Run("chunk starts with dash-boundary", func(t *testing.T) {
		// allowBare=false models a pointer sitting mid-line, so a leading
		// "--b" cannot be a delimiter.
		iter, err := New(strings.NewReader("--b\r\n\r\n--b\r\n"))
		require.NoError(t, err)

		body, kind, raw, err := scanStep(t, iter, "b", false)
		require.NoError(t, err)
		require.Equal(t, "--b\r\n", string(body))
		require.Equal(t, delimPart, kind)
		require.Equal(t, "\r\n--b\r\n", string(raw))
	})
}

func TestDelimiterLongestNewline(t *testing.T) {
	iter, err := New(strings.NewReader("body\r\r\n--b\r\n"))
	require.NoError(t, err)

	body, kind, raw, err := scanStep(t, iter, "b", false)
	require.NoError(t, err)
	require.Equal(t, "body\r", string(body))
	require.Equal(t, delimPart, kind)
	require.Equal(t, "\r\n--b\r\n", string(raw))
}

func TestDelimiterFinalAtEOF(t *testing.T) {
	t.Run("no trailing line break", func(t *testing.T) {
		iter, err := New(strings.NewReader("--b--"))
		require.NoError(t, err)

		body, kind, raw, err := scanStep(t, iter, "b", true)
		require.NoError(t, err)
		require.Empty(t, body)
		require.Equal(t, delimFinal, kind)
		require.Equal(t, "--b--", string(raw))
	})

	t.Run("trailing CRLF included", func(t *testing.T) {
		iter, err := New(strings.NewReader("--b--\r\n"))
		require.NoError(t, err)

		_, kind, raw, err := scanStep(t, iter, "b", true)
		require.NoError(t, err)
		require.Equal(t, delimFinal, kind)
		require.Equal(t, "--b--\r\n", string(raw))
	})

	t.Run("trailing padding at EOF", func(t *testing.T) {
		iter, err := New(strings.NewReader("--b--  "))
		require.NoError(t, err)

		_, kind, raw, err := scanStep(t, iter, "b", true)
		require.NoError(t, err)
		require.Equal(t, delimFinal, kind)
		require.Equal(t, "--b--  ", string(raw))
	})

	// A close-delimiter must end at linear whitespace, a line break, or the end
	// of the input. Anything else after the closing "--" is body bytes.
	t.Run("junk after closing dashes is body", func(t *testing.T) {
		iter, err := New(strings.NewReader("--b--junk\r\n--b--\r\n"))
		require.NoError(t, err)

		body, kind, raw, err := scanStep(t, iter, "b", true)
		require.NoError(t, err)
		require.Equal(t, delimFinal, kind)
		require.Equal(t, "\r\n--b--\r\n", string(raw))
		require.Equal(t, "--b--junk", string(body))
	})

	t.Run("single dash after boundary is body", func(t *testing.T) {
		iter, err := New(strings.NewReader("--b-x\r\n--b--\r\n"))
		require.NoError(t, err)

		body, kind, raw, err := scanStep(t, iter, "b", true)
		require.NoError(t, err)
		require.Equal(t, delimFinal, kind)
		require.Equal(t, "\r\n--b--\r\n", string(raw))
		require.Equal(t, "--b-x", string(body))
	})

	t.Run("lone CR after closing dashes is body", func(t *testing.T) {
		iter, err := New(strings.NewReader("--b--\rjunk\r\n--b--\r\n"))
		require.NoError(t, err)

		body, kind, raw, err := scanStep(t, iter, "b", true)
		require.NoError(t, err)
		require.Equal(t, delimFinal, kind)
		require.Equal(t, "\r\n--b--\r\n", string(raw))
		require.Equal(t, "--b--\rjunk", string(body))
	})

	t.Run("padding after closing dashes belongs to framing", func(t *testing.T) {
		iter, err := New(strings.NewReader("--b-- \t \r\n"))
		require.NoError(t, err)

		_, kind, raw, err := scanStep(t, iter, "b", true)
		require.NoError(t, err)
		require.Equal(t, delimFinal, kind)
		require.Equal(t, "--b-- \t \r\n", string(raw))
	})
}

func TestDelimiterAtMaxBoundaryAcrossRefill(t *testing.T) {
	b := strings.Repeat("z", maxBoundaryLen)
	input := "--" + b + "\r\n\r\nx\r\n--" + b + "--\r\n"
	// The classification window is the delimiter-line limit, and the buffer must
	// cover that window, so a minimal buffer is paired with a minimal limit.
	reader := bufio.NewReaderSize(&chunkReader{data: input}, MinBufferSize)
	iter, err := New(reader, WithMaxDelimiterLineSize(MinBufferSize))
	require.NoError(t, err)

	body, kind, raw, err := scanStep(t, iter, b, true)
	require.NoError(t, err)
	require.Empty(t, body)
	require.Equal(t, delimPart, kind)
	require.Equal(t, "--"+b+"\r\n", string(raw))

	body, kind, raw, err = scanStep(t, iter, b, true)
	require.NoError(t, err)
	require.Equal(t, "\r\nx", string(body))
	require.Equal(t, delimFinal, kind)
	require.Equal(t, "\r\n--"+b+"--\r\n", string(raw))
}

func TestDelimiterPaddingLimit(t *testing.T) {
	t.Run("padding beyond the limit", func(t *testing.T) {
		input := "--b" + strings.Repeat(" ", 100) + "\r\n"
		iter, err := New(strings.NewReader(input), WithMaxDelimiterLineSize(MinBufferSize))
		require.NoError(t, err)

		_, _, _, err = scanStep(t, iter, "b", true)
		require.ErrorIs(t, err, ErrDelimiterTooLong)
	})

	t.Run("line exactly at the limit", func(t *testing.T) {
		// Leading newline absent: 2 dashes + 1 boundary byte + 71 pad + CRLF.
		input := "--b" + strings.Repeat(" ", MinBufferSize-5) + "\r\n"
		iter, err := New(strings.NewReader(input), WithMaxDelimiterLineSize(MinBufferSize))
		require.NoError(t, err)

		_, kind, raw, err := scanStep(t, iter, "b", true)
		require.NoError(t, err)
		require.Equal(t, delimPart, kind)
		require.Equal(t, input, string(raw))
	})
}

func TestEnterMultipartValidation(t *testing.T) {
	t.Run("boundary length", func(t *testing.T) {
		iter, err := New(strings.NewReader("x"))
		require.NoError(t, err)
		require.Empty(t, iter.Boundary())

		require.ErrorIs(t, iter.EnterMultipart(""), ErrInvalidBoundary)
		require.ErrorIs(t, iter.EnterMultipart(strings.Repeat("x", maxBoundaryLen+1)), ErrInvalidBoundary)
		require.Empty(t, iter.Boundary())
		require.Empty(t, iter.frames)
	})

	t.Run("duplicate of enclosing boundary", func(t *testing.T) {
		iter, err := New(strings.NewReader("x"), WithMaxNesting(2))
		require.NoError(t, err)
		iter.frames = append(iter.frames, frameState{boundary: "outer"})

		require.ErrorIs(t, iter.EnterMultipart("outer"), ErrDuplicateBoundary)
		require.Len(t, iter.frames, 1)
		require.Equal(t, "outer", iter.Boundary())
	})

	t.Run("nesting budget", func(t *testing.T) {
		iter, err := New(strings.NewReader("x"), WithMaxNesting(1))
		require.NoError(t, err)
		iter.frames = append(iter.frames, frameState{boundary: "outer"})

		require.ErrorIs(t, iter.EnterMultipart("inner"), ErrTooDeepMultipart)
		require.Len(t, iter.frames, 1)
	})

	t.Run("max length accepted", func(t *testing.T) {
		iter, err := New(strings.NewReader("x"))
		require.NoError(t, err)
		require.NoError(t, iter.EnterMultipart(strings.Repeat("x", maxBoundaryLen)))
	})

	t.Run("trailing linear whitespace trimmed", func(t *testing.T) {
		iter, err := New(strings.NewReader("x"))
		require.NoError(t, err)
		require.NoError(t, iter.EnterMultipart("b \t  "))
		require.Equal(t, "b", iter.Boundary())
	})

	t.Run("whitespace-only boundary rejected", func(t *testing.T) {
		iter, err := New(strings.NewReader("x"))
		require.NoError(t, err)
		require.ErrorIs(t, iter.EnterMultipart("  \t"), ErrInvalidBoundary)
		require.Empty(t, iter.Boundary())
	})

	t.Run("innermost frame reported", func(t *testing.T) {
		input := "--outer\r\n" +
			"Content-Type: multipart/alternative; boundary=inner\r\n" +
			"\r\n" +
			"--inner\r\n" +
			"Content-Type: text/plain\r\n" +
			"\r\n" +
			"body\r\n" +
			"--inner--\r\n" +
			"\r\n--outer--\r\n"

		iter, err := New(strings.NewReader(input), WithMaxNesting(3))
		require.NoError(t, err)

		require.NoError(t, iter.EnterMultipart("outer"))
		require.Equal(t, "outer", iter.Boundary())

		_, err = iter.NextPart()
		require.NoError(t, err)
		require.Equal(t, "outer", iter.Boundary())

		require.NoError(t, iter.EnterMultipart("inner"))
		require.Equal(t, "inner", iter.Boundary())

		require.NoError(t, iter.ExitMultipart())
		require.NoError(t, iter.ExitMultipart())
		require.Empty(t, iter.Boundary())
	})
}

func TestPrologueAndEpilogueReadable(t *testing.T) {
	const input = "pro\r\n--b\r\n\r\nbody\r\n--b--\r\nepi"
	iter, err := New(strings.NewReader(input))
	require.NoError(t, err)
	require.NoError(t, iter.EnterMultipart("b"))

	prologue, err := io.ReadAll(iter)
	require.NoError(t, err)
	require.Equal(t, "pro", string(prologue))

	begin, err := iter.NextPart()
	require.NoError(t, err)
	require.False(t, begin.Final)

	body, err := io.ReadAll(iter)
	require.NoError(t, err)
	require.Equal(t, "\r\nbody", string(body))

	begin, err = iter.NextPart()
	require.NoError(t, err)
	require.True(t, begin.Final)

	epilogue, err := io.ReadAll(iter)
	require.NoError(t, err)
	require.Equal(t, "epi", string(epilogue))

	require.NoError(t, iter.ExitMultipart())
	require.Equal(t, int64(len(input)), iter.Offset())
	require.Equal(t, bytes.Count([]byte(input), []byte("\r\n")), iter.Lines())
}

// TestNextPartReportsFraming pins that the reported span ends exactly where the
// part header begins, with the line break of the delimiter line counted as
// framing.
func TestNextPartReportsFraming(t *testing.T) {
	const input = "pro\r\n--b\r\n\r\nbody\r\n--b--\r\nepi"
	iter, err := New(strings.NewReader(input))
	require.NoError(t, err)
	require.NoError(t, iter.EnterMultipart("b"))

	_, err = io.ReadAll(iter)
	require.NoError(t, err)

	checks := []struct {
		raw   string
		final bool
	}{
		{raw: "\r\n--b\r\n"},
		{raw: "\r\n--b--\r\n", final: true},
	}
	for _, want := range checks {
		before := iter.Offset()
		begin, err := iter.NextPart()
		require.NoError(t, err)
		require.Equal(t, want.final, begin.Final)
		require.Equal(t, want.raw, string(begin.RawDelimiter))
		require.Equal(t, before, begin.DelimiterOffset)
		require.Equal(t, begin.DelimiterOffset+int64(len(begin.RawDelimiter)), iter.Offset())

		_, err = io.ReadAll(iter)
		require.NoError(t, err)
	}
}

func TestEmptyBodyBareDelimiter(t *testing.T) {
	// The first part's header is the blank line, so its body is empty and the
	// close-delimiter follows with no preceding line break of its own.
	t.Run("blank-line header", func(t *testing.T) {
		const input = "--b\r\n\r\n--b--\r\n"
		iter, err := New(strings.NewReader(input))
		require.NoError(t, err)
		require.NoError(t, iter.EnterMultipart("b"))

		begin, err := iter.NextPart()
		require.NoError(t, err)
		require.False(t, begin.Final)
		require.Equal(t, "--b\r\n", string(begin.RawDelimiter))

		n, err := iter.Read(make([]byte, 8))
		require.Zero(t, n)
		require.ErrorIs(t, err, io.EOF)

		begin, err = iter.NextPart()
		require.NoError(t, err)
		require.True(t, begin.Final)
	})

	// A zero-length header: the close-delimiter is the first byte of the body
	// section, with no line break before it.
	t.Run("zero-length header", func(t *testing.T) {
		const input = "--b\r\n--b--\r\n"
		iter, err := New(strings.NewReader(input))
		require.NoError(t, err)
		require.NoError(t, iter.EnterMultipart("b"))

		_, err = iter.NextPart()
		require.NoError(t, err)

		n, err := iter.Read(make([]byte, 8))
		require.Zero(t, n)
		require.ErrorIs(t, err, io.EOF)

		begin, err := iter.NextPart()
		require.NoError(t, err)
		require.True(t, begin.Final)
		require.Equal(t, "--b--\r\n", string(begin.RawDelimiter))
	})
}

func TestLifecycleViolations(t *testing.T) {
	iter, err := New(strings.NewReader("--b\r\n\r\nx\r\n--b--\r\n"))
	require.NoError(t, err)

	_, err = iter.NextPart()
	require.ErrorIs(t, err, ErrInvalidState)
	require.ErrorIs(t, iter.ExitMultipart(), ErrInvalidState)

	require.NoError(t, iter.EnterMultipart("b"))
	_, err = iter.NextPart()
	require.NoError(t, err)
	_, err = iter.NextPart()
	require.NoError(t, err)

	_, err = iter.NextPart()
	require.ErrorIs(t, err, ErrInvalidState)
	require.NoError(t, iter.ExitMultipart())
}

func TestExitMultipartSkipsBody(t *testing.T) {
	const input = "--b\r\n\r\nbody\r\n--b--\r\n"
	iter, err := New(strings.NewReader(input))
	require.NoError(t, err)
	require.NoError(t, iter.EnterMultipart("b"))

	_, err = iter.NextPart()
	require.NoError(t, err)

	require.NoError(t, iter.ExitMultipart())
	require.Equal(t, int64(len(input)), iter.Offset())
	require.Equal(t, bytes.Count([]byte(input), []byte("\r\n")), iter.Lines())
}

func TestExitMultipartFromPrologue(t *testing.T) {
	const input = "pro\r\n--b\r\n\r\nbody\r\n--b--\r\nepi\r\n"
	iter, err := New(strings.NewReader(input))
	require.NoError(t, err)
	require.NoError(t, iter.EnterMultipart("b"))

	require.NoError(t, iter.ExitMultipart())
	require.Equal(t, int64(len(input)), iter.Offset())
	require.Equal(t, bytes.Count([]byte(input), []byte("\r\n")), iter.Lines())
	require.Empty(t, iter.frames)
}

// TestBodyLongerThanBufferDrains pins that a body spanning many buffer refills
// is emitted in full and only ends at its delimiter, even when the destination
// slice fills up before the delimiter is in view.
func TestBodyLongerThanBufferDrains(t *testing.T) {
	body := strings.Repeat("x", 3*DefaultBufferSize)
	input := "--b\r\n\r\n" + body + "\r\n--b--\r\n"

	iter, err := New(&chunkReader{data: input})
	require.NoError(t, err)
	require.NoError(t, iter.EnterMultipart("b"))

	_, err = iter.NextPart()
	require.NoError(t, err)

	// The blank line that ended the empty header surface as section bytes.
	got, err := io.ReadAll(iter)
	require.NoError(t, err)
	require.Equal(t, "\r\n"+body, string(got))

	begin, err := iter.NextPart()
	require.NoError(t, err)
	require.True(t, begin.Final)
	require.Equal(t, int64(len(input)), iter.Offset())
}

func TestHeaderLargerThanBuffer(t *testing.T) {
	big := strings.Repeat("x", 3*DefaultBufferSize)
	input := "X-Big: " + big + "\r\n\r\nbody"

	iter, err := New(strings.NewReader(input))
	require.NoError(t, err)

	hdr, err := iter.ReadHeader()
	require.NoError(t, err)
	require.Equal(t, big, hdr.Get("X-Big"))
	require.Equal(t, "X-Big: "+big+"\r\n\r\n", string(iter.RawHeader()))
}

func TestHeaderTooLong(t *testing.T) {
	input := "X: " + strings.Repeat("y", 1024) + "\r\n\r\n"

	iter, err := New(strings.NewReader(input), WithMaxHeaderSize(128))
	require.NoError(t, err)

	_, err = iter.ReadHeader()
	require.ErrorIs(t, err, ErrHeaderTooLong)
}

func TestRawHeaderPreservesLF(t *testing.T) {
	iter, err := New(strings.NewReader("A: v\nB: w\n\nbody"))
	require.NoError(t, err)

	_, err = iter.ReadHeader()
	require.NoError(t, err)
	require.Equal(t, "A: v\nB: w\n\n", string(iter.RawHeader()))
}

func TestHeaderOptional(t *testing.T) {
	iter, err := New(strings.NewReader("--b\r\n\r\nbody\r\n--b--\r\n"))
	require.NoError(t, err)
	require.NoError(t, iter.EnterMultipart("b"))

	_, err = iter.NextPart()
	require.NoError(t, err)

	// Reading a section without ReadHeader leaves the header bytes as ordinary
	// section bytes.
	got, err := io.ReadAll(iter)
	require.NoError(t, err)
	require.Equal(t, "\r\nbody", string(got))
}

func TestZeroLengthHeader(t *testing.T) {
	iter, err := New(strings.NewReader("--b\r\n--b--\r\n"))
	require.NoError(t, err)
	require.NoError(t, iter.EnterMultipart("b"))

	_, err = iter.NextPart()
	require.NoError(t, err)

	hdr, err := iter.ReadHeader()
	require.NoError(t, err)
	require.Zero(t, hdr.Len())
	require.Empty(t, iter.RawHeader())

	// The delimiter was not consumed by ReadHeader.
	begin, err := iter.NextPart()
	require.NoError(t, err)
	require.True(t, begin.Final)
}

func TestHeaderOffsetExact(t *testing.T) {
	const header = "A: v\r\nB: w\r\n\r\n"
	iter, err := New(strings.NewReader(header + "body"))
	require.NoError(t, err)

	_, err = iter.ReadHeader()
	require.NoError(t, err)
	require.Equal(t, int64(len(header)), iter.Offset())
	require.Equal(t, 3, iter.Lines())
	require.Len(t, iter.RawHeader(), int(iter.Offset()))
}

func TestAccountingViaDiscardedBody(t *testing.T) {
	const input = "\r\n--b\r\n\r\nline1\r\nline2\r\nline3\r\n--b--\r\nEPI\r\n"
	iter, err := New(strings.NewReader(input))
	require.NoError(t, err)
	require.Equal(t, int64(0), iter.Offset())

	require.NoError(t, iter.EnterMultipart("b"))
	require.NoError(t, iter.ExitMultipart())

	// EnterMultipart + ExitMultipart discard prologue, every part and the
	// epilogue through EOF, so every byte of input is consumed.
	require.Equal(t, int64(len(input)), iter.Offset())
	require.Equal(t, bytes.Count([]byte(input), []byte("\r\n")), iter.Lines())
}

func TestResetLinesPreservesOffset(t *testing.T) {
	iter, err := New(strings.NewReader("A: v\r\nB: w\r\n\r\n"))
	require.NoError(t, err)
	_, err = iter.ReadHeader()
	require.NoError(t, err)
	before := iter.Offset()
	iter.ResetLines()
	require.Equal(t, 0, iter.Lines())
	require.Equal(t, before, iter.Offset())
}

// TestAccountingDuringRead pins that the counters advance for every byte the
// streaming path emits, one byte at a time, including a CRLF pair split across
// two Read calls, and that a lone LF is not counted as a line.
func TestAccountingDuringRead(t *testing.T) {
	const body = "L1\r\nL2\nL3\r\nL4"
	const input = "--b\r\n\r\n" + body + "\r\n--b--\r\n"

	iter, err := New(strings.NewReader(input))
	require.NoError(t, err)
	require.NoError(t, iter.EnterMultipart("b"))

	begin, err := iter.NextPart()
	require.NoError(t, err)
	require.False(t, begin.Final)

	framing := append([]byte(nil), begin.RawDelimiter...)
	consumed := append([]byte(nil), framing...)
	require.Equal(t, int64(len(consumed)), iter.Offset())
	require.Equal(t, bytes.Count(consumed, []byte("\r\n")), iter.Lines())

	var one [1]byte
	for {
		n, readErr := iter.Read(one[:])
		if n > 0 {
			consumed = append(consumed, one[0])
			require.Equal(t, int64(len(consumed)), iter.Offset())
			require.Equal(t, bytes.Count(consumed, []byte("\r\n")), iter.Lines())
		}
		if readErr == io.EOF {
			break
		}
		require.NoError(t, readErr)
	}

	// The blank line that ended the empty header surfaces as section bytes.
	require.Equal(t, "\r\n"+body, string(consumed[len(framing):]))

	begin, err = iter.NextPart()
	require.NoError(t, err)
	require.True(t, begin.Final)
	require.Equal(t, int64(len(input)), iter.Offset())
	require.Equal(t, bytes.Count([]byte(input), []byte("\r\n")), iter.Lines())
}

// TestLinesIndependentOfChunkSize pins that Lines and Offset do not depend on how
// the input is split into Read calls: CRLF pairs straddling a read boundary are
// still counted, and a trailing lone CR is not a line.
func TestLinesIndependentOfChunkSize(t *testing.T) {
	const input = "a\r\nb\r\nc\r\nd\r"

	readAll := func(chunk int) (offset int64, lines int) {
		iter, err := New(strings.NewReader(input))
		require.NoError(t, err)

		buf := make([]byte, chunk)
		var got bytes.Buffer
		for {
			n, readErr := iter.Read(buf)
			got.Write(buf[:n])
			if readErr == io.EOF {
				break
			}
			require.NoError(t, readErr)
		}
		require.Equal(t, input, got.String())
		return iter.Offset(), iter.Lines()
	}

	offBulk, linesBulk := readAll(len(input))
	offByte, linesByte := readAll(1)

	require.Equal(t, offBulk, offByte)
	require.Equal(t, linesBulk, linesByte)
	require.Equal(t, int64(len(input)), offByte)
	require.Equal(t, bytes.Count([]byte(input), []byte("\r\n")), linesByte)
}

// embeddedInput nests a multipart/alternative inside a message/rfc822 part of an
// outer multipart/mixed. It is a Go literal so every framing byte is visible: the
// inner message is another header block followed by another body, both bounded by
// the enclosing outer delimiter.
const embeddedInput = "--outer\r\n" +
	"Content-Type: message/rfc822\r\n" +
	"\r\n" +
	"Content-Type: multipart/alternative; boundary=\"inner\"\r\n" +
	"\r\n" +
	"--inner\r\n" +
	"Content-Type: text/plain\r\n" +
	"\r\n" +
	"plain body" +
	"\r\n--inner\r\n" +
	"Content-Type: text/html\r\n" +
	"\r\n" +
	"<p>html body</p>" +
	"\r\n--inner--\r\n" +
	"\r\n--outer--\r\n" +
	"outer epilogue\r\n"

func TestEmbeddedRFC822Multipart(t *testing.T) {
	iter, err := New(strings.NewReader(embeddedInput))
	require.NoError(t, err)
	require.NoError(t, iter.EnterMultipart("outer"))

	begin, err := iter.NextPart()
	require.NoError(t, err)
	require.False(t, begin.Final)
	framing := append([]byte(nil), begin.RawDelimiter...)

	outerHdr, err := iter.ReadHeader()
	require.NoError(t, err)
	require.Contains(t, outerHdr.Get("Content-Type"), "message/rfc822")
	outerBlock := append([]byte(nil), iter.RawHeader()...)
	require.NotEmpty(t, outerBlock)
	offAfterOuter := iter.Offset()

	// The message/rfc822 body begins with another header block. A second
	// ReadHeader reads it from the same section, where the previous block ended.
	innerHdr, err := iter.ReadHeader()
	require.NoError(t, err)
	require.Contains(t, innerHdr.Get("Content-Type"), "multipart/alternative")
	innerBlock := append([]byte(nil), iter.RawHeader()...)
	require.NotEqual(t, outerBlock, innerBlock, "RawHeader must hold the inner block")
	require.Equal(t, offAfterOuter, iter.Offset()-int64(len(innerBlock)),
		"inner header block starts exactly where the outer one ended")
	require.Equal(t, int64(len(framing))+int64(len(outerBlock))+int64(len(innerBlock)), iter.Offset())

	require.NoError(t, iter.EnterMultipart("inner"))

	begin, err = iter.NextPart()
	require.NoError(t, err)
	require.False(t, begin.Final)

	partHdr, err := iter.ReadHeader()
	require.NoError(t, err)
	require.Equal(t, "text/plain", partHdr.Get("Content-Type"))

	body, err := io.ReadAll(iter)
	require.NoError(t, err)
	require.Equal(t, "plain body", string(body))

	begin, err = iter.NextPart()
	require.NoError(t, err)
	require.False(t, begin.Final)

	partHdr, err = iter.ReadHeader()
	require.NoError(t, err)
	require.Equal(t, "text/html", partHdr.Get("Content-Type"))

	body, err = io.ReadAll(iter)
	require.NoError(t, err)
	require.Equal(t, "<p>html body</p>", string(body))

	begin, err = iter.NextPart()
	require.NoError(t, err)
	require.True(t, begin.Final)

	epilogue, err := io.ReadAll(iter)
	require.NoError(t, err)
	require.Empty(t, epilogue)
	require.NoError(t, iter.ExitMultipart())

	// The outer part resumes after the inner multipart and ends at its own
	// close-delimiter.
	begin, err = iter.NextPart()
	require.NoError(t, err)
	require.True(t, begin.Final)

	epilogue, err = io.ReadAll(iter)
	require.NoError(t, err)
	require.Equal(t, "outer epilogue\r\n", string(epilogue))
	require.NoError(t, iter.ExitMultipart())

	require.Equal(t, int64(len(embeddedInput)), iter.Offset())
	require.Equal(t, bytes.Count([]byte(embeddedInput), []byte("\r\n")), iter.Lines())
}

func TestEmbeddedRFC822Reconstruction(t *testing.T) {
	iter, err := New(strings.NewReader(embeddedInput))
	require.NoError(t, err)
	require.NoError(t, iter.EnterMultipart("outer"))

	var got bytes.Buffer
	writeFraming := func(begin PartBegin) {
		got.Write(append([]byte(nil), begin.RawDelimiter...))
	}
	writeHeader := func() {
		got.Write(append([]byte(nil), iter.RawHeader()...))
	}
	writeBody := func() {
		b, err := io.ReadAll(iter)
		require.NoError(t, err)
		got.Write(b)
	}

	begin, err := iter.NextPart()
	require.NoError(t, err)
	writeFraming(begin)

	_, err = iter.ReadHeader()
	require.NoError(t, err)
	writeHeader()

	_, err = iter.ReadHeader()
	require.NoError(t, err)
	writeHeader()

	require.NoError(t, iter.EnterMultipart("inner"))

	begin, err = iter.NextPart()
	require.NoError(t, err)
	require.False(t, begin.Final)
	writeFraming(begin)
	writeBody()

	begin, err = iter.NextPart()
	require.NoError(t, err)
	require.False(t, begin.Final)
	writeFraming(begin)
	writeBody()

	begin, err = iter.NextPart()
	require.NoError(t, err)
	require.True(t, begin.Final)
	writeFraming(begin)
	writeBody()

	require.NoError(t, iter.ExitMultipart())

	begin, err = iter.NextPart()
	require.NoError(t, err)
	require.True(t, begin.Final)
	writeFraming(begin)
	writeBody()

	require.NoError(t, iter.ExitMultipart())

	require.Equal(t, embeddedInput, got.String())
}

func TestNestingLimitRejects(t *testing.T) {
	const input = "--outer\r\n" +
		"Content-Type: message/rfc822\r\n" +
		"\r\n" +
		"Content-Type: multipart/alternative; boundary=\"inner\"\r\n" +
		"\r\n" +
		"inner body line\r\n" +
		"--inner--\r\n" +
		"\r\n--outer--\r\n"

	iter, err := New(strings.NewReader(input), WithMaxNesting(1))
	require.NoError(t, err)
	require.NoError(t, iter.EnterMultipart("outer"))

	_, err = iter.NextPart()
	require.NoError(t, err)
	_, err = iter.ReadHeader()
	require.NoError(t, err)
	_, err = iter.ReadHeader()
	require.NoError(t, err)

	require.ErrorIs(t, iter.EnterMultipart("inner"), ErrTooDeepMultipart)

	// A rejected EnterMultipart leaves the current section readable.
	before := iter.Offset()
	body, err := io.ReadAll(iter)
	require.NoError(t, err)
	require.Equal(t, "inner body line\r\n--inner--\r\n", string(body))
	require.Equal(t, before+int64(len(body)), iter.Offset())
}

func TestResetLinesDiscardsPartialLine(t *testing.T) {
	iter, err := New(strings.NewReader("x\r\ny"))
	require.NoError(t, err)

	buf := make([]byte, 1)
	read := func() {
		n, readErr := iter.Read(buf)
		require.NoError(t, readErr)
		require.Equal(t, 1, n)
	}

	read() // 'x'
	read() // '\r' -- the line ending is now half consumed
	require.Equal(t, 0, iter.Lines())

	iter.ResetLines()

	read() // '\n'
	require.Equal(t, 0, iter.Lines(), "a CRLF begun before ResetLines must not count after it")
}

// TestTruncatedMultipartReported pins that a part body cut off by EOF inside a
// frame that never produced its close-delimiter is reported rather than silently
// ended: the available bytes are delivered first, then the error.
func TestTruncatedMultipartReported(t *testing.T) {
	iter, err := New(strings.NewReader("--b\r\n\r\npartial body"))
	require.NoError(t, err)
	require.NoError(t, iter.EnterMultipart("b"))

	_, err = iter.NextPart()
	require.NoError(t, err)

	got, err := io.ReadAll(iter)
	require.Equal(t, "\r\npartial body", string(got))
	require.ErrorIs(t, err, ErrTruncatedMultipart)
}

// TestRootBodyEOFIsPlain pins that EOF outside any multipart frame is an ordinary
// end of the body, not truncation.
func TestRootBodyEOFIsPlain(t *testing.T) {
	iter, err := New(strings.NewReader("body only"))
	require.NoError(t, err)

	got, err := io.ReadAll(iter)
	require.NoError(t, err)
	require.Equal(t, "body only", string(got))
}

// TestTruncatedMultipartNextPart pins that advancing past a part whose frame
// never produced its close-delimiter reports truncation.
func TestTruncatedMultipartNextPart(t *testing.T) {
	iter, err := New(strings.NewReader("--b\r\n\r\npartial body"))
	require.NoError(t, err)
	require.NoError(t, iter.EnterMultipart("b"))

	_, err = iter.NextPart()
	require.NoError(t, err)

	_, err = iter.NextPart()
	require.ErrorIs(t, err, ErrTruncatedMultipart)
}

// TestTruncatedMultipartExitMultipart pins that finishing an unclosed frame
// reports truncation while still popping the frame, so the iterator stays usable.
func TestTruncatedMultipartExitMultipart(t *testing.T) {
	iter, err := New(strings.NewReader("--b\r\n\r\npartial body"))
	require.NoError(t, err)
	require.NoError(t, iter.EnterMultipart("b"))

	_, err = iter.NextPart()
	require.NoError(t, err)

	require.ErrorIs(t, iter.ExitMultipart(), ErrTruncatedMultipart)
	require.Empty(t, iter.frames, "the unclosed frame is popped even when truncation is reported")
}

// TestTruncatedOuterFrameDetected pins that a cleanly closed inner multipart does
// not mask an enclosing frame that ends without its own close-delimiter.
func TestTruncatedOuterFrameDetected(t *testing.T) {
	const input = "--outer\r\n" +
		"Content-Type: message/rfc822\r\n" +
		"\r\n" +
		"Content-Type: multipart/alternative; boundary=\"inner\"\r\n" +
		"\r\n" +
		"--inner\r\n" +
		"\r\n" +
		"inner body\r\n" +
		"--inner--\r\n"

	iter, err := New(strings.NewReader(input))
	require.NoError(t, err)
	require.NoError(t, iter.EnterMultipart("outer"))

	_, err = iter.NextPart()
	require.NoError(t, err)
	_, err = iter.ReadHeader()
	require.NoError(t, err)
	_, err = iter.ReadHeader()
	require.NoError(t, err)

	require.NoError(t, iter.EnterMultipart("inner"))
	_, err = iter.NextPart()
	require.NoError(t, err)
	_, err = iter.ReadHeader()
	require.NoError(t, err)

	body, err := io.ReadAll(iter)
	require.NoError(t, err)
	require.Equal(t, "inner body", string(body))

	begin, err := iter.NextPart()
	require.NoError(t, err)
	require.True(t, begin.Final)

	// The inner multipart closed, so its own exit is clean. The enclosing frame
	// never produced a close-delimiter and is the one that reports truncation.
	require.NoError(t, iter.ExitMultipart())

	_, err = io.ReadAll(iter)
	require.ErrorIs(t, err, ErrTruncatedMultipart)
	require.ErrorIs(t, iter.ExitMultipart(), ErrTruncatedMultipart)
}

// TestTruncatedErrorIsSticky pins that repeated reads after truncation keep
// reporting the same error instead of oscillating back to io.EOF.
func TestTruncatedErrorIsSticky(t *testing.T) {
	iter, err := New(strings.NewReader("--b\r\n\r\npartial body"))
	require.NoError(t, err)
	require.NoError(t, iter.EnterMultipart("b"))

	_, err = iter.NextPart()
	require.NoError(t, err)

	_, err = io.ReadAll(iter)
	require.ErrorIs(t, err, ErrTruncatedMultipart)

	_, err = iter.Read(make([]byte, 4))
	require.ErrorIs(t, err, ErrTruncatedMultipart)
	_, err = iter.Read(make([]byte, 4))
	require.ErrorIs(t, err, ErrTruncatedMultipart)
}

// reconstruct drains the whole message in tree order and returns the bytes the
// iterator reported, in the order they must be concatenated to reproduce input.
//
// It drives the public API the way a consumer does: the root message header is
// read first, and a body is descended into when its Content-Type is multipart/*
// or message/rfc822 / message/global. Everything the iterator reports is
// appended verbatim: header blocks, delimiters, bodies, prologue and epilogue.
func reconstruct(t *testing.T, input string, opts ...Option) string {
	t.Helper()

	out, _ := reconstructTree(t, input, opts...)
	return out
}

// reconstructTree is reconstruct plus the deepest multipart nesting it
// descended to, so a caller can tell a full traversal from a plain body copy.
func reconstructTree(t *testing.T, input string, opts ...Option) (string, int) {
	t.Helper()

	iter, err := New(strings.NewReader(input), opts...)
	require.NoError(t, err)

	var out bytes.Buffer
	depth := 0
	hdr, err := iter.ReadHeader()
	require.NoError(t, err)
	out.Write(append([]byte(nil), iter.RawHeader()...))
	reconstructBody(t, iter, &out, hdr, 0, &depth)

	require.Equal(t, int64(len(input)), iter.Offset(), "the drained message must consume every input byte")

	return out.String(), depth
}

// reconstructBody drains a message body starting at the current position and
// appends every reported byte to out. hdr is the header block that introduced
// the body; a non-multipart body is copied as ordinary section bytes. level is
// the number of multipart frames already open, and maxLevel records the deepest
// one reached.
func reconstructBody(t *testing.T, iter *Iter, out *bytes.Buffer, hdr textproto.Header, level int, maxLevel *int) {
	t.Helper()

	contentType := hdr.Get("Content-Type")
	lower := strings.ToLower(contentType)

	switch {
	case strings.HasPrefix(lower, "multipart/"):
		_, params, err := mime.ParseMediaType(contentType)
		require.NoError(t, err)
		boundary := params["boundary"]
		require.NotEmpty(t, boundary, "a multipart part must name its boundary")

		require.NoError(t, iter.EnterMultipart(boundary))
		reconstructMultipart(t, iter, out, level+1, maxLevel)

	case strings.HasPrefix(lower, "message/rfc822"), strings.HasPrefix(lower, "message/global"):
		// The embedded message is another header block followed by another body.
		inner, err := iter.ReadHeader()
		require.NoError(t, err)
		out.Write(append([]byte(nil), iter.RawHeader()...))
		reconstructBody(t, iter, out, inner, level, maxLevel)

	default:
		_, err := io.Copy(out, iter)
		require.NoError(t, err)
	}
}

// reconstructMultipart drains the multipart frame that has just been entered,
// appending its prologue, every part, and its epilogue, then exits the frame.
func reconstructMultipart(t *testing.T, iter *Iter, out *bytes.Buffer, level int, maxLevel *int) {
	t.Helper()

	if level > *maxLevel {
		*maxLevel = level
	}

	// The prologue ends at the first delimiter.
	_, err := io.Copy(out, iter)
	require.NoError(t, err)

	for {
		begin, err := iter.NextPart()
		require.NoError(t, err)
		out.Write(append([]byte(nil), begin.RawDelimiter...))
		if begin.Final {
			break
		}

		hdr, err := iter.ReadHeader()
		require.NoError(t, err)
		out.Write(append([]byte(nil), iter.RawHeader()...))
		reconstructBody(t, iter, out, hdr, level, maxLevel)
	}

	// The epilogue runs to the enclosing delimiter, or to EOF at the outermost
	// frame.
	_, err = io.Copy(out, iter)
	require.NoError(t, err)
	require.NoError(t, iter.ExitMultipart())
}

// reconstructSkippingBodies walks a flat multipart frame reading each part
// header but leaving every part body unread, so NextPart discards those bodies.
func reconstructSkippingBodies(t *testing.T, input, boundary string) string {
	t.Helper()

	iter, err := New(strings.NewReader(input))
	require.NoError(t, err)

	var out bytes.Buffer
	_, err = iter.ReadHeader()
	require.NoError(t, err)
	out.Write(append([]byte(nil), iter.RawHeader()...))

	require.NoError(t, iter.EnterMultipart(boundary))

	_, err = io.Copy(&out, iter)
	require.NoError(t, err)

	for {
		begin, err := iter.NextPart()
		require.NoError(t, err)
		out.Write(append([]byte(nil), begin.RawDelimiter...))
		if begin.Final {
			break
		}

		_, err = iter.ReadHeader()
		require.NoError(t, err)
		out.Write(append([]byte(nil), iter.RawHeader()...))
	}

	_, err = io.Copy(&out, iter)
	require.NoError(t, err)
	require.NoError(t, iter.ExitMultipart())

	return out.String()
}

// nestedInput is a multipart/mixed containing a multipart/alternative
// containing a multipart/related containing a text/plain leaf.
const nestedInput = "Content-Type: multipart/mixed; boundary=\"l1\"\r\n" +
	"\r\n" +
	"--l1\r\n" +
	"Content-Type: multipart/alternative; boundary=\"l2\"\r\n" +
	"\r\n" +
	"--l2\r\n" +
	"Content-Type: multipart/related; boundary=\"l3\"\r\n" +
	"\r\n" +
	"--l3\r\n" +
	"Content-Type: text/plain\r\n" +
	"\r\n" +
	"deep body" +
	"\r\n--l3--\r\n" +
	"\r\n--l2--\r\n" +
	"\r\n--l1--\r\n"

func TestReconstructOriginal(t *testing.T) {
	const rootMixed = "Content-Type: multipart/mixed; boundary=\"b\"\r\n\r\n"

	tests := []struct {
		name  string
		input string
		// depth is the deepest multipart nesting the driver descended to, which
		// proves the tree was actually walked rather than copied as one body.
		depth int
	}{
		{
			name:  "prologue parts and epilogue",
			input: "Content-Type: multipart/mixed; boundary=\"MyBoundary\"\r\n\r\n" + testMultipartBody("\r\n"),
			depth: 1,
		},
		{
			name:  "lf line endings",
			input: "Content-Type: multipart/mixed; boundary=\"MyBoundary\"\n\n" + testMultipartBody("\n"),
			depth: 1,
		},
		{
			name:  "embedded message",
			input: "Content-Type: multipart/mixed; boundary=\"outer\"\r\n\r\n" + embeddedInput,
			depth: 2,
		},
		{
			name:  "no prologue and no epilogue",
			input: rootMixed + "--b\r\n\r\nbody\r\n--b--\r\n",
			depth: 1,
		},
		{
			name:  "close delimiter at eof without trailing crlf",
			input: rootMixed + "--b\r\n\r\nbody\r\n--b--",
			depth: 1,
		},
		{
			name:  "transport padding on both delimiters",
			input: rootMixed + "--b  \r\n\r\nbody\r\n--b--  \r\n",
			depth: 1,
		},
		{
			name:  "three levels deep",
			input: nestedInput,
			depth: 3,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, depth := reconstructTree(t, tt.input)
			require.Equal(t, tt.input, got)
			require.Equal(t, tt.depth, depth, "the driver must descend into every multipart")
		})
	}
}

// TestReconstructHandlesPaddedDelimiters pins that a delimiter padded with many
// spaces still round-trips exactly, which is what makes accepting transport
// padding meaningful. The padding stays under the delimiter-line limit and well
// under DefaultBufferSize.
func TestReconstructHandlesPaddedDelimiters(t *testing.T) {
	pad := strings.Repeat(" ", DefaultBufferSize-16)
	input := "Content-Type: multipart/mixed; boundary=\"b\"\r\n\r\n" +
		"--b" + pad + "\r\n" +
		"\r\nbody\r\n" +
		"--b--" + pad + "\r\n"

	require.Equal(t, input, reconstruct(t, input))
}

// TestReconstructFailsWhenSectionSkipped pins the documented caveat: framing is
// replayable only for sections the caller drained. Advancing with NextPart
// without reading a body discards that body, so the reconstruction is the input
// minus exactly those bytes.
func TestReconstructFailsWhenSectionSkipped(t *testing.T) {
	const header = "Content-Type: multipart/mixed; boundary=\"b\"\r\n\r\n"
	input := header + "--b\r\n" + "\r\nfirst" + "\r\n--b\r\n" + "\r\nsecond" + "\r\n--b--\r\n"

	// Draining every section reproduces the input.
	require.Equal(t, input, reconstruct(t, input))

	// Each skipped part loses exactly its body bytes; framing and headers stay.
	want := strings.ReplaceAll(input, "first", "")
	want = strings.ReplaceAll(want, "second", "")
	require.Equal(t, want, reconstructSkippingBodies(t, input, "b"))
}

// TestLFLinesCountZero pins that Lines() counts CRLF specifically: an LF-only
// message still advances Offset() but reports no line endings, since no byte
// pair matching CRLF exists in the input.
func TestLFLinesCountZero(t *testing.T) {
	const input = "--b\nContent-Type: text/plain\n\nfirst body\nsecond line\n--b\n\nlast\n--b--\nepilogue\n"

	iter, err := New(strings.NewReader(input))
	require.NoError(t, err)
	require.NoError(t, iter.EnterMultipart("b"))

	for {
		begin, err := iter.NextPart()
		require.NoError(t, err)
		if begin.Final {
			break
		}
		_, err = iter.ReadHeader()
		require.NoError(t, err)
		_, err = io.Copy(io.Discard, iter)
		require.NoError(t, err)
	}
	require.NoError(t, iter.ExitMultipart())
	_, err = io.Copy(io.Discard, iter)
	require.NoError(t, err)

	require.NotContains(t, input, "\r")
	require.Equal(t, 0, iter.Lines())
	require.Equal(t, int64(len(input)), iter.Offset())
}

// TestFoldedHeaderLargerThanBuffer covers a single logical header line whose
// continuations together exceed the read buffer, which is ordinary DKIM-sized
// mail. Header values are unfolded, so the continuation whitespace collapses to
// a single space.
func TestFoldedHeaderLargerThanBuffer(t *testing.T) {
	const cont = "\r\n\t"
	first := strings.Repeat("x", DefaultBufferSize)
	second := strings.Repeat("y", DefaultBufferSize)
	input := "X-Folded:" + cont + first + cont + second + "\r\n\r\nbody"

	iter, err := New(strings.NewReader(input))
	require.NoError(t, err)

	hdr, err := iter.ReadHeader()
	require.NoError(t, err)
	require.Equal(t, first+" "+second, hdr.Get("X-Folded"))

	// RawHeader keeps the original folding byte for byte.
	require.Equal(t, input[:len(input)-len("body")], string(iter.RawHeader()))
}
