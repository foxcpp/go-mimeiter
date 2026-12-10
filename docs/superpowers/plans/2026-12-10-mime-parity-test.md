# MIME Parser Parity Test Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add an opt-in test that proves `go-mimeiter` and `go-message/textproto` observe identical bytes when reading real mail, and that `go-mimeiter`'s parse is faithful enough to be handed to go-message's own writer.

**Architecture:** One test file, `parity_test.go`, gated on a `-mimeiter.corpus` flag so it never runs in a normal `go test ./...`. Three independent assertions, none of which knows anything about a particular corpus:

1. **Read parity** — both implementations walk a message and emit a flat record per node (path, depth, content type, leaf body SHA-256 and length). The records must be equal.
2. **Write parity** — both implementations read the message and feed it to *go-message's own* `MultipartWriter`. The two outputs must be byte-identical. Writer artifacts (canonical framing, dropped prologue/epilogue) are identical on both sides by construction, so any difference is a genuine parse difference.
3. **Reconstruction** — `go-mimeiter`'s own reported framing spans, concatenated, must reproduce the input file byte for byte. This is the control that distinguishes "our read lost data" from "the writer cannot express it".

**Tech Stack:** Go 1.26, `github.com/emersion/go-message v0.18.2` (`textproto` only), `github.com/stretchr/testify` (`require`), standard `testing`, `flag`, `crypto/sha256`, `mime`, `bytes`.

**Spec:** `openspec/changes/go-mimeiter/specs/mime-tree-iteration/spec.md`, `specs/byte-accurate-accounting/spec.md`, `specs/parse-resource-limits/spec.md` (store `maddy-mail`).

## Global Constraints

- Module `github.com/foxcpp/go-mimeiter`, Go 1.26. Work in `.worktrees/mimeiter-impl`.
- Public API is settled and must not change: `New(io.Reader, ...Option) (*Iter, error)`, `ReadHeader() (textproto.Header, error)`, `RawHeader() []byte`, `EnterMultipart(string) error`, `NextPart() (PartBegin, error)`, `ExitMultipart() error`, `Read([]byte) (int, error)`, `Offset() int64`, `Lines() int`, `Boundary() string`, `Free()`.
- The parity test is **opt-in**. It must be skipped, not failed, when no corpus flag is given.
- **No corpus-specific expectations anywhere.** No allowance table, no per-file allowlists, no filename matching. The same code must produce the same verdict on any corpus of RFC-conforming mail. Known divergences are documented in a report, never encoded as passes.
- **Never call `Iter.Boundary()` to obtain a child part's boundary.** It returns the boundary of the frame currently being iterated, which inside a nested part is the *enclosing* frame's boundary; using it re-enters with the parent's boundary and produces `ErrDuplicateBoundary`. Always take the boundary from `mime.ParseMediaType(hdr.Get("Content-Type"))`. `Boundary()` is for reporting the current frame, not for descending.
- Do not fix any behavioural difference found by this test in this change. Observations are recorded, not acted on.
- Gate, always after `go clean -testcache`: `gofmt -l .` → `go vet ./...` → `golangci-lint run ./...` → `go test ./ -race -count=1`.
- Commits use `--no-gpg-sign` and footer `Assisted-By: OpenCode (Deepseek V4 Flash (Latest))`.
- In-code docs describe current state only; never narrate that something was changed or removed.
- No `find /`; no system-wide searches.

## Findings from reconnaissance (measured, not assumed)

Corpora, after the user converted them to CRLF:

| Corpus | Files | Bytes | Max file | Nesting depth | With prologue | With epilogue |
|---|---|---|---|---|---|---|
| `~/TestData/tdwg-lit.split` | 45 | 770 300 | 132 KiB | 2 | 24 | 22 |
| `~/TestData/Inbox.split` | 7667 | 639 148 250 | 29 MiB | 3 | 376 | 685 |

All 7712 files are fully CRLF (no lone LF, no lone CR), parse to `Offset() == len(file)`, and parse under default limits with zero limit hits.

Measured probe results (throwaway modules, since deleted):

- `go-mimeiter` span concatenation reproduces the original file byte-for-byte on **7667/7667** Inbox files and **45/45** tdwg-lit files.
- `go-message`'s own round-trip reproduces only 6580/7667 and 20/45. **All 1087 failures are prologue/epilogue loss, none is a parse error** — 677 lose framing at a delimiter, 385 are 2 bytes short (epilogue), 24 are 4 bytes short, 1 is 6 bytes short. This is the limitation requirement 4 exists to remove.
- **Both implementations, fed through go-message's `MultipartWriter`, are byte-identical on 45/45 tdwg-lit files.** This is the basis of write parity.

