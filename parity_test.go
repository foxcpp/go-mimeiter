package mimeiter

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"flag"
	"fmt"
	"io"
	"mime"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/emersion/go-message/textproto"
	"github.com/stretchr/testify/require"
)

var (
	// corpusFlag names a file or directory holding the messages the parity
	// tests compare. Those tests skip when it is empty.
	corpusFlag = flag.String("mimeiter.corpus", "", "path to a message file or a directory of *.eml files for the parity tests")

	// corpusMaxBytes caps the size of a file found by a directory scan. An
	// explicitly named file is exempt.
	corpusMaxBytes = flag.Int64("mimeiter.corpus.maxbytes", 4<<20, "skip corpus files larger than this many bytes; -mimeiter.corpus.all disables the cap")

	// corpusAll disables corpusMaxBytes for directory scans.
	corpusAll = flag.Bool("mimeiter.corpus.all", false, "include corpus files larger than -mimeiter.corpus.maxbytes")
)

// corpusFiles returns the message files named by path and the number skipped
// for size. A path naming a file yields that one file, whatever its size. A
// directory yields its non-directory *.eml entries sorted by name, excluding
// those above the size cap unless -mimeiter.corpus.all is set.
//
// An unreadable path is fatal to the calling test, naming the path.
func corpusFiles(t *testing.T, path string) (files []string, skipped int) {
	t.Helper()

	files, skipped, err := discoverCorpus(path)
	if err != nil {
		t.Fatalf("mimeiter: corpus %s: %v", path, err)
	}
	return files, skipped
}

// corpusFilesFatal is corpusFiles for a parity test: it additionally fails when
// the scan yields nothing to compare, so a run over an empty or fully capped
// directory cannot pass while asserting nothing.
func corpusFilesFatal(t *testing.T, path string) (files []string, skipped int) {
	t.Helper()

	files, skipped = corpusFiles(t, path)
	if len(files) == 0 {
		t.Fatalf("mimeiter: corpus %s: no files to compare (%d skipped as oversized); point -mimeiter.corpus at a smaller set or pass -mimeiter.corpus.all", path, skipped)
	}
	return files, skipped
}

// discoverCorpus is corpusFiles without the testing dependency, so the failure
// path can be exercised as a returned error.
func discoverCorpus(path string) (files []string, skipped int, err error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, 0, err
	}
	if !info.IsDir() {
		return []string{path}, 0, nil
	}

	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, 0, err
	}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".eml") {
			continue
		}
		entryInfo, err := entry.Info()
		if err != nil {
			return nil, 0, err
		}
		if !*corpusAll && entryInfo.Size() > *corpusMaxBytes {
			skipped++
			continue
		}
		files = append(files, filepath.Join(path, entry.Name()))
	}

	sort.Strings(files)
	return files, skipped, nil
}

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
	oldMax, oldAll := *corpusMaxBytes, *corpusAll
	t.Cleanup(func() { *corpusMaxBytes, *corpusAll = oldMax, oldAll })
	*corpusMaxBytes = 32

	dir := t.TempDir()
	big := filepath.Join(dir, "big.eml")
	require.NoError(t, os.WriteFile(big, bytes.Repeat([]byte("x"), 64), 0o600))

	t.Run("cap-enabled-skips", func(t *testing.T) {
		*corpusAll = false
		files, skipped := corpusFiles(t, dir)
		require.Empty(t, files)
		require.Equal(t, 1, skipped)
	})

	t.Run("all-includes", func(t *testing.T) {
		*corpusAll = true
		files, skipped := corpusFiles(t, dir)
		require.Equal(t, []string{big}, files)
		require.Zero(t, skipped)
	})
}

// corpusFatalEnv guards the helper that calls corpusFiles on a missing path.
// corpusFiles reports its failure with t.Fatalf, which runtime.Goexit turns into
// a failed test rather than a recoverable panic, so the only way to observe it
// from a test is in a separate process.
const corpusFatalEnv = "MIMEITER_CORPUS_FATAL_HELPER"

// TestHelperProcessCorpusFatal is not a real test: it is the child of
// TestCorpusFilesFatalNamesPath and runs only when corpusFatalEnv is set.
func TestHelperProcessCorpusFatal(t *testing.T) {
	path := os.Getenv(corpusFatalEnv)
	if path == "" {
		t.Skip("helper process only")
	}
	corpusFiles(t, path)
}

func TestCorpusFilesFatalNamesPath(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")

	cmd := exec.Command(os.Args[0], "-test.run=TestHelperProcessCorpusFatal")
	cmd.Env = append(os.Environ(), corpusFatalEnv+"="+missing)
	out, err := cmd.CombinedOutput()

	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr, "the helper must fail, output:\n%s", out)
	require.NotZero(t, exitErr.ExitCode())
	require.Contains(t, string(out), missing, "the failure must name the missing path")
	require.Contains(t, string(out), "mimeiter: corpus", "the failure must come from corpusFiles")
}

func TestCorpusDiscoverMissingPathNamesIt(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")

	_, _, err := discoverCorpus(missing)
	require.Error(t, err)
	require.Contains(t, err.Error(), missing, "the failure must name the path")
}

// corpusEmptyEnv names the directory the empty-corpus helper points at.
const corpusEmptyEnv = "MIMEITER_CORPUS_EMPTY_HELPER"

// TestHelperProcessCorpusEmpty is not a real test: it is the child of
// TestCorpusFilesFatalRefusesEmptyCorpus and runs only when corpusEmptyEnv is
// set. It uses the same helper as the parity tests, so a corpus that yields no
// file fails the run rather than passing with nothing compared.
func TestHelperProcessCorpusEmpty(t *testing.T) {
	dir := os.Getenv(corpusEmptyEnv)
	if dir == "" {
		t.Skip("helper process only")
	}
	corpusFilesFatal(t, dir)
}

