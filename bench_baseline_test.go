package mimeiter

import (
	"bufio"
	"io"
	"mime"
	"strings"
	"testing"

	"github.com/emersion/go-message/textproto"
)

// The benchmarks in this file measure the go-message/textproto multipart reader
// as a baseline for BenchmarkMultipart, so the cost of the two implementations
// can be compared on the same inputs.
//
// The comparison is not exact, and the asymmetry favours the baseline:
//
//   - go-message gets the most favourable setup available to it. It is handed a
//     single bufio.Reader and allocates at most one more per multipart level.
//     NewMultipartReader always creates its own buffer and offers no way to
//     supply one, so this is the floor; maddy-storage currently adds a further
//     buffer per level by wrapping each part, which this baseline does not do.
//   - The iterator does strictly more work per byte: it maintains a byte offset,
//     a CRLF line count, and the verbatim framing spans (prologue, delimiters,
//     epilogue) that the baseline discards entirely. Equal timing would
//     therefore already mean the iterator is cheaper, and faster timing means it
//     is faster while doing more.
//   - Neither side decodes Content-Transfer-Encoding, and both discard bodies.
//
// Both sides read every part header, because both need Content-Type to decide
// whether to descend.

// benchGoMessageTree walks one whole message and returns its depth.
func benchGoMessageTree(b *testing.B, reader *bufio.Reader) {
	b.Helper()

	hdr, err := textproto.ReadHeader(reader)
	if err != nil {
		b.Fatalf("read root header: %v", err)
	}
	benchGoMessageBody(b, reader, hdr, false)
}

// benchGoMessageBody drains a body, descending when its Content-Type is
// multipart/*. When skip is set, part bodies are left for NextPart to discard,
// which exercises the baseline's own skipping path.
func benchGoMessageBody(b *testing.B, reader *bufio.Reader, hdr textproto.Header, skip bool) {
	b.Helper()

	contentType := hdr.Get("Content-Type")
	if !strings.HasPrefix(strings.ToLower(contentType), "multipart/") {
		if skip {
			return
		}
		if _, err := io.Copy(io.Discard, reader); err != nil {
			b.Fatalf("drain body: %v", err)
		}
		return
	}

	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		b.Fatalf("parse content type %q: %v", contentType, err)
	}

	mr := textproto.NewMultipartReader(reader, params["boundary"])
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			return
		}
		if err != nil {
			b.Fatalf("next part: %v", err)
		}

		// A nested buffer per level is what the baseline's API forces; maddy
		// does the same, so this is the shape consumers actually pay for.
		benchGoMessageBody(b, bufio.NewReader(part), part.Header, skip)
	}
}

// BenchmarkMultipartBaseline mirrors the three BenchmarkMultipart cases using
// the go-message/textproto reader.
func BenchmarkMultipartBaseline(b *testing.B) {
	large := onePartMultipart(1 << 20)

	b.Run("nested", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(nestedInput)))

		for i := 0; i < b.N; i++ {
			benchGoMessageTree(b, bufio.NewReader(strings.NewReader(nestedInput)))
		}
	})

	b.Run("large_body", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(large)))

		for i := 0; i < b.N; i++ {
			benchGoMessageTree(b, bufio.NewReader(strings.NewReader(large)))
		}
	})

	b.Run("large_body_skip", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(large)))

		for i := 0; i < b.N; i++ {
			reader := bufio.NewReader(strings.NewReader(large))
			hdr, err := textproto.ReadHeader(reader)
			if err != nil {
				b.Fatalf("read root header: %v", err)
			}
			benchGoMessageBody(b, reader, hdr, true)
		}
	})
}

