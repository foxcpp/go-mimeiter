package mimeiter

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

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

	iter := New(r)
	require.NoError(t, iter.EnterMultipart("MyBoundary"))

	buf := new(bytes.Buffer)

	// Part1
	ok, err := iter.NextPart()
	require.NoError(t, err)
	require.True(t, ok)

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
	ok, err = iter.NextPart()
	require.NoError(t, err)
	require.True(t, ok)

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
	ok, err = iter.NextPart()
	require.NoError(t, err)
	require.True(t, ok)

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
	ok, err = iter.NextPart()
	require.NoError(t, err)
	require.True(t, ok)

	// Non-existent part5
	ok, err = iter.NextPart()
	require.NoError(t, err)
	require.False(t, ok)

	require.NoError(t, iter.ExitMultipart())
}