func TestCorpusFilesFatalRefusesEmptyCorpus(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o600))

	cmd := exec.Command(os.Args[0], "-test.run=TestHelperProcessCorpusEmpty")
	cmd.Env = append(os.Environ(), corpusEmptyEnv+"="+dir)
	out, err := cmd.CombinedOutput()

	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr, "an empty corpus must fail the run, output:\n%s", out)
	require.NotZero(t, exitErr.ExitCode())
	require.Contains(t, string(out), "no files to compare", "the failure must say nothing was compared")
}

// TestCorpusOutcomeGuardRefusesJunkCorpus pins that a corpus of files neither
// parser accepts fails read and write parity at the end of their runs rather
// than passing with every file scored the same uninformative way. The guards
// have to be observed from another process: t.Fatalf ends a test through
// runtime.Goexit, which a caller cannot catch and turn into an assertion.
func TestCorpusOutcomeGuardRefusesJunkCorpus(t *testing.T) {
	dir := t.TempDir()
	for i, junk := range []string{
		"not a header line\r\n",
		"garbage without a colon\r\n",
		"\x00\x01 binary junk\r\n",
	} {
		name := filepath.Join(dir, fmt.Sprintf("junk%d.eml", i))
		require.NoError(t, os.WriteFile(name, []byte(junk), 0o600))
	}

	cmd := exec.Command(os.Args[0], "-test.run=TestReadParity$|TestWriteParity$",
		"-mimeiter.corpus="+dir, "-test.count=1")
	out, err := cmd.CombinedOutput()

	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr, "a corpus nothing parses must fail the run, output:\n%s", out)
	require.NotZero(t, exitErr.ExitCode())
	require.Contains(t, string(out), "no file parsed cleanly with either parser",
		"read parity must refuse a corpus where every file was both-rejected")
	require.Contains(t, string(out), "no file was re-emitted byte-identically by either parser",
		"write parity must refuse a corpus where every file was both-rejected")
}

// nodeRecord is one node of a parsed MIME tree, reduced to the fields the two
// parsers can be compared on. Path is the dot-separated child index from the
// root, so two records with equal rendering describe the same node with the
// same content type and identical body bytes.
type nodeRecord struct {
	Path        string
	Depth       int
	ContentType string
	BodyLen     int64
	BodySHA     [32]byte
	Err         string
}

// oneLine renders n so that two records compare equal exactly when their
// paths, depths, content types, body lengths and body digests agree. A node
// that failed carries no content type, length or digest, so its rendering is
// the path, depth and error alone.
func oneLine(n nodeRecord) string {
	if n.Err != "" {
		return fmt.Sprintf("%s d%d !%s", n.Path, n.Depth, n.Err)
	}
	return fmt.Sprintf("%s d%d %s len=%d sha=%x", n.Path, n.Depth, n.ContentType, n.BodyLen, n.BodySHA)
}

func TestNodeRecordLineDistinguishesBody(t *testing.T) {
	a := nodeRecord{Path: "0.1", Depth: 2, ContentType: "text/plain", BodyLen: 4}
	b := a
	b.BodySHA[0] = 1

	require.Equal(t, "0.1 d2 text/plain len=4 sha=0000000000000000000000000000000000000000000000000000000000000000", oneLine(a))
	require.NotEqual(t, oneLine(a), oneLine(b))
}

func TestNodeRecordLineShowsError(t *testing.T) {
	require.Equal(t, "0 d1 !boom", oneLine(nodeRecord{Path: "0", Depth: 1, Err: "boom"}))
}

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

// TestWalkersAgreeOnTruncated pins the record shape both walkers produce when
// the input ends inside a multipart frame: one record per node in the same
// order, at the same path and depth, with the error text the only permitted
// difference. go-message reports the failing NextPart call, Iter the truncated
// section.
func TestWalkersAgreeOnTruncated(t *testing.T) {
	cases := []struct {
		name string
		msg  string
	}{
		{
			name: "inner-multipart-closes-outer-truncated",
			msg:  "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: multipart/alternative; boundary=c\r\n\r\n--c\r\nContent-Type: text/plain\r\n\r\ninner\r\n--c--\r\n",
		},
		{
			name: "outer-truncated-without-inner-multipart",
			msg:  "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\none\r\n",
		},
		{
			name: "embedded-body-truncated",
			msg:  "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: message/rfc822\r\n\r\nContent-Type: text/plain\r\n\r\nbody\r\n",
		},
		{
			name: "prologue-truncated",
			msg:  "Content-Type: multipart/mixed; boundary=b\r\n\r\nprologue",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			base := walkBaseline([]byte(c.msg))
			got, err := walkIter([]byte(c.msg))
			require.NoError(t, err)
			require.Len(t, got, len(base), "both walkers must record the same nodes")

			for i := range base {
				require.Equalf(t, base[i].Path, got[i].Path, "record %d path", i)
				require.Equalf(t, base[i].Depth, got[i].Depth, "record %d depth", i)
				if base[i].Err == "" && got[i].Err == "" {
					require.Equalf(t, oneLine(base[i]), oneLine(got[i]), "record %d content", i)
					continue
				}
				require.NotEmptyf(t, base[i].Err, "record %d: baseline must fail", i)
				require.NotEmptyf(t, got[i].Err, "record %d: iter must fail", i)
			}
		})
	}
}

