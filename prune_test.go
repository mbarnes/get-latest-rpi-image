package main

import (
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

// seedImages creates empty files in dir and returns dir for convenience.
func seedImages(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// listDir returns the sorted file names in dir.
func listDir(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestPruneKeepsNewestByName(t *testing.T) {
	dir := t.TempDir()
	seedImages(t, dir,
		"2024-03-13-raspios-bookworm-arm64-lite.img",
		"2026-12-11-raspios-trixie-arm64-lite.img",
		"2025-05-07-raspios-bookworm-arm64-lite.img",
		"2026-04-14-raspios-trixie-arm64-lite.img",
	)

	removed, err := pruneOldImages(dir, "arm64", 2, "")
	if err != nil {
		t.Fatalf("pruneOldImages: %v", err)
	}

	sort.Strings(removed)
	wantRemoved := []string{
		"2024-03-13-raspios-bookworm-arm64-lite.img",
		"2025-05-07-raspios-bookworm-arm64-lite.img",
	}
	if !equalStrings(removed, wantRemoved) {
		t.Errorf("removed = %v, want %v", removed, wantRemoved)
	}

	want := []string{
		"2026-04-14-raspios-trixie-arm64-lite.img",
		"2026-12-11-raspios-trixie-arm64-lite.img",
	}
	if got := listDir(t, dir); !equalStrings(got, want) {
		t.Errorf("remaining = %v, want %v", got, want)
	}
}

// The date in the name must win over the file's own mtime.
func TestPruneIgnoresFileTimestamps(t *testing.T) {
	dir := t.TempDir()
	oldByName := "2024-03-13-raspios-bookworm-arm64-lite.img"
	newByName := "2026-12-11-raspios-trixie-arm64-lite.img"
	seedImages(t, dir, oldByName, newByName)

	// Invert the timestamps: the older release is the most recently modified
	// file, so an mtime-based implementation would keep the wrong one.
	now := time.Now()
	if err := os.Chtimes(filepath.Join(dir, oldByName), now, now); err != nil {
		t.Fatal(err)
	}
	ago := now.Add(-365 * 24 * time.Hour)
	if err := os.Chtimes(filepath.Join(dir, newByName), ago, ago); err != nil {
		t.Fatal(err)
	}

	if _, err := pruneOldImages(dir, "arm64", 1, ""); err != nil {
		t.Fatalf("pruneOldImages: %v", err)
	}

	want := []string{newByName}
	if got := listDir(t, dir); !equalStrings(got, want) {
		t.Errorf("remaining = %v, want %v (date in name must beat mtime)", got, want)
	}
}

func TestPruneLeavesOtherArchesAndUnrelatedFiles(t *testing.T) {
	dir := t.TempDir()
	seedImages(t, dir,
		"2024-03-13-raspios-bookworm-arm64-lite.img",
		"2026-12-11-raspios-trixie-arm64-lite.img",
		// Other architecture: must survive an arm64 prune.
		"2020-01-01-raspios-buster-armhf-lite.img",
		// Unrelated files: must survive too.
		"notes.txt",
		"2024-03-13-raspios-bookworm-arm64-lite.img.xz",
		"custom-image.img",
	)

	if _, err := pruneOldImages(dir, "arm64", 1, ""); err != nil {
		t.Fatalf("pruneOldImages: %v", err)
	}

	want := []string{
		"2020-01-01-raspios-buster-armhf-lite.img",
		"2024-03-13-raspios-bookworm-arm64-lite.img.xz",
		"2026-12-11-raspios-trixie-arm64-lite.img",
		"custom-image.img",
		"notes.txt",
	}
	if got := listDir(t, dir); !equalStrings(got, want) {
		t.Errorf("remaining = %v, want %v", got, want)
	}
}

func TestPruneDisabledAndNoOpCases(t *testing.T) {
	names := []string{
		"2024-03-13-raspios-bookworm-arm64-lite.img",
		"2025-05-07-raspios-bookworm-arm64-lite.img",
		"2026-12-11-raspios-trixie-arm64-lite.img",
	}

	tests := []struct {
		name string
		keep int
	}{
		{"keep zero disables pruning", 0},
		{"negative keep disables pruning", -1},
		{"keep equals count", 3},
		{"keep exceeds count", 10},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			seedImages(t, dir, names...)

			removed, err := pruneOldImages(dir, "arm64", tt.keep, "")
			if err != nil {
				t.Fatalf("pruneOldImages: %v", err)
			}
			if len(removed) != 0 {
				t.Errorf("removed = %v, want nothing", removed)
			}
			if got := listDir(t, dir); len(got) != len(names) {
				t.Errorf("remaining = %v, want all %d files", got, len(names))
			}
		})
	}
}

// protect guards the image the current run just produced, even in the
// pathological case where the directory holds a future-dated file.
func TestPruneNeverRemovesProtectedImage(t *testing.T) {
	dir := t.TempDir()
	justDownloaded := "2026-12-11-raspios-trixie-arm64-lite.img"
	seedImages(t, dir,
		justDownloaded,
		"2099-01-01-raspios-trixie-arm64-lite.img",
		"2030-01-01-raspios-trixie-arm64-lite.img",
	)

	if _, err := pruneOldImages(dir, "arm64", 1, justDownloaded); err != nil {
		t.Fatalf("pruneOldImages: %v", err)
	}

	got := listDir(t, dir)
	want := []string{justDownloaded, "2099-01-01-raspios-trixie-arm64-lite.img"}
	sort.Strings(want)
	if !equalStrings(got, want) {
		t.Errorf("remaining = %v, want %v", got, want)
	}
}

func TestImagePatternMatching(t *testing.T) {
	p := imagePattern("arm64")

	match := []string{
		"2026-12-11-raspios-trixie-arm64-lite.img",
		"2024-03-13-raspios-bookworm-arm64-lite.img",
	}
	for _, n := range match {
		if !p.MatchString(n) {
			t.Errorf("expected %q to match", n)
		}
	}

	noMatch := []string{
		"2026-12-11-raspios-trixie-arm64-lite.img.xz",      // archive
		"2026-12-11-raspios-trixie-arm64-lite.img.partial", // in-progress extract
		"2026-12-11-raspios-trixie-armhf-lite.img",         // other arch
		"2026-12-11-raspios-trixie-arm64-full.img",         // not lite
		"raspios-trixie-arm64-lite.img",                    // no date
		"custom.img",
	}
	for _, n := range noMatch {
		if p.MatchString(n) {
			t.Errorf("expected %q not to match", n)
		}
	}
}
