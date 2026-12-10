package mimeiter

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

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
	*corpusMaxBytes, *corpusAll = 32, false

	dir := t.TempDir()
	big := filepath.Join(dir, "big.eml")
	require.NoError(t, os.WriteFile(big, bytes.Repeat([]byte("x"), 64), 0o600))

	files, skipped := corpusFiles(t, dir)
	require.Empty(t, files)
	require.Equal(t, 1, skipped)
}

func TestCorpusDiscoverMissingPathNamesIt(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")

	_, _, err := discoverCorpus(missing)
	require.Error(t, err)
	require.Contains(t, err.Error(), missing, "the failure must name the path")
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
	return fmt.Sprintf("%s d%d %s len=%d sha=%x", n.Path, n.Depth, n.ContentType, n.BodyLen, n.BodySHA[:2])
}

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