Divergence classes confirmed synthetically on malformed input (documented, **not** encoded as passes):

| Condition | `go-message` | `go-mimeiter` |
|---|---|---|
| close-delimiter + junk (`--b--junk`) | error `expecting a new Part` | accepted as final |
| `--boundary-x` | error `multipart: expecting a new Part; got line "--b-x\r\n"` | body bytes |
| truncated multipart | `multipart: NextPart: EOF` | `ErrTruncatedMultipart` |
| zero-length part header (`--b\r\n--b--`) | `malformed MIME header line` | empty header, valid part |
| bare-LF final delimiter | `expecting a new Part` | accepted |

None of these occur in the CRLF-converted corpora. If a corpus does contain one, the test fails and the report names it; that is the intended behaviour, not a bug to work around.

**Defect found in `go-mimeiter` (documented, deliberately not fixed):** `--b--junk` is accepted as a close-delimiter with `RawDelimiter == "\r\n--b--"`, leaving `junk` as epilogue. This violates the library's own spec, which says a close-delimiter is `--boundary--` then optional LWSP then CRLF/EOF, anything else being body. Cause: `iterator.go` `classifyDelimiter`'s `case '-'` branch validates `rest[pad+1] == '-'` and returns `delimFinal` without checking what follows the second dash, while the `'\n'` and `'\r'` branches both validate their terminator. Record this in the report; do not fix it here.

## Review Focus

- **Both sides must fail identically.** If both reject a file, that is agreement, not a difference — and must be counted separately so the summary is not a false pass over files nobody parsed.
- **Only one side fails.** Report which side, and the error, since that is what an operator debugs. Never report a bare "mismatch".
- **A 29 MiB file** must not be counted as a difference just because it exceeds the default size cap. It is skipped and counted as skipped.
- **A corpus path that does not exist** must fail loudly with the path named; silently skipping a typo'd path would report a clean pass over nothing.
- **A single-file path** must run exactly that file — the one-off debugging mode.
- **A reconstruction difference** must name the first differing byte offset and show the surrounding bytes on both sides. "Reconstruction differs" alone is unactionable.
- **Total part count of 0 on one side and >0 on the other** must be reported as a structural difference with both counts, not as a silent length mismatch.

---

### Task 1: Flags and corpus discovery

**Files:**
- Create: `parity_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces: `corpusFlag`, `corpusMaxBytes`, `corpusAll` (package-scope `flag` vars); `func corpusFiles(t *testing.T, path string) (files []string, skipped int)`.

- [ ] **Step 1: Write the failing test**

```go
func TestCorpusDiscoverSingleFile(t *testing.T) {
	dir := t.TempDir()
	one := filepath.Join(dir, "single.eml")
	require.NoError(t, os.WriteFile(one, []byte("A: v\r\n\r\n"), 0o600))

	files, skipped := corpusFiles(t, one)
	require.Equal(t, []string{one}, files)
	require.Zero(t, skipped)
}

func TestCorpusDiscoverDirectoryIsSortedAndFiltered(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"b.eml", "a.eml", "notes.txt"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("A: v\r\n\r\n"), 0o600))
	}

	files, _ := corpusFiles(t, dir)
	require.Equal(t, []string{filepath.Join(dir, "a.eml"), filepath.Join(dir, "b.eml")}, files)
}

func TestCorpusDiscoverSkipsOversizedUnlessAll(t *testing.T) {
	dir := t.TempDir()
	big := filepath.Join(dir, "big.eml")
	require.NoError(t, os.WriteFile(big, bytes.Repeat([]byte("x"), 64), 0o600))

	files, skipped := corpusFiles(t, dir)
	require.Empty(t, files)
	require.Equal(t, 1, skipped)
}

