package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ulikunitz/xz"
)

const (
	testRelease = "raspios_lite_arm64-2026-12-11"
	testArchive = "2026-12-11-raspios-trixie-arm64-lite.img.xz"
	testImage   = "2026-12-11-raspios-trixie-arm64-lite.img"
)

// fakeMirror serves a miniature copy of the Raspberry Pi download site.
type fakeMirror struct {
	payload  []byte // uncompressed "image" contents
	archive  []byte // xz-compressed payload
	sum      string // sha256 of archive, possibly corrupted on purpose
	requests []string
	ranged   int // count of requests carrying a Range header
}

func newFakeMirror(t *testing.T, payload []byte) *fakeMirror {
	t.Helper()

	var buf bytes.Buffer
	w, err := xz.NewWriter(&buf)
	if err != nil {
		t.Fatalf("creating xz writer: %v", err)
	}
	if _, err := w.Write(payload); err != nil {
		t.Fatalf("compressing payload: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("closing xz writer: %v", err)
	}

	archive := buf.Bytes()
	digest := sha256.Sum256(archive)
	return &fakeMirror{payload: payload, archive: archive, sum: hex.EncodeToString(digest[:])}
}

// start brings up an HTTP server and repoints baseURLFormat at it for the
// duration of the test.
func (m *fakeMirror) start(t *testing.T) {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.requests = append(m.requests, r.URL.Path)
		if r.Header.Get("Range") != "" {
			m.ranged++
		}

		switch {
		case strings.HasSuffix(r.URL.Path, "/images/"):
			fmt.Fprintf(w, `<a href="?C=N;O=D">Name</a>
				<a href="raspios_lite_arm64-2021-04-09/">old</a>
				<a href="%s/">latest</a>`, testRelease)

		case strings.HasSuffix(r.URL.Path, testRelease+"/"):
			fmt.Fprintf(w, `<a href="%[1]s.sha256">sum</a>
				<a href="%[1]s.torrent">torrent</a>
				<a href="%[1]s">archive</a>`, testArchive)

		case strings.HasSuffix(r.URL.Path, ".sha256"):
			fmt.Fprintf(w, "%s  %s\n", m.sum, testArchive)

		case strings.HasSuffix(r.URL.Path, testArchive):
			// http.ServeContent gives us correct Range handling for free.
			http.ServeContent(w, r, testArchive, time.Time{}, bytes.NewReader(m.archive))

		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	old := baseURLFormat
	baseURLFormat = srv.URL + "/raspios_lite_%s/images/"
	t.Cleanup(func() { baseURLFormat = old })
}

func TestRunDownloadsAndExtracts(t *testing.T) {
	m := newFakeMirror(t, bytes.Repeat([]byte("raspberry pi os lite\n"), 5000))
	m.start(t)

	dir := t.TempDir()
	if err := run("arm64", dir, 0); err != nil {
		t.Fatalf("run: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(dir, testImage))
	if err != nil {
		t.Fatalf("reading extracted image: %v", err)
	}
	if !bytes.Equal(got, m.payload) {
		t.Errorf("extracted image does not match payload (%d vs %d bytes)", len(got), len(m.payload))
	}

	// The archive should be cleaned up after a successful extraction.
	if _, err := os.Stat(filepath.Join(dir, testArchive)); !os.IsNotExist(err) {
		t.Errorf("expected %s to be removed, stat err = %v", testArchive, err)
	}
	// And no .partial file should survive a successful run.
	if _, err := os.Stat(filepath.Join(dir, testImage+".partial")); !os.IsNotExist(err) {
		t.Errorf("expected no leftover .partial file, stat err = %v", err)
	}
}

// captureStdout runs f with os.Stdout redirected and returns what it wrote.
func captureStdout(t *testing.T, f func()) string {
	t.Helper()

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stdout
	os.Stdout = w

	done := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		io.Copy(&buf, r)
		done <- buf.String()
	}()

	f()

	os.Stdout = orig
	w.Close()
	out := <-done
	r.Close()
	return out
}

// Under cron, a run with nothing to do must say nothing at all.
func TestRunIsSilentWhenNothingToDo(t *testing.T) {
	m := newFakeMirror(t, []byte("payload"))
	m.start(t)

	dir := t.TempDir()
	seedOldImages(t, dir)
	if err := os.WriteFile(filepath.Join(dir, testImage), []byte("already here"), 0o644); err != nil {
		t.Fatal(err)
	}

	var runErr error
	out := captureStdout(t, func() { runErr = run("arm64", dir, 1) })
	if runErr != nil {
		t.Fatalf("run: %v", runErr)
	}
	if out != "" {
		t.Errorf("expected no output on a no-op run, got %q", out)
	}
}

// ...but a run that does something must still report it, so the silence above
// is not simply the program having lost its voice.
func TestRunReportsWorkItDid(t *testing.T) {
	m := newFakeMirror(t, []byte("payload"))
	m.start(t)

	dir := t.TempDir()
	seedOldImages(t, dir)

	var runErr error
	out := captureStdout(t, func() { runErr = run("arm64", dir, 2) })
	if runErr != nil {
		t.Fatalf("run: %v", runErr)
	}
	for _, want := range []string{testImage, "Removed old image"} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q should mention %q", out, want)
		}
	}
}

func TestRunSkipsWhenImagePresent(t *testing.T) {
	m := newFakeMirror(t, []byte("payload"))
	m.start(t)

	dir := t.TempDir()
	// Pre-existing image with contents the mirror would never produce.
	sentinel := []byte("do not overwrite me")
	if err := os.WriteFile(filepath.Join(dir, testImage), sentinel, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := run("arm64", dir, 0); err != nil {
		t.Fatalf("run: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(dir, testImage))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, sentinel) {
		t.Error("existing image was overwritten")
	}
	for _, p := range m.requests {
		if strings.HasSuffix(p, testArchive) {
			t.Errorf("archive was fetched even though the image was present: %s", p)
		}
	}
}

// oldImages are stale images that pruning would delete if it ran.
var oldImages = []string{
	"2024-03-13-raspios-bookworm-arm64-lite.img",
	"2025-05-07-raspios-bookworm-arm64-lite.img",
}

func seedOldImages(t *testing.T, dir string) {
	t.Helper()
	for _, n := range oldImages {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func assertOldImagesIntact(t *testing.T, dir string) {
	t.Helper()
	for _, n := range oldImages {
		if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
			t.Errorf("old image %s should not have been pruned: %v", n, err)
		}
	}
}

func TestRunPrunesAfterSuccessfulDownload(t *testing.T) {
	m := newFakeMirror(t, []byte("fresh payload"))
	m.start(t)

	dir := t.TempDir()
	seedOldImages(t, dir)

	if err := run("arm64", dir, 2); err != nil {
		t.Fatalf("run: %v", err)
	}

	// Keeping 2 of the 3 images now present leaves the new one and the newer
	// of the two stale ones.
	want := []string{"2025-05-07-raspios-bookworm-arm64-lite.img", testImage}
	sort.Strings(want)
	if got := listDir(t, dir); !equalStrings(got, want) {
		t.Errorf("remaining = %v, want %v", got, want)
	}
}

// No new image to download means nothing to prune, even with -keep set.
func TestRunDoesNotPruneWhenImageAlreadyPresent(t *testing.T) {
	m := newFakeMirror(t, []byte("payload"))
	m.start(t)

	dir := t.TempDir()
	seedOldImages(t, dir)
	if err := os.WriteFile(filepath.Join(dir, testImage), []byte("already here"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := run("arm64", dir, 1); err != nil {
		t.Fatalf("run: %v", err)
	}
	assertOldImagesIntact(t, dir)
}

// A failed download must never delete an older image.
func TestRunDoesNotPruneWhenDownloadFails(t *testing.T) {
	m := newFakeMirror(t, []byte("payload"))
	m.sum = strings.Repeat("00", sha256.Size) // force a checksum failure
	m.start(t)

	dir := t.TempDir()
	seedOldImages(t, dir)

	if err := run("arm64", dir, 1); err == nil {
		t.Fatal("expected the run to fail")
	}
	assertOldImagesIntact(t, dir)
}

// A failure reaching the mirror at all must also leave the directory alone.
func TestRunDoesNotPruneWhenMirrorUnreachable(t *testing.T) {
	old := baseURLFormat
	baseURLFormat = "http://127.0.0.1:1/raspios_lite_%s/images/"
	t.Cleanup(func() { baseURLFormat = old })

	dir := t.TempDir()
	seedOldImages(t, dir)

	if err := run("arm64", dir, 1); err == nil {
		t.Fatal("expected the run to fail")
	}
	assertOldImagesIntact(t, dir)
}

func TestKeepFlagRejectsZeroAndBelow(t *testing.T) {
	for _, in := range []string{"0", "-1", "-100", "abc", ""} {
		var k keepFlag
		if err := k.Set(in); err == nil {
			t.Errorf("Set(%q) should have failed, got %d", in, k)
		}
		if k != 0 {
			t.Errorf("Set(%q) left the flag at %d, want it unchanged", in, k)
		}
	}
}

func TestKeepFlagAccepts(t *testing.T) {
	for in, want := range map[string]keepFlag{"1": 1, "3": 3, "100": 100} {
		var k keepFlag
		if err := k.Set(in); err != nil {
			t.Errorf("Set(%q): %v", in, err)
		}
		if k != want {
			t.Errorf("Set(%q) = %d, want %d", in, k, want)
		}
	}
}

func TestRunResumesPartialDownload(t *testing.T) {
	m := newFakeMirror(t, bytes.Repeat([]byte("resume test payload\n"), 5000))
	m.start(t)

	dir := t.TempDir()
	// Seed a truncated archive, as an interrupted run would leave behind.
	half := len(m.archive) / 2
	if half == 0 {
		t.Fatal("archive too small to test resuming")
	}
	if err := os.WriteFile(filepath.Join(dir, testArchive), m.archive[:half], 0o644); err != nil {
		t.Fatal(err)
	}

	if err := run("arm64", dir, 0); err != nil {
		t.Fatalf("run: %v", err)
	}

	if m.ranged == 0 {
		t.Error("expected a ranged request to resume the partial download")
	}

	got, err := os.ReadFile(filepath.Join(dir, testImage))
	if err != nil {
		t.Fatalf("reading extracted image: %v", err)
	}
	// Proves the resumed half was stitched onto the existing half correctly,
	// since a wrong offset would fail the checksum or corrupt the stream.
	if !bytes.Equal(got, m.payload) {
		t.Errorf("resumed image does not match payload (%d vs %d bytes)", len(got), len(m.payload))
	}
}

func TestRunChecksumMismatch(t *testing.T) {
	m := newFakeMirror(t, []byte("payload"))
	m.sum = strings.Repeat("00", sha256.Size) // advertise the wrong digest
	m.start(t)

	dir := t.TempDir()
	err := run("arm64", dir, 0)
	if err == nil {
		t.Fatal("expected a checksum mismatch error")
	}
	if !strings.Contains(err.Error(), "checksum mismatch") {
		t.Errorf("unexpected error: %v", err)
	}

	// The bad archive must be removed so a re-run starts clean.
	if _, err := os.Stat(filepath.Join(dir, testArchive)); !os.IsNotExist(err) {
		t.Errorf("expected corrupt archive to be deleted, stat err = %v", err)
	}
	// And no image should have been produced.
	if _, err := os.Stat(filepath.Join(dir, testImage)); !os.IsNotExist(err) {
		t.Errorf("expected no image to be written, stat err = %v", err)
	}
}

func TestRunCreatesMissingDir(t *testing.T) {
	m := newFakeMirror(t, []byte("payload"))
	m.start(t)

	dir := filepath.Join(t.TempDir(), "nested", "images")
	if err := run("arm64", dir, 0); err != nil {
		t.Fatalf("run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, testImage)); err != nil {
		t.Errorf("expected image in created directory: %v", err)
	}
}
