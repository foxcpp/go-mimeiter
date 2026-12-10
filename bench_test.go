package mimeiter

import (
	"io"
	"mime"
	"strings"
	"testing"

	"github.com/emersion/go-message/textproto"
)

// benchMultipart drains the multipart frame that has just been entered, reading
// every part body and descending into nested multiparts.
func benchMultipart(b *testing.B, iter *Iter) {
	b.Helper()

	if _, err := io.Copy(io.Discard, iter); err != nil {
		b.Fatalf("drain prologue: %v", err)
	}

	for {
		begin, err := iter.NextPart()
		if err != nil {
			b.Fatalf("next part: %v", err)
		}
		if begin.Final {
			break
		}

		hdr, err := iter.ReadHeader()
		if err != nil {
			b.Fatalf("read part header: %v", err)
		}
		benchBody(b, iter, hdr)
	}

	if _, err := io.Copy(io.Discard, iter); err != nil {
		b.Fatalf("drain epilogue: %v", err)
	}
	if err := iter.ExitMultipart(); err != nil {
		b.Fatalf("exit multipart: %v", err)
	}
}

// benchBody drains a message body, entering it when its Content-Type is
// multipart/*.
func benchBody(b *testing.B, iter *Iter, hdr textproto.Header) {
	b.Helper()

	contentType := hdr.Get("Content-Type")
	if strings.HasPrefix(strings.ToLower(contentType), "multipart/") {
		_, params, err := mime.ParseMediaType(contentType)
		if err != nil {
			b.Fatalf("parse content type %q: %v", contentType, err)
		}
		if err := iter.EnterMultipart(params["boundary"]); err != nil {
			b.Fatalf("enter multipart: %v", err)
		}
		benchMultipart(b, iter)
		return
	}

	if _, err := io.Copy(io.Discard, iter); err != nil {
		b.Fatalf("drain body: %v", err)
	}
}

// BenchmarkMultipart measures a full tree traversal. Construction is inside the
// measured region: the per-message buffer and iterator allocation is a cost every
// consumer pays, so measuring it keeps the numbers comparable to real use. Only
// the input strings are built once outside the loop, because they do not depend
// on the iterator; consequently no b.ResetTimer call is needed, since everything
// that runs after the first measured byte belongs to an iteration.
func BenchmarkMultipart(b *testing.B) {
	large := onePartMultipart(1 << 20)

	b.Run("nested", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(nestedInput)))

		for i := 0; i < b.N; i++ {
			iter, err := NewFromPool(strings.NewReader(nestedInput))
			if err != nil {
				b.Fatalf("new: %v", err)
			}
			hdr, err := iter.ReadHeader()
			if err != nil {
				b.Fatalf("read root header: %v", err)
			}
			benchBody(b, iter, hdr)
			iter.Free()
		}
	})

	b.Run("large_body", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(large)))

		for i := 0; i < b.N; i++ {
			if err := drainOnePart(large); err != nil {
				b.Fatalf("drain: %v", err)
			}
		}
	})

	b.Run("large_body_skip", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(large)))

		for i := 0; i < b.N; i++ {
			if err := skipOnePart(large); err != nil {
				b.Fatalf("skip: %v", err)
			}
		}
	})
}