func TestCorpusDiscoverMissingPathFails(t *testing.T) {
	require.Panics(t, func() { corpusFiles(t, filepath.Join(t.TempDir(), "absent")) })
}
```

For the skip test to be meaningful, `corpusFiles` must read the size limit from the package var, so the test sets `*corpusMaxBytes = 32` and `*corpusAll = false` around the call, restoring with `t.Cleanup`.

- [ ] **Step 2: Run to verify failure**

Run: `go test ./ -run 'TestCorpusDiscover' -count=1`
Expected: FAIL — `corpusFiles` undefined.

- [ ] **Step 3: Implement the flags and `corpusFiles`**

Flags at package scope so `go test ./ -mimeiter.corpus=...` works without a `TestMain`: `-mimeiter.corpus` (string, the path), `-mimeiter.corpus.maxbytes` (int64, default `4<<20`), `-mimeiter.corpus.all` (bool, include oversized).

`corpusFiles` takes `*testing.T` so a missing or unreadable path is `t.Fatalf` naming it. A file path returns that one element. A directory returns `*.eml` entries (non-recursive) sorted by name. Files above the limit are counted into `skipped` unless `-mimeiter.corpus.all`.

- [ ] **Step 4: Run to verify pass**

Run: `go test ./ -run 'TestCorpusDiscover' -count=1 -v`
Expected: PASS (4 tests).

- [ ] **Step 5: Commit**

```bash
git add parity_test.go
git commit --no-gpg-sign -m "test: add corpus discovery for the parity test" -m "Assisted-By: OpenCode (Deepseek V4 Flash (Latest))"
```

---

### Task 2: The comparable node record

**Files:**
- Test: `parity_test.go`

**Interfaces:**
- Consumes: `corpusFiles`.
- Produces: `type nodeRecord struct { Path string; Depth int; ContentType string; BodyLen int64; BodySHA [32]byte; Err string }`; `func oneLine(n nodeRecord) string`.

- [ ] **Step 1: Write the failing test**

```go
func TestNodeRecordLineDistinguishesBody(t *testing.T) {
	a := nodeRecord{Path: "0.1", Depth: 2, ContentType: "text/plain", BodyLen: 4}
	b := a
	b.BodySHA[0] = 1

	require.Equal(t, "0.1 d2 text/plain len=4 sha=0000", oneLine(a))
	require.NotEqual(t, oneLine(a), oneLine(b))
}

