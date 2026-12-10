# AGENTS.md

`go-mimeiter` is a single Go package (module `github.com/foxcpp/go-mimeiter`)
living at the repository root. It is a MIME structure scanner: it walks
multiparts and embedded messages from a plain `io.Reader` and reports exact byte
offsets. It does **not** parse headers or write MIME — that stays in
`github.com/emersion/go-message/textproto`.

## Commands

```sh
go test ./...                                   # normal run (parity/fuzz seeds included, corpus tests skipped)
go test ./ -run 'TestName' -count=1             # one test, no cache
go test ./ -run '^$' -bench 'Multipart' -benchmem   # benchmarks only (compiled as tests, run=none)
go test ./ -run '^$' -fuzz '^FuzzIter$'          # fuzz (no fuzz/ seed dir; seeds are inline)
gofmt -l . && go vet ./... && golangci-lint run ./...
```

`golangci-lint` is installed locally and has no repo config — it runs defaults.
There is no CI workflow; verification is the command chain above. The
`openspec/` directory is gitignored.

Go directive is `go 1.26`. Only runtime dependency is `go-message` (v0.18.2);
`testify` is test-only.

## API invariants that are easy to get wrong

- **Descend with the boundary from `Content-Type`, never `Iter.Boundary()`.**
  `Boundary()` reports the *current* frame; inside a nested part that is the
  enclosing frame's boundary, and re-entering with it returns
  `ErrDuplicateBoundary`. Read the child boundary via
  `mime.ParseMediaType(hdr.Get("Content-Type"))`.
- **Scratch slices are reused.** `RawHeader()` and `PartBegin.RawDelimiter`
  alias iterator-owned storage and have different lifetimes (see their doc
  comments). Copy them before the next `ReadHeader`/`NextPart`/`ExitMultipart`/
  `Reset` that invalidates them.
- **`Read` returns `io.EOF` at a section end without consuming the delimiter.**
  The caller must call `NextPart` to advance. Truncated frames surface as
  `ErrTruncatedMultipart`, not plain EOF.
- **`Lines()` counts CRLF pairs only.** LF-only input reports zero lines while
  `Offset()` still advances.
- **Buffer floor.** `WithMaxDelimiterLineSize` (default 4096) sizes the internal
  buffer because delimiter classification uses `Peek`. A caller-supplied
  `*bufio.Reader` smaller than the limit, or a limit below `MinBufferSize` (78),
  is rejected with `ErrInvalidLimit`.
- **No writer.** Byte-identical replay is done by re-emitting the spans the
  iterator reports. Generation goes through `textproto.MultipartWriter`.
- Defaults: `DefaultMaxMultipartNesting = 6`, header block cap 1 MiB.

## Tests

- Most tests are in `package mimeiter` (internal access is intentional via a
  `readerView` helper); `example_test.go` is `package mimeiter_test` and its
  examples are run as tests with exact output.
- Shared fixtures live in the test files: `testMultipartBody(sep)`,
  `embeddedInput`, `nestedInput`, `onePartMultipart(size)`, and the parity
  walkers `walkIter`/`walkBaseline`/`rebuildIter`.
- **Corpus parity tests are opt-in.** `TestReadParity`, `TestWriteParity`, and
  `TestReconstruction` skip unless `-mimeiter.corpus=<file|dir>` is passed, so
  `go test ./...` gives them no coverage:

  ```sh
  go test ./ -run 'TestReadParity|TestWriteParity|TestReconstruction' -count=1 -v \
      -mimeiter.corpus=/path/to/corpus
  ```

  `-mimeiter.corpus.maxbytes` (default 4 MiB) skips large files in a directory
  scan; `-mimeiter.corpus.all` disables the cap. A single file runs that message
  only. A scan yielding no comparable file fails rather than passing empty.
- `FuzzIter` asserts only invariants that hold for any input (monotonic
  offset/lines, scratch-slice stability, non-empty boundary inside a frame). A
  panic is a bug.

## Intentional divergence from go-message

The parity tests compare against `go-message/textproto`, but the two are allowed
to differ on malformed input (e.g. junk after a close-delimiter, zero-length part
headers, truncated frames). These differences are specified and catalogued in
`docs/parity-corpus-report.md` — do not "fix" the iterator to match
`go-message`'s errors. There is no allowance table or per-file allowlist: any
divergence on well-formed input fails the run.

## Benchmarking

`BenchmarkMultipart` and `BenchmarkMultipartBaseline` (and `BenchmarkDeepNested`
in `bench_deep_test.go`) compare this package against `go-message`. README has
the current numbers; re-run the benchmark commands above rather than trusting
prose.
