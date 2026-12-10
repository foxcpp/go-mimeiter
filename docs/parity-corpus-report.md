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

## `Inbox.split`

7667 files, 639 148 250 bytes, largest 29 MiB (`email_1228.eml`, 30 353 023
bytes), nesting depth 3, 376 files with a non-empty prologue, 685 with a
non-empty epilogue. Six files exceed the default 4 MiB per-file cap, so the
default run skips them: `email_1228.eml` (30 353 023 bytes), `email_1543.eml`
(29 522 382), `email_1452.eml` (28 466 602), `email_7376.eml` (16 340 101),
`email_3491.eml` (5 101 793) and `email_3073.eml` (4 591 849).

### Default size cap (`-mimeiter.corpus.maxbytes` = 4 MiB)

| Test | Result |
|---|---|
| `TestReadParity` | `checked=7661 size-skipped=6 agreeing=7661 both-rejected=0 one-sided-errors=0 differing=0` |
| `TestWriteParity` | `checked=7661 size-skipped=6 agreeing=7661 both-rejected=0 one-sided-errors=0 differing=0` |
| `TestReconstruction` | `checked=7661 size-skipped=6 exact=7661 rebuild-errors=0 reconstruction-mismatches=0` |

### Every file, including the oversized ones (`-mimeiter.corpus.all`)

| Test | Result |
|---|---|
| `TestReadParity` | `checked=7667 size-skipped=0 agreeing=7667 both-rejected=0 one-sided-errors=0 differing=0` |
| `TestWriteParity` | `checked=7667 size-skipped=0 agreeing=7667 both-rejected=0 one-sided-errors=0 differing=0` |
| `TestReconstruction` | `checked=7667 size-skipped=0 exact=7667 rebuild-errors=0 reconstruction-mismatches=0` |

The 29 MiB messages reconstruct byte-exactly like the rest.

No file was re-run in single-file mode, because nothing failed. The whole set of
three tests finishes in about six seconds on this corpus, so the `-timeout 5m`
in the commands above is defensive only.

### Combined totals across both corpora

7712 files, 639 918 550 bytes: read parity 7712/7712 agreeing, write parity
7712/7712 byte-identical, reconstruction 7712/7712 exact. Zero divergences of
any kind.

## Known divergences, not exercised by this corpus

These were confirmed synthetically on malformed input. None of them occurs in
either corpus; if one appears in a future corpus the test fails and names the
file, which is the intended behaviour.

| Condition | `go-message` | `go-mimeiter` |
|---|---|---|
| close-delimiter followed by junk (`--b--junk`) | error `expecting a new Part` | accepted as the final delimiter |
| `--boundary-x` | error `expecting a new Part; got line "--b-x\r\n"` | treated as body bytes |
| truncated multipart | `multipart: NextPart: EOF` | `ErrTruncatedMultipart` |
| zero-length part header (`--b\r\n--b--`) | `malformed MIME header line` | empty header, valid part |
| bare-LF final delimiter after CRLF parts | `expecting a new Part` | accepted |
| truncated enclosing frame whose inner epilogue is non-empty | one failure recorded at the outer level | the same failure recorded at the inner and outer level, so the record counts differ |

The last row is a false positive of the record-count comparison on
already-malformed input, not a behavioural difference: both parsers reject the
message, they just attach the failure to a different number of enclosing levels.
It cannot occur on a corpus of well-formed messages, and it is not treated as a
behavioural divergence.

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
report: `go-message`'s read-then-write round-trip reproduces only 20 of the 45
`tdwg-lit` files and 6580 of the 7667 `Inbox` files exactly. Every failure is
prologue or epilogue loss, not a parse error — 677 lose framing at a delimiter,
385 are 2 bytes short, 24 are 4 bytes short and 1 is 6 bytes short, the shortfall
being 2 bytes of epilogue per nested level. That is the limitation this library
exists to remove, and it is why write parity compares the two parses through a
shared writer rather than comparing `go-message`'s output against the original.
