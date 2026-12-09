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
	caller := bufio.NewReaderSize(strings.NewReader("A: v\r\n\r\nbody"), DefaultBufferSize)
	iter, err := NewFromPool(caller)
	require.NoError(t, err)
	require.Same(t, caller, iter.readerView())
	require.NoError(t, iter.Reset(strings.NewReader("other")))
	require.NoError(t, iter.Reset(caller))
	require.NoError(t, iter.Reset(strings.NewReader("third")))
	require.Same(t, caller, iter.readerView())
}

func TestDelimiterLineLimitBelowBufferFloorRejected(t *testing.T) {
	_, err := New(strings.NewReader("x"), WithMaxDelimiterLineSize(MinBufferSize-1))
	require.ErrorIs(t, err, ErrInvalidLimit)
}

func TestBufferSizeCoversMaxRetention(t *testing.T) {
	require.Equal(t, maxRetention+1, MinBufferSize)
}