// walkIter parses data with Iter and returns records in the same shape as
// walkBaseline. A root-level failure is returned as an error, since there is no
// record to attach it to; every deeper failure becomes an Err on its node. A
// library panic at the root is returned as an error, matching walkBaseline.
func walkIter(data []byte, opts ...Option) ([]nodeRecord, error) {
	iter, err := New(bytes.NewReader(data), opts...)
	if err != nil {
		return nil, err
	}

	var (
		out []nodeRecord
		hdr textproto.Header
	)
	func() {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("panic: %v", p)
			}
		}()
		hdr, err = iter.ReadHeader()
	}()
	if err != nil {
		return nil, err
	}
	iterBody(iter, hdr, "0", 1, &out)
	return out, nil
}

// iterBody records the entity whose header is hdr at the iterator's current
// position, reading its body from iter. A panic is recorded as an Err on this
// node, discarding any records this node already produced so a failure stops
// its own subtree only.
func iterBody(iter *Iter, hdr textproto.Header, path string, depth int, out *[]nodeRecord) {
	saved := len(*out)
	defer func() {
		if p := recover(); p != nil {
			*out = (*out)[:saved]
			*out = append(*out, nodeRecord{Path: path, Depth: depth, Err: fmt.Sprintf("panic: %v", p)})
		}
	}()

	mt, params, kind := classifyType(hdr.Get("Content-Type"))

	switch kind {
	case kindMultipart:
		*out = append(*out, nodeRecord{Path: path, Depth: depth, ContentType: mt})
		iterMultipart(iter, params["boundary"], path, depth, out)

	case kindEmbedded:
		*out = append(*out, nodeRecord{Path: path, Depth: depth, ContentType: mt})
		inner, err := iter.ReadHeader()
		if err != nil {
			*out = append(*out, nodeRecord{Path: childPath(path, 0), Depth: depth + 1, Err: err.Error()})
			return
		}
		iterBody(iter, inner, childPath(path, 0), depth+1, out)

	default:
		h := sha256.New()
		n, err := io.Copy(h, iter)
		rec := nodeRecord{Path: path, Depth: depth, ContentType: mt, BodyLen: n}
		copy(rec.BodySHA[:], h.Sum(nil))
		if err != nil {
			rec.Err = err.Error()
		}
		*out = append(*out, rec)
	}
}

// iterMultipart drains the multipart frame introduced by boundary, recording
// one child per part. The prologue contributes no record; it is framing. The
// boundary comes from the Content-Type parameter, never from Iter.Boundary,
// which reports the enclosing frame once a part is entered.
//
// A failed epilogue drain is recorded as the child following the last part, the
// position the next NextPart would have reported, so the walk keeps the shape
// go-message produces for the same input.
func iterMultipart(iter *Iter, boundary, path string, depth int, out *[]nodeRecord) {
	if err := iter.EnterMultipart(boundary); err != nil {
		*out = append(*out, nodeRecord{Path: childPath(path, 0), Depth: depth + 1, Err: err.Error()})
		return
	}

	// The frame is popped on every exit path, including a failure inside a part:
	// leaving it on the stack would make the enclosing loop's NextPart report an
	// invalid iterator state, which is harness misuse dressed up as parser
	// output. The error is discarded because every section this function reads is
	// drained or abandoned below, and ExitMultipart can only fail by draining
	// what the loop above already reported.
	defer func() { _ = iter.ExitMultipart() }()

	// The prologue ends at the first delimiter and is discarded.
	if _, err := io.Copy(io.Discard, iter); err != nil {
		*out = append(*out, nodeRecord{Path: childPath(path, 0), Depth: depth + 1, Err: err.Error()})
		return
	}

	clean, next := false, 0
	for i := 0; ; i++ {
		next = i
		begin, err := iter.NextPart()
		if err != nil {
			*out = append(*out, nodeRecord{Path: childPath(path, i), Depth: depth + 1, Err: err.Error()})
			break
		}
		if begin.Final {
			clean = true
			break
		}

		partHdr, err := iter.ReadHeader()
		if err != nil {
			*out = append(*out, nodeRecord{Path: childPath(path, i), Depth: depth + 1, Err: err.Error()})
			break
		}
		iterBody(iter, partHdr, childPath(path, i), depth+1, out)
	}

	// The epilogue is framing and contributes no record. It can only be read
	// once the close-delimiter was consumed, and it ends at the enclosing
	// delimiter, so draining it fails when the enclosing frame is truncated.
	if clean {
		if _, err := io.Copy(io.Discard, iter); err != nil {
			*out = append(*out, nodeRecord{Path: childPath(path, next), Depth: depth + 1, Err: err.Error()})
		}
	}
}

// nodeKind classifies an entity by the media type of its header block.
type nodeKind int

const (
	kindLeaf nodeKind = iota
	kindMultipart
	kindEmbedded
)

// classifyType reduces a Content-Type value to the media type the walkers
// dispatch on and its nodeKind. The media type is lowercased and stripped of
// parameters, so two parsers that read the same Content-Type report the same
// string. A missing or unparseable value classifies as a leaf of type "".
func classifyType(headerValue string) (string, map[string]string, nodeKind) {
	mt, params, _ := mime.ParseMediaType(headerValue)
	mt = strings.ToLower(mt)

	switch {
	case strings.HasPrefix(mt, "multipart/"):
		return mt, params, kindMultipart
	case mt == "message/rfc822", mt == "message/global":
		return mt, params, kindEmbedded
	}
	return mt, params, kindLeaf
}

// childPath renders the index-th child of path.
func childPath(path string, index int) string {
	return path + "." + strconv.Itoa(index)
}

// walkBaseline parses data with go-message/textproto and returns one record per
// node in document order. The root is path "0" at depth 1; a child of a node
// at path p is p.<index> at depth one greater.
func walkBaseline(data []byte) []nodeRecord {
	var out []nodeRecord
	baselineNode(bytes.NewReader(data), "0", 1, &out)
	return out
}

