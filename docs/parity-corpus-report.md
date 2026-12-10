# Corpus parity report

Results of running the three parity tests against real mail. Both corpora were
converted to CRLF by the user before these runs; the LF-only originals were a
corpus defect, not something the library has to accept while reconstructing
byte-identically.

The tests live in `parity_test.go` and are skipped unless `-mimeiter.corpus`
names a path:

```bash
go test ./ -run 'TestReadParity|TestWriteParity|TestReconstruction' \
    -count=1 -v -mimeiter.corpus=/home/foxcpp/TestData/tdwg-lit.split
```

A path to a single `.eml` file runs exactly that one file, which is the
debugging entry point.

## What each test asserts

| Test | Assertion |
|---|---|
| `TestReadParity` | Both parsers produce the same node records: path, depth, content type, leaf body length and leaf body SHA-256 |
| `TestWriteParity` | Both parses, re-emitted through `go-message`'s `MultipartWriter`, are byte-identical |
| `TestReconstruction` | The spans `Iter` reports (headers, delimiters, bodies, prologue, epilogue) concatenate to the original file, byte for byte |

Write parity uses the same writer on both sides on purpose. `MultipartWriter`
cannot emit transport padding, the leading CRLF before a first delimiter, or an
epilogue, so feeding only one side through it would measure the writer instead
of the parser. With the same writer on both sides those artifacts cancel and any
difference is a parse difference. Container framing is therefore not covered by
`TestWriteParity`; `TestReconstruction` covers it, without involving the
baseline at all.

There is no allowance table and no per-file allowlist. A divergence fails the
run and is reported; it is not absorbed.

## `tdwg-lit.split`

45 files, 770 300 bytes, largest 132 KiB, nesting depth 2, 24 files with a
non-empty prologue, 22 with a non-empty epilogue.

| Test | Result |
|---|---|
| `TestReadParity` | `checked=45 size-skipped=0 agreeing=45 both-rejected=0 one-sided-errors=0 differing=0` |
| `TestWriteParity` | `checked=45 size-skipped=0 agreeing=45 both-rejected=0 one-sided-errors=0 differing=0` |
| `TestReconstruction` | `checked=45 size-skipped=0 exact=45 rebuild-errors=0 reconstruction-mismatches=0` |

All three pass. Single-file mode was exercised on `email_1.eml`:
`checked=1 size-skipped=0 agreeing=1`.

## Known divergences, not exercised by this corpus

These were confirmed synthetically on malformed input. None of them occurs in
either corpus; if one appears in a future corpus the test fails and names the
file, which is the intended behaviour.

| Condition | `go-message` | `go-mimeiter` |
|---|---|---|
| close-delimiter followed by junk (`--b--junk`) | error `expecting a new Part` | accepted as the final delimiter |
| `--boundary-x` | error `multipart: unexpected line in Next()` | treated as body bytes |
| truncated multipart | `multipart: NextPart: EOF` | `ErrTruncatedMultipart` |
| zero-length part header (`--b\r\n--b--`) | `malformed MIME header line` | empty header, valid part |
| bare-LF final delimiter after CRLF parts | `expecting a new Part` | accepted |

### Defect found in `go-mimeiter`, documented and deliberately not fixed

`--b--junk` is accepted as a close-delimiter with `RawDelimiter == "\r\n--b--"`,
leaving `junk` as epilogue. The library's own spec says a close-delimiter is
`--boundary--` followed by optional LWSP then CRLF or EOF, and anything else is
body. Cause: `classifyDelimiter`'s `case '-'` branch validates `rest[pad+1] ==
'-'` and returns `delimFinal` without checking what follows the second dash,
while the `'\n'` and `'\r'` branches both validate their terminator.

Fixing it would make the parser stricter than `go-message` (which errors), so it
needs its own decision. It does not occur in either corpus.

## Baseline's own round-trip

Not part of any test in this repository, but measured while designing the
report: `go-message`'s read-then-write round-trip reproduces only 20 of these 45
files exactly. Every failure is prologue or epilogue loss, not a parse error.
That is the limitation this library exists to remove, and it is why write parity
compares the two parses through a shared writer rather than comparing
`go-message`'s output against the original.