func TestNodeRecordLineShowsError(t *testing.T) {
	require.Equal(t, "0 d1 !boom", oneLine(nodeRecord{Path: "0", Depth: 1, Err: "boom"}))
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./ -run 'TestNodeRecordLine' -count=1`
Expected: FAIL — `nodeRecord` / `oneLine` undefined.

- [ ] **Step 3: Implement the record and `oneLine`**

`oneLine` renders path, depth, content type, body length, the first two bytes of the hash in hex, or the error. Two records are equal exactly when the two parsers agreed. A failed node has neither content type nor length, so the error form omits both.

- [ ] **Step 4: Run to verify pass**

Run: `go test ./ -run 'TestNodeRecordLine' -count=1 -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add parity_test.go
git commit --no-gpg-sign -m "test: add comparable parse-tree record for parity comparison" -m "Assisted-By: OpenCode (Deepseek V4 Flash (Latest))"
```

---

### Task 3: The go-message read walker

**Files:**
- Test: `parity_test.go`

**Interfaces:**
- Consumes: `nodeRecord`.
- Produces: `func walkBaseline(data []byte) []nodeRecord`; helpers `baselineNode(r io.Reader, path string, depth int, out *[]nodeRecord)`.

- [ ] **Step 1: Write the failing test**

```go
func TestWalkBaselineSimpleMultipart(t *testing.T) {
	msg := []byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\none\r\n--b\r\nContent-Type: text/plain\r\n\r\ntwo\r\n--b--\r\n")

	got := walkBaseline(msg)
	require.Len(t, got, 3)
	require.Equal(t, "0", got[0].Path)
	require.Equal(t, "multipart/mixed", got[0].ContentType)
	require.Equal(t, "0.0", got[1].Path)
	require.Equal(t, int64(3), got[1].BodyLen)
	require.Equal(t, "0.1", got[2].Path)
	require.Empty(t, got[1].Err)
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./ -run 'TestWalkBaseline' -count=1`
Expected: FAIL — `walkBaseline` undefined.

- [ ] **Step 3: Implement `walkBaseline`**

Dispatch on `strings.ToLower(mediaType)` from `mime.ParseMediaType(hdr.Get("Content-Type"))`. A `multipart/*` node appends itself, then recurses into `textproto.NewMultipartReader(r, params["boundary"])`, one child per part. A `message/rfc822` or `message/global` node appends itself and recurses at `depth+1`. Anything else is a leaf: `io.Copy` the body into a SHA-256 hasher, recording length and digest.

`textproto.Header` is a struct, so an empty header is `textproto.Header{}`. **`part.Header` from `NextPart` is already parsed** — write it, then read only the body; do not call `textproto.ReadHeader` again inside the part.

Errors attach to the node's `Err` and stop that subtree, never abort the file. Wrap the per-node walk in `recover` so a library panic becomes an `Err` on that node.

- [ ] **Step 4: Run to verify pass**

Run: `go test ./ -run 'TestWalkBaseline' -count=1 -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add parity_test.go
git commit --no-gpg-sign -m "test: walk message trees with go-message textproto" -m "Assisted-By: OpenCode (Deepseek V4 Flash (Latest))"
```

---

### Task 4: The go-mimeiter read walker

**Files:**
- Test: `parity_test.go`

**Interfaces:**
- Consumes: `nodeRecord`.
- Produces: `func walkIter(data []byte, opts ...Option) ([]nodeRecord, error)`.

- [ ] **Step 1: Write the failing test**

```go
func TestWalkIterMatchesBaselineOnPlainMultipart(t *testing.T) {
	msg := []byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\none\r\n--b\r\nContent-Type: text/plain\r\n\r\ntwo\r\n--b--\r\n")

	base := walkBaseline(msg)
	got, err := walkIter(msg)
	require.NoError(t, err)

	require.Len(t, got, len(base))
	for i := range base {
		require.Equal(t, oneLine(base[i]), oneLine(got[i]))
	}
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./ -run 'TestWalkIterMatches' -count=1`
Expected: FAIL — `walkIter` undefined.

- [ ] **Step 3: Implement `walkIter`**

Mirror `walkBaseline`'s record shape exactly. Per multipart: `ReadHeader`, take the boundary from `params["boundary"]` (**never `Iter.Boundary()`**), `EnterMultipart`, drain the prologue with `io.Copy(io.Discard, iter)`, then loop `NextPart` until `Final`, recursing into each part; then drain the epilogue and `ExitMultipart`. A leaf body is `io.Copy`'d into a SHA-256 hasher.

Return a non-nil error only for a root-level failure, where there is no record to attach it to. Nested errors go into `Err`, matching the baseline.

- [ ] **Step 4: Run to verify pass**

Run: `go test ./ -run 'TestWalkIterMatches' -count=1 -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add parity_test.go
git commit --no-gpg-sign -m "test: walk message trees with Iter" -m "Assisted-By: OpenCode (Deepseek V4 Flash (Latest))"
```

---

### Task 5: Read parity over the corpus

**Files:**
- Test: `parity_test.go`

**Interfaces:**
- Consumes: `corpusFiles`, `walkBaseline`, `walkIter`, `oneLine`, the flags.
- Produces: `type parityResult struct { Name string; Base, Iter int; Differences []string; Err string }`; `func compareRead(name string, data []byte) parityResult`; `func TestReadParity(t *testing.T)`.

- [ ] **Step 1: Write the failing test**

```go
func TestCompareReadReportsDivergence(t *testing.T) {
	// A close-delimiter followed by junk is a documented divergence: go-message
	// rejects it, Iter accepts it as the close-delimiter and treats "junk" as
	// epilogue. Both parsers therefore yield different record counts.
	msg := []byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\none\r\n--b--junk\r\n")

	res := compareRead("inline-divergent", msg)
	require.NotEmpty(t, res.Differences)
	require.Contains(t, strings.Join(res.Differences, "\n"), "record count")
}

func TestCompareReadAgreesOnValidMessage(t *testing.T) {
	msg := []byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\none\r\n--b--\r\n")

	res := compareRead("inline-ok", msg)
	require.Empty(t, res.Differences)
	require.Equal(t, res.Base, res.Iter)
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./ -run 'TestCompareRead' -count=1`
Expected: FAIL — `compareRead` undefined.

- [ ] **Step 3: Implement `compareRead` and `TestReadParity`**

`compareRead` runs both walkers, pairs records positionally, and collects a `oneLine` rendering of each mismatched pair into `Differences`, prefixed by index so an operator can find the node. A length mismatch is recorded as a structural difference naming both counts before the positional walk. A root-level error from either side goes into `Err`.

`TestReadParity` skips when the flag is empty with a message naming `-mimeiter.corpus`. Otherwise it iterates `corpusFiles`, calls `compareRead` per file, and accumulates. It fails if any file has `Differences` or a one-sided `Err`.

Reporting rules:

- One line per file, only when it differs: name, both part counts, first difference.
- Final block: files checked, files skipped for size, files agreeing, files with one-sided errors, per-file difference count.
- Both sides erroring is **agreement**; count it separately as `both rejected`.
- A reconstruction-style dump of every difference is bounded at 20 per file, with truncation stated.

- [ ] **Step 4: Run to verify pass**

Run: `go test ./ -run 'TestCompareRead' -count=1 -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add parity_test.go
git commit --no-gpg-sign -m "test: compare read output of both parsers over a corpus" -m "Assisted-By: OpenCode (Deepseek V4 Flash (Latest))"
```

---

### Task 6: Writer emitters for both parsers

**Files:**
- Test: `parity_test.go`

**Interfaces:**
- Consumes: `Iter`, `textproto`.
- Produces: `func iterToWriter(data []byte, opts ...Option) ([]byte, error)`; `func baselineToWriter(data []byte) ([]byte, error)`; helpers `iterWriteBody(w io.Writer, iter *Iter, hdr textproto.Header) error` and `baselineWriteBody(w io.Writer, hdr textproto.Header, r io.Reader) error`.

- [ ] **Step 1: Write the failing test**

```go
func TestWritersAgreeOnValidMultipart(t *testing.T) {
	msg := []byte("Content-Type: multipart/mixed; boundary=b\r\n\r\nprologue\r\n--b\r\nContent-Type: text/plain\r\n\r\none\r\n--b\r\nContent-Type: text/plain\r\n\r\ntwo\r\n--b--\r\nepilogue\r\n")

	fromIter, err := iterToWriter(msg)
	require.NoError(t, err)
	fromBaseline, err := baselineToWriter(msg)
	require.NoError(t, err)

	require.Equal(t, string(fromBaseline), string(fromIter))
}

func TestWriterPathWritesPartBodies(t *testing.T) {
	msg := []byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\nhello\r\n--b--\r\n")

	out, err := iterToWriter(msg)
	require.NoError(t, err)
	require.Contains(t, string(out), "hello")
	require.Contains(t, string(out), "--b--")
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./ -run 'TestWritersAgree|TestWriterPath' -count=1`
Expected: FAIL — `iterToWriter` / `baselineToWriter` undefined.

- [ ] **Step 3: Implement the emitters**

`iterToWriter` dispatches on `mime.ParseMediaType`. For `multipart/*`: `ReadHeader`, write it, take the boundary from `params["boundary"]`, `EnterMultipart`, discard the prologue with `io.Copy(io.Discard, iter)`, then `textproto.NewMultipartWriter(w)`, `SetBoundary(b)`, loop `NextPart` until `Final` writing each part's header and recursing its body, then `Close`, discard the epilogue, `ExitMultipart`. For `message/rfc822`/`message/global`: `ReadHeader`, write it, recurse. Otherwise write the header, then `io.Copy` the body.

`baselineToWriter` is the same shape over `textproto.NewMultipartReader`, except **`part.Header` is already parsed**, so write it and hand `part` straight to `baselineWriteBody` without a second header read.

Both discard prologue and epilogue deliberately: the comparison isolates parse fidelity, not framing reproduction. Both wrap the walk in `recover`, converting a panic into an error.

- [ ] **Step 4: Run to verify pass**

Run: `go test ./ -run 'TestWritersAgree|TestWriterPath' -count=1 -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add parity_test.go
git commit --no-gpg-sign -m "test: emit both parses through the go-message writer" -m "Assisted-By: OpenCode (Deepseek V4 Flash (Latest))"
```

---

### Task 6b: First differing byte report

Both write parity (Task 7) and reconstruction (Task 8) report a mismatch the same way: the first differing offset with context from each side. It lives here, before either consumer.

**Files:**
- Test: `parity_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces: `type byteDiff struct { Offset int; Want, Got string }`; `func firstByteDiff(want, got []byte) (byteDiff, bool)`.

- [ ] **Step 1: Write the failing test**

```go
func TestFirstByteDiffReportsOffsetAndContext(t *testing.T) {
	d, ok := firstByteDiff([]byte("abcdef"), []byte("abcXef"))
	require.True(t, ok)
	require.Equal(t, 3, d.Offset)
	require.Equal(t, "def", d.Want)
	require.Equal(t, "Xef", d.Got)

	_, ok = firstByteDiff([]byte("same"), []byte("same"))
	require.False(t, ok)
}
```

Context begins **at** the differing offset, so offset 3 of `abcdef` yields `"def"`, not `"cdef"`.

```go
func TestFirstByteDiffHandlesPrefix(t *testing.T) {
	d, ok := firstByteDiff([]byte("abcdef"), []byte("abc"))
	require.True(t, ok)
	require.Equal(t, 3, d.Offset)
	require.Equal(t, "def", d.Want)
	require.Empty(t, d.Got)
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./ -run 'TestFirstByteDiff' -count=1`
Expected: FAIL — `firstByteDiff` undefined.

- [ ] **Step 3: Implement `firstByteDiff`**

Return the first differing offset, with up to 16 bytes of context beginning at that offset from each side, and `false` when the inputs are equal. A shorter input that is a prefix of the longer differs at the shorter one's length.

- [ ] **Step 4: Run to verify pass**

Run: `go test ./ -run 'TestFirstByteDiff' -count=1 -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add parity_test.go
git commit --no-gpg-sign -m "test: report the first differing byte with context" -m "Assisted-By: OpenCode (Deepseek V4 Flash (Latest))"
```

---

### Task 7: Write parity over the corpus

**Files:**
- Test: `parity_test.go`

**Interfaces:**
- Consumes: `corpusFiles`, `iterToWriter`, `baselineToWriter`, `firstByteDiff` (Task 6b).
- Produces: `func TestWriteParity(t *testing.T)`.

- [ ] **Step 1: Write the failing test**

```go
func TestWriteParityEmittersAgreeOnNestedMultipart(t *testing.T) {
	msg := []byte("Content-Type: multipart/mixed; boundary=o\r\n\r\n--o\r\nContent-Type: multipart/alternative; boundary=i\r\n\r\n--i\r\nContent-Type: text/plain\r\n\r\ninner\r\n--i--\r\n--o--\r\n")

	a, err := iterToWriter(msg)
	require.NoError(t, err)
	b, err := baselineToWriter(msg)
	require.NoError(t, err)
	require.Equal(t, string(b), string(a))
}
```

There is no honest way to construct a write divergence without a deliberately broken parser, so no unit test pretends to exercise `TestWriteParity`'s failure path. `TestWriteParity`'s behaviour is verified by Step 4's real corpus run.

- [ ] **Step 2: Run to verify failure**

Run: `go test ./ -run 'TestWriteParityEmitters|TestWriteParity$' -count=1 -v`
Expected: the emitters test FAILS to compile until Task 6 exists, and `TestWriteParity` reports `no tests to run` until Step 3 adds it.

- [ ] **Step 3: Implement `TestWriteParity`**

Skip without the flag. Per file: run both emitters. If both return an error, count as `both rejected` (agreement) and continue. If exactly one errors, record a one-sided error naming the side. If both succeed and the bytes are equal, count as agreeing. Otherwise record the first difference via `firstByteDiff`, naming the offset and showing the surrounding bytes from both sides, and fail.

Final summary: files checked, skipped for size, agreeing, both rejected, one-sided errors, differing, plus the first difference for each differing file.

- [ ] **Step 4: Run to verify pass**

Run: `go test ./ -run 'TestWriteParity' -count=1 -v -mimeiter.corpus=/home/foxcpp/TestData/tdwg-lit.split`
Expected: PASS, 45 files agreeing.

- [ ] **Step 5: Commit**

```bash
git add parity_test.go
git commit --no-gpg-sign -m "test: compare both parses through the writer over a corpus" -m "Assisted-By: OpenCode (Deepseek V4 Flash (Latest))"
```

---

### Task 8: Reconstruction from Iter's own spans

**Files:**
- Test: `parity_test.go`

**Interfaces:**
- Consumes: `Iter`, `corpusFiles`, `firstByteDiff` / `byteDiff` (delivered by Task 6b).
- Produces: `func rebuildIter(data []byte, opts ...Option) ([]byte, error)`; `func TestReconstruction(t *testing.T)`.

- [ ] **Step 1: Write the failing test**

```go
func TestRebuildIterReproducesEpilogue(t *testing.T) {
	msg := []byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\n\r\nx\r\n--b--\r\n\r\n")

	got, err := rebuildIter(msg)
	require.NoError(t, err)
	require.Equal(t, string(msg), string(got))
}

func TestRebuildIterReproducesPaddedDelimiter(t *testing.T) {
	msg := []byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n--b  \r\n\r\nx\r\n--b-- \r\n")

	got, err := rebuildIter(msg)
	require.NoError(t, err)
	require.Equal(t, string(msg), string(got))
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./ -run 'TestRebuildIter' -count=1`
Expected: FAIL — `rebuildIter` undefined.

- [ ] **Step 3: Implement `rebuildIter`**

`rebuildIter` concatenates, in order: the root `RawHeader`, then per part `RawDelimiter`, the part's `RawHeader`, and its body, then the epilogue. **Every scratch slice must be copied into the caller's buffer before the next call**, because `RawHeader` and `RawDelimiter` are invalidated by the next `ReadHeader`/`NextPart`/`ExitMultipart`/`Reset`. Do not use the existing `reconstruct` helpers in `iterator_test.go`: they take `*testing.T` and `require`, and panic rather than returning an error.

`TestReconstruction` skips without the flag, and per file asserts `rebuildIter` output equals the file exactly. A mismatch is **always** a failure, never absorbed: byte-exact reconstruction is this library's guarantee. Report mismatches through `firstByteDiff`.

- [ ] **Step 4: Run to verify pass**

Run: `go test ./ -run 'TestReconstruction' -count=1 -v -mimeiter.corpus=/home/foxcpp/TestData/tdwg-lit.split`
Expected: PASS, 45 files reconstructed exactly.

- [ ] **Step 5: Commit**

```bash
git add parity_test.go
git commit --no-gpg-sign -m "test: verify byte-exact reconstruction from Iter spans over a corpus" -m "Assisted-By: OpenCode (Deepseek V4 Flash (Latest))"
```

---

### Task 9: Run `tdwg-lit.split` and record results

**Files:**
- Create: `docs/parity-corpus-report.md`

**Interfaces:**
- Consumes: `TestReadParity`, `TestWriteParity`, `TestReconstruction`.
- Produces: documented corpus results.

- [ ] **Step 1: Run all three tests**

Run: `go test ./ -run 'TestReadParity|TestWriteParity|TestReconstruction' -count=1 -v -mimeiter.corpus=/home/foxcpp/TestData/tdwg-lit.split`
Expected: PASS. Capture the full output.

- [ ] **Step 2: Verify single-file mode**

Run: `go test ./ -run 'TestReadParity' -count=1 -v -mimeiter.corpus=/home/foxcpp/TestData/tdwg-lit.split/email_1.eml`
Expected: PASS reporting exactly one file — proving the debugging mode works.

- [ ] **Step 3: Write `docs/parity-corpus-report.md`**

Record: exact commands, file counts, and per-test outcome with real numbers. Document the divergence classes from the findings table and the `--b--junk` defect, both explicitly marked as not fixed and not occurring in this corpus. State that no allowance table exists by design.

- [ ] **Step 4: Commit**

```bash
git add docs/parity-corpus-report.md
git commit --no-gpg-sign -m "docs: record parity results for the tdwg-lit corpus" -m "Assisted-By: OpenCode (Deepseek V4 Flash (Latest))"
```

---

### Task 10: Run `Inbox.split` and record results

**Files:**
- Modify: `docs/parity-corpus-report.md`

**Interfaces:**
- Consumes: the three parity tests.

- [ ] **Step 1: Run the small-file pass**

Run: `go test ./ -run 'TestReadParity|TestWriteParity|TestReconstruction' -count=1 -timeout 5m -v -mimeiter.corpus=/home/foxcpp/TestData/Inbox.split`
Expected: PASS. Both parity tests together take about 4 seconds on this corpus (7667 files, 639 MB) — the timeout is defensive only.

- [ ] **Step 2: Run with the oversized-file flag**

Run: `go test ./ -run 'TestReconstruction' -count=1 -timeout 5m -v -mimeiter.corpus=/home/foxcpp/TestData/Inbox.split -mimeiter.corpus.all`
Record whether the files up to 29 MiB reconstruct exactly.

- [ ] **Step 3: Re-run any failing file alone**

For each file named in failures, run it in single-file mode and capture which side failed and how.

- [ ] **Step 4: Extend the report**

Add the `Inbox.split` section: files checked, skipped, agreeing, both-rejected, one-sided, differing, with every difference attributed. Do not fix anything.

- [ ] **Step 5: Commit**

```bash
git add docs/parity-corpus-report.md
git commit --no-gpg-sign -m "docs: record parity results for the Inbox corpus" -m "Assisted-By: OpenCode (Deepseek V4 Flash (Latest))"
```

---

### Task 11: Gate and documentation

**Files:**
- Modify: `README.md`
- Modify: `/home/foxcpp/Projects/maddy-workspace/openspec/openspec/changes/go-mimeiter/apply.md` (OpenSpec store, outside this worktree)

**Interfaces:**
- Consumes: everything above.
- Produces: no code.

- [ ] **Step 1: Run the full gate**

Run: `go clean -testcache && gofmt -l . && go vet ./... && golangci-lint run ./... && go test ./ -race -count=1`
Expected: no `gofmt` output, `go vet` exit 0, `golangci-lint` 0 issues, tests ok with the parity tests skipped.

- [ ] **Step 2: Confirm the tests skip without a flag**

Run: `go test ./ -run 'TestReadParity|TestWriteParity|TestReconstruction' -count=1 -v`
Expected: three `--- SKIP` lines naming `-mimeiter.corpus`.

- [ ] **Step 3: Add a README subsection**

Document the three parity tests, the flags, the size cap and `-corpus.all`, single-file mode, and a link to `docs/parity-corpus-report.md`. State plainly what each test proves and that container framing is compared through `rebuildIter`, not through the writer.

- [ ] **Step 4: Record in the OpenSpec store**

Add a `### Corpus parity` subsection under Verification Evidence with the commands, outcomes, and the documented divergence classes.

Edit `/home/foxcpp/Projects/maddy-workspace/openspec/openspec/changes/go-mimeiter/apply.md`, which is the OpenSpec store root outside this worktree. The edit does not appear in this worktree's diff, so it is not part of the commit below; do not look for it there.

- [ ] **Step 5: Commit**

```bash
git add README.md
git commit --no-gpg-sign -m "docs: document the corpus parity tests and their results" -m "Assisted-By: OpenCode (Deepseek V4 Flash (Latest))"
```

---

## Self-Review

**Spec coverage.** The specs describe the iterator's contract; these tests are the first place that contract is exercised against real mail at corpus scale. `byte-accurate-accounting` is covered twice: read parity (leaf bytes and hashes agree with the baseline) and reconstruction (the reported spans reproduce the file exactly). `mime-tree-iteration` is covered by the tree shape in the node records and by `rebuildIter` reproducing prologue, delimiters and epilogue that the baseline discards. `parse-resource-limits` is covered by error records being compared rather than ignored.

**Step scan.** Each step names one action with a checkable result. Task 5 Step 3 and Task 7 Step 3 carry several reporting rules; they are enumerated so each is separately checkable.

**Type consistency.** `nodeRecord`, `oneLine`, `walkBaseline`, `walkIter`, `compareRead`, `parityResult`, `iterToWriter`, `baselineToWriter`, `firstByteDiff`, `byteDiff`, `rebuildIter` and `corpusFiles` are each defined in exactly one task and referenced with the same name and signature afterwards. There is no `allowance`, no `classify`, no `walkBack` or `walkForward`.

**Task order.** The numbering is not the execution order. `parity_test.go` is one file appended by every task, so tasks run strictly in sequence, and a helper must exist before its consumers compile: Task 1, 2, 3, 4, 5, 6, **6b** (shared diff reporter), 7 (consumes it), 8 (consumes it), 9, 10, 11.

**Review Focus.** All seven classes are covered: both-sides-fail (Task 5 and Task 7 `both rejected` counts), one-sided failure (Task 5 Step 3, Task 7 Step 3, Task 10 Step 3), oversized file (Task 1 skip test, Task 10 Step 2), missing path (Task 1 fourth test), single-file mode (Task 9 Step 2), reconstruction context (Task 8 Step 1), zero-part structural difference (Task 5 Step 3).

**Proportion.** Twelve tasks for a test-only change is proportionate: the deliverable is a diagnostic tool with a flag surface and three independent assertions, run over 639 MB of mail.

**Judgement calls.** The writer comparison deliberately discards prologue and epilogue on both sides. Reproducing them through `MultipartWriter` is impossible — its `CreatePart` emits a bare `--boundary\r\n` for the first part with no leading CRLF, and `Close` drops the epilogue — so including them would measure the writer rather than the parser. `rebuildIter` covers framing separately and without the baseline. Body comparison is deliberately **not** tolerant: no allowance table, no per-file exceptions, so any divergence is a failure and must be reported rather than absorbed.