// baselineNode records the entity whose header block starts at r. r begins at a
// header block: the root message, or the embedded message inside a
// message/rfc822 or message/global body.
func baselineNode(r io.Reader, path string, depth int, out *[]nodeRecord) {
	br := bufio.NewReader(r)

	var (
		hdr textproto.Header
		err error
	)
	func() {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("panic: %v", p)
			}
		}()
		hdr, err = textproto.ReadHeader(br)
	}()
	if err != nil {
		*out = append(*out, nodeRecord{Path: path, Depth: depth, Err: err.Error()})
		return
	}
	baselineBody(br, hdr, path, depth, out)
}

// baselinePart records one multipart part. Its header was parsed by NextPart,
// so it is written as-is and only the body is read.
func baselinePart(part *textproto.Part, path string, depth int, out *[]nodeRecord) {
	baselineBody(part, part.Header, path, depth, out)
}

// baselineBody records the entity whose header is hdr and whose body is read
// from r. A library panic is recorded as an Err on this node and discards any
// records this node already produced, so a failure stops its own subtree
// without disturbing already-recorded siblings.
func baselineBody(r io.Reader, hdr textproto.Header, path string, depth int, out *[]nodeRecord) {
	saved := len(*out)
	defer func() {
		if p := recover(); p != nil {
			*out = (*out)[:saved]
			*out = append(*out, nodeRecord{Path: path, Depth: depth, Err: fmt.Sprintf("panic: %v", p)})
		}
	}()

	mt, params, kind := classifyType(hdr.Get("Content-Type"))

	switch kind {
	case kindMultipart:
		*out = append(*out, nodeRecord{Path: path, Depth: depth, ContentType: mt})
		mr := textproto.NewMultipartReader(r, params["boundary"])
		for i := 0; ; i++ {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				*out = append(*out, nodeRecord{Path: childPath(path, i), Depth: depth + 1, Err: err.Error()})
				break
			}
			baselinePart(part, childPath(path, i), depth+1, out)
		}

	case kindEmbedded:
		*out = append(*out, nodeRecord{Path: path, Depth: depth, ContentType: mt})
		baselineNode(r, childPath(path, 0), depth+1, out)

	default:
		h := sha256.New()
		n, err := io.Copy(h, r)
		rec := nodeRecord{Path: path, Depth: depth, ContentType: mt, BodyLen: n}
		copy(rec.BodySHA[:], h.Sum(nil))
		if err != nil {
			rec.Err = err.Error()
		}
		*out = append(*out, rec)
	}
}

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

// parityResult is the outcome of comparing both parsers over one message.
// Base and Iter hold the number of records each walk produced; a side that
// rejected the message outright contributes zero records. Differences holds one
// rendering per mismatched position, in walk order. Err is set only when exactly
// one side rejected the message at its root; both sides rejecting is agreement
// and leaves every field at its zero value apart from Name.
type parityResult struct {
	Name        string
	Base, Iter  int
	Differences []string
	Err         string
}

// compareRead walks data with both parsers and pairs the resulting records
// positionally. A differing record count is reported before the positional
// walk, so a structural mismatch is never reduced to a silent tail of unmatched
// records.
func compareRead(name string, data []byte) parityResult {
	res := parityResult{Name: name}

	base := walkBaseline(data)
	baseErr := baselineRootFailure(base)
	if baseErr != "" {
		base = nil
	}

	iter, iterErr := walkIter(data)

	switch {
	case baseErr != "" && iterErr != nil:
		return res

	case baseErr != "":
		res.Err = "baseline: " + baseErr
		res.Iter = len(iter)
		return res

	case iterErr != nil:
		res.Err = "iter: " + iterErr.Error()
		res.Base = len(base)
		return res
	}

	res.Base, res.Iter = len(base), len(iter)
	if res.Base != res.Iter {
		res.Differences = append(res.Differences, fmt.Sprintf("record count: base=%d iter=%d", res.Base, res.Iter))
	}

	for i := 0; i < res.Base && i < res.Iter; i++ {
		if b, it := oneLine(base[i]), oneLine(iter[i]); b != it {
			res.Differences = append(res.Differences, fmt.Sprintf("node %d: base=%s | iter=%s", i, b, it))
		}
	}
	return res
}

// baselineRootFailure reports the error of a baseline walk whose root did not
// parse. Such a walk yields a single record: the root at depth one carrying the
// error. A parsed tree always holds at least the root record, so an error-free
// single record is a root leaf, not a failure.
func baselineRootFailure(recs []nodeRecord) string {
	if len(recs) == 1 && recs[0].Path == "0" && recs[0].Depth == 1 && recs[0].Err != "" {
		return recs[0].Err
	}
	return ""
}

// parityDiffDumpLimit bounds how many differences one file contributes to the
// log; the count of hidden differences is still reported.
const parityDiffDumpLimit = 20

func TestReadParity(t *testing.T) {
	if *corpusFlag == "" {
		t.Skip("set -mimeiter.corpus to a message file or a directory of *.eml files to compare the parsers")
	}

	files, sizeSkipped := corpusFilesFatal(t, *corpusFlag)

	var (
		agree, bothRejected, oneSided int
		differing                     []parityResult
	)

	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("mimeiter: corpus %s: %v", file, err)
		}

		res := compareRead(file, data)
		switch {
		case res.Err != "":
			oneSided++
			t.Errorf("%s: %s", res.Name, res.Err)
		case len(res.Differences) > 0:
			differing = append(differing, res)
			t.Errorf("%s: %d differences (base=%d iter=%d), first: %s",
				res.Name, len(res.Differences), res.Base, res.Iter, res.Differences[0])
		case res.Base == 0 && res.Iter == 0:
			bothRejected++
		default:
			agree++
		}
	}

	for _, res := range differing {
		shown, hidden := res.Differences, 0
		if len(shown) > parityDiffDumpLimit {
			shown, hidden = shown[:parityDiffDumpLimit], len(shown)-parityDiffDumpLimit
		}
		for _, d := range shown {
			t.Logf("%s: %s", res.Name, d)
		}
		if hidden > 0 {
			t.Logf("%s: truncated, %d more differences not shown", res.Name, hidden)
		}
	}

	total := 0
	for _, res := range differing {
		total += len(res.Differences)
	}
	t.Logf("read parity: checked=%d size-skipped=%d agreeing=%d both-rejected=%d one-sided-errors=%d differing=%d differences=%d",
		len(files), sizeSkipped, agree, bothRejected, oneSided, len(differing), total)
	for _, res := range differing {
		t.Logf("read parity: %s: %d differences", res.Name, len(res.Differences))
	}

	if agree == 0 && len(differing) == 0 && oneSided == 0 {
		t.Fatalf("mimeiter: corpus %s: no file parsed cleanly with either parser (%d both-rejected); point -mimeiter.corpus at real messages", *corpusFlag, bothRejected)
	}
}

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

