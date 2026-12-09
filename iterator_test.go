package mimeiter

import (
	"bufio"
	"bytes"
	"io"
	"strings"
	"testing"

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

//func TestMultipartSlowInput(t *testing.T) {
//	bodyReader := strings.NewReader(testMultipartBody("\r\n"))
//	testMultipart(t, &slowReader{bodyReader}, false)
//}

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

func TestShortBufferRejected(t *testing.T) {
	short := bufio.NewReaderSize(strings.NewReader("x"), MinBufferSize-1)
	_, err := New(short)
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

func TestDelimiterLineLimitBelowBufferFloorRejected(t *testing.T) {
	_, err := New(strings.NewReader("x"), WithMaxDelimiterLineSize(MinBufferSize-1))
	require.ErrorIs(t, err, ErrInvalidLimit)
}

func TestBufferSizeCoversMaxRetention(t *testing.T) {
	require.Equal(t, maxRetention+1, MinBufferSize)
}