// TestBaselineAgreesWithIterator cross-checks that both implementations see the
// same tree, so the benchmarks compare parsers rather than parse failures.
func TestBaselineAgreesWithIterator(t *testing.T) {
	// Messages that begin with a header block.
	for _, input := range []string{nestedInput, testMultipartBody("\r\n")} {
		iterParts := countIterMessage(t, input)

		baseParts := countBaselineParts(t, bufio.NewReader(strings.NewReader(input)), textproto.Header{}, true)

		if iterParts != baseParts {
			t.Errorf("part count mismatch on header-led input: iterator %d, baseline %d", iterParts, baseParts)
		}
	}

	// Messages that begin directly with a multipart body, so the boundary is
	// supplied rather than derived from Content-Type.
	for _, tc := range []struct{ input, boundary string }{
		{embeddedInput, "outer"},
		{"pro\r\n--b\r\n\r\nbody\r\n--b--\r\nepi", "b"},
	} {
		iterParts := countIterBody(t, tc.input, tc.boundary)
		baseParts := countBaselineBody(t, bufio.NewReader(strings.NewReader(tc.input)), tc.boundary)

		if iterParts != baseParts {
			t.Errorf("part count mismatch on body-led input: iterator %d, baseline %d", iterParts, baseParts)
		}
	}
}

func countIterMessage(t *testing.T, input string) int {
	t.Helper()

	iter, err := New(strings.NewReader(input))
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	defer iter.Free()

	hdr, err := iter.ReadHeader()
	if err != nil {
		t.Fatalf("read header: %v", err)
	}
	return countIterParts(t, iter, hdr)
}

func countIterBody(t *testing.T, input, boundary string) int {
	t.Helper()

	iter, err := New(strings.NewReader(input))
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	defer iter.Free()

	return countIterMultipart(t, iter, boundary)
}

func countIterParts(t *testing.T, iter *Iter, hdr textproto.Header) int {
	t.Helper()

	contentType := hdr.Get("Content-Type")
	if !strings.HasPrefix(strings.ToLower(contentType), "multipart/") {
		if _, err := io.Copy(io.Discard, iter); err != nil {
			t.Fatalf("drain body: %v", err)
		}
		return 0
	}

	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		t.Fatalf("parse content type %q: %v", contentType, err)
	}
	return countIterMultipart(t, iter, params["boundary"])
}

// countIterMultipart counts the parts of the multipart entity starting at the
// iterator's current position, including parts of nested multiparts.
func countIterMultipart(t *testing.T, iter *Iter, boundary string) int {
	t.Helper()

	if err := iter.EnterMultipart(boundary); err != nil {
		t.Fatalf("enter multipart: %v", err)
	}
	if _, err := io.Copy(io.Discard, iter); err != nil {
		t.Fatalf("drain prologue: %v", err)
	}

	parts := 0
	for {
		begin, err := iter.NextPart()
		if err != nil {
			t.Fatalf("next part: %v", err)
		}
		if begin.Final {
			break
		}
		partHdr, err := iter.ReadHeader()
		if err != nil {
			t.Fatalf("read part header: %v", err)
		}
		parts++
		parts += countIterParts(t, iter, partHdr)
	}

	if _, err := io.Copy(io.Discard, iter); err != nil {
		t.Fatalf("drain epilogue: %v", err)
	}
	if err := iter.ExitMultipart(); err != nil {
		t.Fatalf("exit multipart: %v", err)
	}
	return parts
}

func countBaselineParts(t *testing.T, reader *bufio.Reader, hdr textproto.Header, root bool) int {
	t.Helper()

	if root {
		var err error
		hdr, err = textproto.ReadHeader(reader)
		if err != nil {
			t.Fatalf("read root header: %v", err)
		}
	}

	contentType := hdr.Get("Content-Type")
	if !strings.HasPrefix(strings.ToLower(contentType), "multipart/") {
		if _, err := io.Copy(io.Discard, reader); err != nil {
			t.Fatalf("drain body: %v", err)
		}
		return 0
	}

	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		t.Fatalf("parse content type %q: %v", contentType, err)
	}
	return countBaselineMultipart(t, reader, params["boundary"])
}

// countBaselineBody counts the parts of a multipart entity that starts at the
// reader's current position, when the boundary is supplied by the caller.
func countBaselineBody(t *testing.T, reader *bufio.Reader, boundary string) int {
	t.Helper()
	return countBaselineMultipart(t, reader, boundary)
}

func countBaselineMultipart(t *testing.T, reader *bufio.Reader, boundary string) int {
	t.Helper()

	parts := 0
	mr := textproto.NewMultipartReader(reader, boundary)
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("next part: %v", err)
		}
		parts++
		parts += countBaselineParts(t, bufio.NewReader(part), part.Header, false)
	}
	return parts
}