// iterToWriter re-serialises data through Iter and the go-message multipart
// writer and returns the result. Prologue and epilogue are discarded on both
// this and the baseline path, so a comparison of the two outputs measures parse
// fidelity rather than framing reproduction. A library panic is returned as an
// error.
func iterToWriter(data []byte, opts ...Option) (out []byte, err error) {
	defer func() {
		if p := recover(); p != nil {
			out, err = nil, fmt.Errorf("panic: %v", p)
		}
	}()

	iter, err := New(bytes.NewReader(data), opts...)
	if err != nil {
		return nil, err
	}

	hdr, err := iter.ReadHeader()
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	if err := textproto.WriteHeader(&buf, hdr); err != nil {
		return nil, err
	}
	if err := iterWriteBody(&buf, iter, hdr); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// iterWriteBody writes the body of the entity whose header is hdr, reading it
// from iter at the iterator's current position.
func iterWriteBody(w io.Writer, iter *Iter, hdr textproto.Header) error {
	_, params, kind := classifyType(hdr.Get("Content-Type"))

	switch kind {
	case kindMultipart:
		return iterWriteMultipart(w, iter, params["boundary"])

	case kindEmbedded:
		inner, err := iter.ReadHeader()
		if err != nil {
			return err
		}
		if err := textproto.WriteHeader(w, inner); err != nil {
			return err
		}
		return iterWriteBody(w, iter, inner)
	}

	_, err := io.Copy(w, iter)
	return err
}

// iterWriteMultipart writes the multipart frame introduced by boundary, one
// part per NextPart until the close-delimiter. The boundary comes from the
// Content-Type parameter, never from Iter.Boundary. Prologue and epilogue are
// framing and are discarded.
func iterWriteMultipart(w io.Writer, iter *Iter, boundary string) error {
	if err := iter.EnterMultipart(boundary); err != nil {
		return err
	}

	// The frame is popped on every exit path so a failed part cannot leak state
	// into the enclosing emission. The error is discarded because the sections
	// this function reads are drained below, leaving ExitMultipart nothing to
	// fail on that the caller has not already been told about.
	defer func() { _ = iter.ExitMultipart() }()

	if _, err := io.Copy(io.Discard, iter); err != nil {
		return err
	}

	mw := textproto.NewMultipartWriter(w)
	if err := mw.SetBoundary(boundary); err != nil {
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

		partHdr, err := iter.ReadHeader()
		if err != nil {
			return err
		}
		partW, err := mw.CreatePart(partHdr)
		if err != nil {
			return err
		}
		if err := iterWriteBody(partW, iter, partHdr); err != nil {
			return err
		}
	}

	if err := mw.Close(); err != nil {
		return err
	}

	if _, err := io.Copy(io.Discard, iter); err != nil {
		return err
	}
	return nil
}

// baselineToWriter re-serialises data through go-message/textproto and its own
// multipart writer, mirroring iterToWriter. Prologue and epilogue are discarded,
// so its output compares against iterToWriter on parse fidelity alone. A library
// panic is returned as an error.
func baselineToWriter(data []byte) (out []byte, err error) {
	defer func() {
		if p := recover(); p != nil {
			out, err = nil, fmt.Errorf("panic: %v", p)
		}
	}()

	br := bufio.NewReader(bytes.NewReader(data))
	hdr, err := textproto.ReadHeader(br)
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	if err := textproto.WriteHeader(&buf, hdr); err != nil {
		return nil, err
	}
	if err := baselineWriteBody(&buf, hdr, br); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// baselineWriteBody writes the body of the entity whose header is hdr, reading
// it from r. A multipart part's header is already parsed, so r is the part body
// itself and no second header read happens.
func baselineWriteBody(w io.Writer, hdr textproto.Header, r io.Reader) error {
	_, params, kind := classifyType(hdr.Get("Content-Type"))

	switch kind {
	case kindMultipart:
		return baselineWriteMultipart(w, params["boundary"], r)

	case kindEmbedded:
		br := bufio.NewReader(r)
		inner, err := textproto.ReadHeader(br)
		if err != nil {
			return err
		}
		if err := textproto.WriteHeader(w, inner); err != nil {
			return err
		}
		return baselineWriteBody(w, inner, br)
	}

	_, err := io.Copy(w, r)
	return err
}

// baselineWriteMultipart writes the multipart frame introduced by boundary, one
// part per NextPart until io.EOF. The prologue and epilogue are framing and are
// discarded, matching iterWriteMultipart.
func baselineWriteMultipart(w io.Writer, boundary string, r io.Reader) error {
	mr := textproto.NewMultipartReader(r, boundary)
	mw := textproto.NewMultipartWriter(w)
	if err := mw.SetBoundary(boundary); err != nil {
		return err
	}

	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}

		partW, err := mw.CreatePart(part.Header)
		if err != nil {
			return err
		}
		if err := baselineWriteBody(partW, part.Header, part); err != nil {
			return err
		}
	}
	return mw.Close()
}

