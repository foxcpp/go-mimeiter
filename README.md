# go-mimeiter

> Specialized MIME parser for byte-perfect splitting and reconstructing of arbitrary MIME trees.

This library provides one struct - `Iter`. It Reads a message from a plain `bufio.Reader`
and walks its structure — multiparts, embedded messages, prologues, epilogues — through a
single iterator with exact byte accounting.

## Features

- `message/rfc822` and `message/global` are another header-then-body level, not
  a new iterator, so a multipart inside an embedded message is parsed by the
  same `Iter`.
- One `bufio.Reader` per message.
- The MIME prologue and epilogue are readable and can be saved.
- `prologue || RawDelimiter₁ || RawHeader₁ || body₁ || … || epilogue == input`
  for RFC-conforming messages.
- `go-message/textproto` remains the header parser and the MIME writer; this
  package replaces only the structure scanner.
- Bounded work on hostile input: nesting depth, header size and delimiter line
  length are all limitable, and no part body is ever buffered whole.

## Usage

```go
iter, err := mimeiter.New(r)
if err != nil {
	return err
}

root, err := iter.ReadHeader()
if err != nil {
	return err
}

_ = root  // dispatch on Content-Type from here
```

Walking a multipart body, recording where each part starts and what framing was
consumed:

```go
if err := iter.EnterMultipart(boundary); err != nil {
	return err
}

// The prologue is readable like any other section.
prologue, err := io.ReadAll(iter)
if err != nil {
	return err
}

for {
	begin, err := iter.NextPart()
	if err != nil {
		return err
	}
	if begin.Final {
		break
	}
	// begin.DelimiterOffset is where the framing starts,
	// begin.RawDelimiter is the framing itself.

	hdr, err := iter.ReadHeader()
	if err != nil {
		return err
	}
	bodyStart := iter.Offset()
	_ = bodyStart
	_ = hdr

	if _, err := io.Copy(dst, iter); err != nil {
		return err
	}
}

// The epilogue follows the close-delimiter.
epilogue, err := io.ReadAll(iter)
if err != nil {
	return err
}

if err := iter.ExitMultipart(); err != nil {
	return err
}
```

Embedded messages (e.g. `message/rfc822`) need no special calls:

```go
mimeHdr, err := iter.ReadHeader()      // the part's own header
innerHdr, err := iter.ReadHeader()     // message/rfc822's message header
innerBoundary := boundaryOf(innerHdr)
err = iter.EnterMultipart(innerBoundary)
```

## Performance

go-mimeiter is mostly on-par with go-message/textproto perfomance-wise. go-mimeiter is 
slightly more efficient on deeply nested multiparts due to reduced re-buffering costs.

See `bench_*_test.go`

| Implementation, nesting | ns/op | MB/s | allocs/op |
|---|---|---|---|
| `go-message/textproto`, 4 levels | 42 300 | 495 | 140 |
| `go-mimeiter`, 4 levels | 31 300 | 670 | 121 |
| `go-message/textproto`, 8 levels | 94 200 | 400 | 268 |
| `go-mimeiter`, 8 levels | 59 100 | 640 | 222 |

## Caveats

**`Lines()` counts CRLF.** LF-only input reports zero lines while `Offset()`
still advances.

**Scratch slices.** `RawHeader()` and `PartBegin.RawDelimiter` reuse
iterator-owned storage. The header slice is valid until the next `ReadHeader`,
`NextPart` or `Reset`; the delimiter slice until the next `NextPart`,
`ExitMultipart`, `ReadHeader` or `Reset`. Copy them to keep them.

**`ReadHeader` is optional and repeatable.** Skipping it treats the header bytes
as ordinary content. The iterator cannot know how many header blocks a section
has, so reading past the first one into body bytes consumes them as a header.

**`ReadHeader` reads header into memory.** This is necessary to correctly 
count bytes and lines consumed by header while reusing go-message parser. 

**Buffer floor.** `WithMaxDelimiterLineSize` (default 4096) sizes the iterator's
buffer, because delimiter classification uses `Peek` and `Peek` cannot see past
the buffer. A caller-supplied `*bufio.Reader` smaller than `MinBufferSize` (78) is
rejected with `ErrInvalidLimit`.

**Encoded bodies stop the scan.** A `multipart/*` or `message/rfc822` part
encoded with base64 or quoted-printable has no visible delimiter in the
encoded stream. RFC 2045 restricts those types to 7bit, 8bit and binary, but
check anyway before descending.

## Limitations

- No writer. Use `go-message/textproto.MultipartWriter` to generate; it can set the
  boundary and accept a hand-written prologue and epilogue, but it cannot emit
  `transport-padding`.
- Byte-identical reconstruction requires draining each section.
- No part-count limit.