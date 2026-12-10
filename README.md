# go-mimeiter

MIME tree iterator for Go. Reads a message from a plain `io.Reader` and walks
its structure — multiparts, embedded messages, prologues, epilogues — through a
single iterator with exact byte accounting.

## Why

`github.com/emersion/go-message` is the reference implementation for parsing
headers and writing MIME, and this package keeps using its `textproto` for both.
What it does not do is let a caller observe the whole byte stream: its multipart
reader wraps the input in a second `bufio.Reader` per nesting level, drops the
multipart prologue and epilogue, and gives no byte or line offsets.

That is a problem for a message store, which needs to record where every part
lives in the stored file, has to preserve the prologue and epilogue so a
message can be reproduced byte for byte, and must not decode parts it will
never look inside.

## Requirements this package is built around

- One `Iter` per message, at any nesting depth.
- `message/rfc822` and `message/global` are another header-then-body level, not
  a new iterator, so a multipart inside an embedded message is parsed by the
  same `Iter`.
- One `bufio.Reader` per message.
- The prologue and epilogue are readable and can be saved.
- `prologue || RawDelimiter₁ || RawHeader₁ || body₁ || … || epilogue == input`
  for RFC-conforming messages.
- `go-message/textproto` remains the header parser and the MIME writer; this
  package replaces only the structure scanner.
- Bounded work on hostile input: nesting depth, header size and delimiter line
  length are all limitable, and no part body is ever buffered whole.

## Installing

```sh
go get github.com/foxcpp/go-mimeiter
```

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

Part sizes come from offsets rather than arithmetic on counts:

```go
headerSize := bodyStart - begin.DelimiterOffset
contentSize := iter.Offset() - bodyStart
```

Embedded messages need no special calls:

```go
mimeHdr, err := iter.ReadHeader()      // the part's own header
innerHdr, err := iter.ReadHeader()     // message/rfc822's message header
innerBoundary := boundaryOf(innerHdr)
err = iter.EnterMultipart(innerBoundary)
```

## Behaviour worth knowing

**`Lines()` counts CRLF.** LF-only input reports zero lines while `Offset()`
still advances. This matches what a message store records today.

**Scratch slices.** `RawHeader()` and `PartBegin.RawDelimiter` reuse
iterator-owned storage. The header slice is valid until the next `ReadHeader`,
`NextPart` or `Reset`; the delimiter slice until the next `NextPart`,
`ExitMultipart`, `ReadHeader` or `Reset`. Copy them to keep them.

**`ReadHeader` is optional and repeatable.** Skipping it treats the header bytes
as ordinary content. The iterator cannot know how many header blocks a section
has, so reading past the first one into body bytes consumes them as a header.

**Buffer floor.** `WithMaxDelimiterLineSize` (default 4096) sizes the iterator's
buffer, because delimiter classification uses `Peek` and `Peek` cannot see past
the buffer. A caller-supplied `*bufio.Reader` smaller than the limit is
rejected with `ErrInvalidLimit`, as is a limit below `MinBufferSize` (78, the
longest legal delimiter line).

**Encoded bodies stop the scan.** A `multipart/*` or `message/rfc822` part
encoded with base64 or quoted-printable has no visible delimiter in the
encoded stream. RFC 2045 restricts those types to 7bit, 8bit and binary, but
check anyway before descending.

## Limitations

- No writer. Use `textproto.MultipartWriter` to generate; it can set the
  boundary and accept a hand-written prologue and epilogue, but it cannot emit
  `transport-padding`.
- Byte-identical reconstruction requires draining each section.
- No part-count limit.