// byteDiff locates the first position at which two byte sequences disagree.
// Offset is that index, measured from the start of both inputs. Want and Got
// carry up to 16 bytes beginning at Offset from the wanted and the observed
// input respectively; either is empty when that input ends at Offset. The
// strings hold the raw bytes, so invalid UTF-8 is preserved as given.
type byteDiff struct {
	Offset    int
	Want, Got string
}

// firstByteDiff returns the first differing offset between want and got with
// context from each side, and false when the inputs are equal byte for byte. A
// shorter input that is a prefix of the longer differs at the shorter length, so
// its context is empty there.
func firstByteDiff(want, got []byte) (byteDiff, bool) {
	n := min(len(want), len(got))
	offset := -1
	for i := 0; i < n; i++ {
		if want[i] != got[i] {
			offset = i
			break
		}
	}
	if offset < 0 {
		if len(want) == len(got) {
			return byteDiff{}, false
		}
		offset = n
	}

	context := func(b []byte) string {
		if offset >= len(b) {
			return ""
		}
		return string(b[offset:min(offset+16, len(b))])
	}
	return byteDiff{Offset: offset, Want: context(want), Got: context(got)}, true
}

func TestFirstByteDiffReportsOffsetAndContext(t *testing.T) {
	d, ok := firstByteDiff([]byte("abcdef"), []byte("abcXef"))
	require.True(t, ok)
	require.Equal(t, 3, d.Offset)
	require.Equal(t, "def", d.Want)
	require.Equal(t, "Xef", d.Got)

	_, ok = firstByteDiff([]byte("same"), []byte("same"))
	require.False(t, ok)

	_, ok = firstByteDiff(nil, nil)
	require.False(t, ok)
}

func TestFirstByteDiffHandlesPrefix(t *testing.T) {
	d, ok := firstByteDiff([]byte("abcdef"), []byte("abc"))
	require.True(t, ok)
	require.Equal(t, 3, d.Offset)
	require.Equal(t, "def", d.Want)
	require.Empty(t, d.Got)

	d, ok = firstByteDiff([]byte("abc"), []byte("abcdef"))
	require.True(t, ok)
	require.Equal(t, 3, d.Offset)
	require.Empty(t, d.Want)
	require.Equal(t, "def", d.Got)
}

func TestFirstByteDiffCapsContextAtSixteenBytes(t *testing.T) {
	want := bytes.Repeat([]byte("x"), 40)
	got := bytes.Repeat([]byte("x"), 40)
	got[0] = 'y'

	d, ok := firstByteDiff(want, got)
	require.True(t, ok)
	require.Equal(t, 0, d.Offset)
	require.Len(t, d.Want, 16)
	require.Len(t, d.Got, 16)
	require.Equal(t, bytes.Repeat([]byte("x"), 16), []byte(d.Want))
	require.Equal(t, append([]byte("y"), bytes.Repeat([]byte("x"), 15)...), []byte(d.Got))
}

func TestFirstByteDiffContextStopsAtInputEnd(t *testing.T) {
	d, ok := firstByteDiff([]byte("0123456789abcdefghij"), []byte("0123456789abcdefghXj"))
	require.True(t, ok)
	require.Equal(t, 18, d.Offset)
	require.Equal(t, "ij", d.Want)
	require.Equal(t, "Xj", d.Got)
}

func TestFirstByteDiffComparesBytesNotText(t *testing.T) {
	want := []byte{0x00, 0xff, 0xfe, 0x80}
	got := []byte{0x00, 0xff, 0xfd, 0x80}

	d, ok := firstByteDiff(want, got)
	require.True(t, ok)
	require.Equal(t, 2, d.Offset)
	require.Equal(t, string([]byte{0xfe, 0x80}), d.Want)
	require.Equal(t, string([]byte{0xfd, 0x80}), d.Got)
}

func TestFirstByteDiffKeepsWhitespace(t *testing.T) {
	d, ok := firstByteDiff([]byte("abc def"), []byte("abc\tdef"))
	require.True(t, ok)
	require.Equal(t, 3, d.Offset)
	require.Equal(t, " def", d.Want)
	require.Equal(t, "\tdef", d.Got)
}

// TestWriteParityEmittersAgreeOnNestedMultipart pins that both emitters descend
// into a multipart nested inside a multipart part: each must reproduce the
// canonical writer framing of the fixture, not just agree with the other.
//
// The literal is the anchor. MultipartWriter.Close writes a CRLF before the
// close-delimiter, so each nesting level contributes one extra CRLF the input
// did not have: the input ends the inner frame with "--i--\r\n--o--" while the
// output has "--i--\r\n\r\n--o--". A raw body copy cannot produce that, so the
// assertion makes descent load-bearing. A go-message upgrade that changes this
// framing should be noticed deliberately and adopted here, not papered over.
func TestWriteParityEmittersAgreeOnNestedMultipart(t *testing.T) {
	msg := []byte("Content-Type: multipart/mixed; boundary=o\r\n\r\n--o\r\nContent-Type: multipart/alternative; boundary=i\r\n\r\n--i\r\nContent-Type: text/plain\r\n\r\ninner\r\n--i--\r\n--o--\r\n")

	const want = "Content-Type: multipart/mixed; boundary=o\r\n\r\n--o\r\nContent-Type: multipart/alternative; boundary=i\r\n\r\n--i\r\nContent-Type: text/plain\r\n\r\ninner\r\n--i--\r\n\r\n--o--\r\n"

	a, err := iterToWriter(msg)
	require.NoError(t, err)
	b, err := baselineToWriter(msg)
	require.NoError(t, err)

	require.Equal(t, want, string(a), "iter emitter must reproduce the canonical writer framing")
	require.Equal(t, want, string(b), "baseline emitter must reproduce the canonical writer framing")
}

