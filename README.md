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

## Performance

`BenchmarkMultipart` and `BenchmarkMultipartBaseline` measure the same work
against `go-message/textproto`, with the baseline given the most favourable
setup available: one `bufio.Reader` handed to `NewMultipartReader` with no extra
per-nesting-level wrapper, and none of the offset, line-count or framing work
the iterator performs unconditionally.

On a 1 MiB single-part multipart body (Go 1.26, linux/amd64):

| | ns/op | MB/s | allocs/op |
|---|---|---|---|
| `go-message/textproto` | 245 000 | 4 280 | 32 |
| `go-mimeiter` | 59 100 | 17 742 | 30 |
| `go-mimeiter`, body skipped | 50 400 | 20 825 | 30 |

Roughly 4× the throughput for the same output, and that ratio holds when the
copy buffer is varied from 4 KiB to 1 MiB, so it is not an artifact of `io.Copy`
buffer sizing. The cause is in `partReader.Read`: it re-scans buffered content
on each call and returns at most one buffer window, where the iterator hands
buffered bytes straight to the caller.

Tree-walking overhead is a tie: on a deeply nested message with small parts both
run at about 11.8 µs, the iterator with 64 allocations against 72. The
advantage is in streaming body bytes, not in navigating structure.

`BenchmarkDeepNested` measures the case that combines both: a generated tree of
four and eight nested multiparts, where every level holds a leaf body and every
body is read to the end (4 KiB leaves):

| | ns/op | MB/s | allocs/op |
|---|---|---|---|
| `go-message/textproto`, 4 levels | 42 300 | 495 | 140 |
| `go-mimeiter`, 4 levels | 31 300 | 670 | 121 |
| `go-message/textproto`, 8 levels | 94 200 | 400 | 268 |
| `go-mimeiter`, 8 levels | 59 100 | 640 | 222 |

So the advantage grows with depth — about 1.36× at four levels and 1.60× at
eight — because the baseline pays its per-part re-scan cost once per level while
the iterator pays a single pass.

```sh
go test ./ -run '^$' -bench 'Multipart' -benchmem
go test ./ -run '^$' -bench 'BenchmarkDeepNested' -benchmem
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

## Testing against go-message

`parity_test.go` compares this package with `go-message/textproto` over a
directory of `.eml` files. The tests skip unless a corpus is named, so the
normal test run is unaffected:

```bash
go test ./ -run 'TestReadParity|TestWriteParity|TestReconstruction' -v \
    -mimeiter.corpus=/path/to/corpus
```

Pointing `-mimeiter.corpus` at a single file runs only that file, which is the
way to investigate one message.

| Test | What it proves |
|---|---|
| `TestReadParity` | Both parsers produce the same tree: path, depth, content type, leaf body length and SHA-256 |
| `TestWriteParity` | Both parses, re-emitted through `go-message`'s `MultipartWriter`, are byte-identical |
| `TestReconstruction` | The spans `Iter` reports concatenate to the original file, byte for byte |

`TestWriteParity` feeds both sides through the same writer on purpose. That
writer cannot emit an epilogue, transport padding, or the leading CRLF before a
first delimiter, so using it on one side only would measure the writer instead
of the parser. Container framing is therefore proved by `TestReconstruction`,
which needs no baseline.

The writer also swallows `WriteHeader`'s error inside `CreatePart` on both
sides, so a part header containing a bare CRLF is scored as agreement on the
same wrong output rather than as a divergence.

`-mimeiter.corpus.maxbytes` (default 4 MiB) skips large files during a directory
scan; `-mimeiter.corpus.all` disables the cap. A scan that yields no file fails
the run instead of passing with nothing compared.

There is no allowance table and no per-file allowlist: any divergence fails the
run. Results over both corpora used during development, and the malformed-input
classes where the two parsers deliberately differ, are in
[`docs/parity-corpus-report.md`](docs/parity-corpus-report.md).
