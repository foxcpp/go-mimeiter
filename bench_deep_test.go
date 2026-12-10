package mimeiter

import (
	"bufio"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/emersion/go-message/textproto"
)

// deepNestedMessage builds a message with the given number of nested multipart
// levels. Every multipart contains one leaf part plus a part of the next level
// down, and the innermost multipart holds two leaves, so a full traversal
// consumes a body at every level rather than only at the bottom.
//
// Each nested entity's text ends with its close-delimiter line break, which
// doubles as the line break preceding the enclosing delimiter. That is the
// legal single-CRLF form: the CRLF before a boundary belongs to the boundary,
// so no byte is duplicated between levels.
func deepNestedMessage(levels, leafSize int) string {
	body := strings.Repeat("x", leafSize)
	subtypes := [...]string{"mixed", "alternative", "related", "digest"}

	var build func(level int) string
	build = func(level int) string {
		boundary := "deep" + strconv.Itoa(level)
		subtype := subtypes[level%len(subtypes)]

		var b strings.Builder
		fmt.Fprintf(&b, "Content-Type: multipart/%s; boundary=\"%s\"\r\n\r\n", subtype, boundary)
		fmt.Fprintf(&b, "--%s\r\nContent-Type: text/plain\r\n\r\n%s\r\n", boundary, body)

		if level > 1 {
			fmt.Fprintf(&b, "--%s\r\n%s", boundary, build(level-1))
		} else {
			fmt.Fprintf(&b, "--%s\r\nContent-Type: text/plain\r\n\r\n%s\r\n", boundary, body)
		}

		fmt.Fprintf(&b, "--%s--\r\n", boundary)
		return b.String()
	}
	return build(levels)
}

// BenchmarkDeepNested measures a full traversal of a four-level multipart tree,
// reading every part body to the end. Unlike the nested case in
// BenchmarkMultipart, whose leaves are a few bytes, body bytes dominate here,
// so the result reflects both tree depth and streaming throughput.
func BenchmarkDeepNested(b *testing.B) {
	const (
		levels   = 4
		leafSize = 4 << 10
	)

	deep := deepNestedMessage(levels, leafSize)

	b.Run("iter/four_levels", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(deep)))

		for i := 0; i < b.N; i++ {
			iter, err := NewFromPool(strings.NewReader(deep))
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

	b.Run("baseline/four_levels", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(deep)))

		for i := 0; i < b.N; i++ {
			benchGoMessageTree(b, bufio.NewReader(strings.NewReader(deep)))
		}
	})

	// A deeper tree with the same leaf size isolates the per-level cost from
	// the body cost: the byte count grows only by the added framing.
	deep8 := deepNestedMessage(8, leafSize)

	b.Run("iter/eight_levels", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(deep8)))

		for i := 0; i < b.N; i++ {
			iter, err := NewFromPool(strings.NewReader(deep8), WithMaxNesting(8))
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

	b.Run("baseline/eight_levels", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(deep8)))

		for i := 0; i < b.N; i++ {
			benchGoMessageTree(b, bufio.NewReader(strings.NewReader(deep8)))
		}
	})
}

// TestDeepNestedAgreesWithBaseline checks that both implementations see the
// same tree on the generated fixture, so the benchmarks compare parsers.
func TestDeepNestedAgreesWithBaseline(t *testing.T) {
	for _, levels := range []int{1, 2, 4, 8} {
		msg := deepNestedMessage(levels, 32)

		iterParts := countDeepIterParts(t, msg, WithMaxNesting(levels))
		baseParts := countBaselineParts(t, bufio.NewReader(strings.NewReader(msg)), textproto.Header{}, true)

		// Every level holds one leaf and one part of the next level down, and
		// the innermost holds two leaves, so each level contributes two parts.
		want := 2 * levels
		if iterParts != want {
			t.Errorf("%d levels: iterator saw %d parts, want %d", levels, iterParts, want)
		}
		if baseParts != want {
			t.Errorf("%d levels: baseline saw %d parts, want %d", levels, baseParts, want)
		}
		if iterParts != baseParts {
			t.Errorf("%d levels: iterator %d, baseline %d", levels, iterParts, baseParts)
		}
	}
}

func countDeepIterParts(t *testing.T, input string, opts ...Option) int {
	t.Helper()

	iter, err := NewFromPool(strings.NewReader(input), opts...)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	defer iter.Free()

	hdr, err := iter.ReadHeader()
	if err != nil {
		t.Fatalf("read root header: %v", err)
	}
	return countIterParts(t, iter, hdr)
}