func TestWriteParity(t *testing.T) {
	if *corpusFlag == "" {
		t.Skip("set -mimeiter.corpus to a message file or a directory of *.eml files to compare the parsers")
	}

	files, sizeSkipped := corpusFilesFatal(t, *corpusFlag)

	var (
		agree, bothRejected, oneSided int
		differing                     []string
	)

	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("mimeiter: corpus %s: %v", file, err)
		}

		iterOut, iterErr := iterToWriter(data)
		baseOut, baseErr := baselineToWriter(data)

		switch {
		case iterErr != nil && baseErr != nil:
			bothRejected++

		case iterErr != nil:
			oneSided++
			t.Errorf("%s: iter errored, baseline wrote %d bytes: %v", file, len(baseOut), iterErr)

		case baseErr != nil:
			oneSided++
			t.Errorf("%s: baseline errored, iter wrote %d bytes: %v", file, len(iterOut), baseErr)

		default:
			diff, ok := firstByteDiff(iterOut, baseOut)
			if !ok {
				agree++
				continue
			}
			differing = append(differing, fmt.Sprintf("%s: first difference at offset %d (iter %d bytes, baseline %d bytes): iter=%q baseline=%q",
				file, diff.Offset, len(iterOut), len(baseOut), diff.Want, diff.Got))
			t.Errorf("%s: output differs at offset %d (iter %d bytes, baseline %d bytes)",
				file, diff.Offset, len(iterOut), len(baseOut))
		}
	}

	t.Logf("write parity: checked=%d size-skipped=%d agreeing=%d both-rejected=%d one-sided-errors=%d differing=%d",
		len(files), sizeSkipped, agree, bothRejected, oneSided, len(differing))
	for _, d := range differing {
		t.Logf("write parity: %s", d)
	}

	if agree == 0 && len(differing) == 0 && oneSided == 0 {
		t.Fatalf("mimeiter: corpus %s: no file was re-emitted byte-identically by either parser (%d both-rejected); point -mimeiter.corpus at real messages", *corpusFlag, bothRejected)
	}
}

func TestRebuildIterReproducesEpilogue(t *testing.T) {
	msg := []byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\n\r\nx\r\n--b--\r\n\r\n")

	got, off, err := rebuildIterOffset(msg)
	require.NoError(t, err)
	require.Equal(t, string(msg), string(got))
	require.Equal(t, int64(len(msg)), off, "reconstruction must consume every input byte")
}

func TestRebuildIterReproducesPaddedDelimiter(t *testing.T) {
	msg := []byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n--b  \r\n\r\nx\r\n--b-- \r\n")

	got, off, err := rebuildIterOffset(msg)
	require.NoError(t, err)
	require.Equal(t, string(msg), string(got))
	require.Equal(t, int64(len(msg)), off, "reconstruction must consume every input byte")
}

// rebuildIter reconstructs data from the spans Iter reports, in message order:
// the root header, then, per multipart frame, its prologue, each part delimiter,
// the part header and body, and the epilogue. Every span is appended as it is
// consumed, so an input whose every section is drained is reproduced byte for
// byte.
//
// A section that NextPart discards unread is never reported and is absent from
// the result. A library panic is returned as an error.
func rebuildIter(data []byte, opts ...Option) ([]byte, error) {
	out, _, err := rebuildIterOffset(data, opts...)
	return out, err
}

// rebuildIterOffset is rebuildIter plus the iterator's final input offset, which
// is the number of bytes the reconstruction consumed. A walk that abandons a
// section reports an offset short of len(data); a completed walk reports exactly
// len(data). The offset does not by itself prove the output was assembled from
// the reported spans, since an implementation that walks the message and then
// returns its input also consumes every byte.
func rebuildIterOffset(data []byte, opts ...Option) (out []byte, offset int64, err error) {
	return rebuildFromReader(bytes.NewReader(data), opts...)
}

// rebuildFromReader reconstructs the message Iter reads from r, returning the
// bytes it assembled and the iterator's final input offset. The output is built
// from the spans Iter reports, never from r itself, so a reader that transforms
// its input yields the transformed bytes. A library panic is returned as an
// error.
func rebuildFromReader(r io.Reader, opts ...Option) (out []byte, offset int64, err error) {
	defer func() {
		if p := recover(); p != nil {
			out, offset, err = nil, 0, fmt.Errorf("panic: %v", p)
		}
	}()

	iter, err := New(r, opts...)
	if err != nil {
		return nil, 0, err
	}

	hdr, err := iter.ReadHeader()
	if err != nil {
		return nil, 0, err
	}
	out, err = rebuildBody(append(out, iter.RawHeader()...), iter, hdr)
	if err != nil {
		return out, 0, err
	}
	return out, iter.Offset(), nil
}

// rebuildBody appends the body of the entity whose header is hdr, reading it
// from iter at the iterator's current position. A message/rfc822 or
// message/global body is another header block followed by another body.
func rebuildBody(out []byte, iter *Iter, hdr textproto.Header) ([]byte, error) {
	_, params, kind := classifyType(hdr.Get("Content-Type"))

	switch kind {
	case kindMultipart:
		return rebuildMultipart(out, iter, params["boundary"])

	case kindEmbedded:
		inner, err := iter.ReadHeader()
		if err != nil {
			return nil, err
		}
		return rebuildBody(append(out, iter.RawHeader()...), iter, inner)
	}

	body, err := io.ReadAll(iter)
	if err != nil {
		return nil, err
	}
	return append(out, body...), nil
}

// rebuildMultipart appends the multipart frame introduced by boundary and exits
// it. RawDelimiter and RawHeader are scratch slices, so each is appended to out
// before the next call that invalidates it. The boundary comes from the
// Content-Type parameter, never from Iter.Boundary.
func rebuildMultipart(out []byte, iter *Iter, boundary string) ([]byte, error) {
	if err := iter.EnterMultipart(boundary); err != nil {
		return nil, err
	}

	prologue, err := io.ReadAll(iter)
	if err != nil {
		return nil, err
	}
	out = append(out, prologue...)

	for {
		begin, err := iter.NextPart()
		if err != nil {
			return nil, err
		}
		out = append(out, begin.RawDelimiter...)
		if begin.Final {
			break
		}

		partHdr, err := iter.ReadHeader()
		if err != nil {
			return nil, err
		}
		out, err = rebuildBody(append(out, iter.RawHeader()...), iter, partHdr)
		if err != nil {
			return nil, err
		}
	}

	epilogue, err := io.ReadAll(iter)
	if err != nil {
		return nil, err
	}
	out = append(out, epilogue...)

	return out, iter.ExitMultipart()
}

func TestRebuildIterFailsOnTruncatedMultipart(t *testing.T) {
	// No close-delimiter: the frame never closes, so the epilogue drain reports
	// a truncated multipart instead of returning the input unchanged.
	msg := []byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\n\r\nx\r\n")

	got, err := rebuildIter(msg)
	require.Error(t, err)
	require.ErrorIs(t, err, ErrTruncatedMultipart)
	require.Nil(t, got)
}

func TestRebuildIterReproducesEmbeddedMessage(t *testing.T) {
	msg := []byte("Content-Type: multipart/mixed; boundary=o\r\n\r\n--o\r\nContent-Type: message/rfc822\r\n\r\nSubject: inner\r\nContent-Type: multipart/alternative; boundary=i\r\n\r\n--i\r\nContent-Type: text/plain\r\n\r\nnested\r\n--i--\r\n--o--\r\n")

	got, off, err := rebuildIterOffset(msg)
	require.NoError(t, err)
	require.Equal(t, string(msg), string(got))
	require.Equal(t, int64(len(msg)), off, "reconstruction must consume every input byte")
}

// flipReader passes input through unchanged except that every 'Z' becomes 'Q'.
type flipReader struct{ r io.Reader }

func (f flipReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	for i := 0; i < n; i++ {
		if p[i] == 'Z' {
			p[i] = 'Q'
		}
	}
	return n, err
}

// TestRebuildIterUsesReportedSpansNotInput pins that the reconstruction carries
// the bytes Iter actually read rather than a stale copy of the caller's buffer,
// and that it emits every section: the reader rewrites each 'Z' to 'Q', so the
// expected output differs from the input in the prologue, the body and the
// epilogue while all framing is preserved.
//
// Byte equality cannot distinguish a span-built reconstruction from one that
// re-reads and returns the input, because on a well-formed message the two are
// identical by construction. That case is covered by
// TestRebuildIterFailsOnTruncatedMultipart, which requires an error and nil
// output where a re-read would succeed.
func TestRebuildIterUsesReportedSpansNotInput(t *testing.T) {
	msg := []byte("Content-Type: multipart/mixed; boundary=b\r\n\r\nprologue Z\r\n--b\r\nContent-Type: text/plain\r\n\r\nbody Z\r\n--b--\r\nepilogue Z\r\n")

	got, off, err := rebuildFromReader(flipReader{bytes.NewReader(msg)})
	require.NoError(t, err)

	// The reader rewrites every 'Z' to 'Q', so a reconstruction carrying the
	// caller's original bytes would contain 'Z'. Comparing against the exact
	// expected value also fails a reconstruction that drops any framing or
	// section.
	want := bytes.ReplaceAll(msg, []byte("Z"), []byte("Q"))
	require.Equal(t, string(want), string(got))
	require.Equal(t, int64(len(msg)), off, "the walk must reach the end of the input")
}

func TestReconstruction(t *testing.T) {
	if *corpusFlag == "" {
		t.Skip("set -mimeiter.corpus to a message file or a directory of *.eml files to reconstruct from Iter spans")
	}

	files, sizeSkipped := corpusFilesFatal(t, *corpusFlag)

	var (
		exact, rebuildErrors int
		differing            []string
	)

	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("mimeiter: corpus %s: %v", file, err)
		}

		got, off, err := rebuildIterOffset(data)
		if err != nil {
			rebuildErrors++
			t.Errorf("%s: rebuild error: %v", file, err)
			continue
		}

		// A reconstruction that consumed the whole input has walked it; one that
		// stopped short cannot have reproduced it. This is checked before the byte
		// comparison so an echo stub, which consumes nothing, is a mismatch rather
		// than an exact rebuild.
		if off != int64(len(data)) {
			detail := fmt.Sprintf("consumed %d of %d input bytes", off, len(data))
			t.Errorf("%s: reconstruction is incomplete: %s", file, detail)
			differing = append(differing, file+": "+detail)
			continue
		}

		diff, ok := firstByteDiff(data, got)
		if !ok {
			exact++
			continue
		}

		detail := fmt.Sprintf("first difference at offset %d (original %d bytes, rebuilt %d bytes): want=original %q got=rebuilt %q",
			diff.Offset, len(data), len(got), diff.Want, diff.Got)
		t.Errorf("%s: reconstruction differs: %s", file, detail)
		differing = append(differing, file+": "+detail)
	}

	t.Logf("reconstruction: checked=%d size-skipped=%d exact=%d rebuild-errors=%d reconstruction-mismatches=%d",
		len(files), sizeSkipped, exact, rebuildErrors, len(differing))
	for _, d := range differing {
		t.Logf("reconstruction: %s", d)
	}
}
