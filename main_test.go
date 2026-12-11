package main

import "testing"

// Trimmed from the real index at
// https://downloads.raspberrypi.org/raspios_lite_arm64/images/
const indexPage = `<html><body><table>
<tr><td><a href="?C=N;O=D">Name</a></td></tr>
<tr><td><a href="/raspios_lite_arm64/images/">Parent Directory</a></td></tr>
<tr><td valign="top"><img src="/icons/folder.gif" alt="[DIR]"></td><td><a href="raspios_lite_arm64-2021-04-09/">raspios_lite_arm64-2021-04-09/</a></td><td align="right">2021-04-09 15:57  </td></tr>
<tr><td valign="top"><img src="/icons/folder.gif" alt="[DIR]"></td><td><a href="raspios_lite_arm64-2026-12-11/">raspios_lite_arm64-2026-12-11/</a></td><td align="right">2026-12-11 07:07  </td></tr>
<tr><td valign="top"><img src="/icons/folder.gif" alt="[DIR]"></td><td><a href="raspios_lite_arm64-2026-09-15/">raspios_lite_arm64-2026-09-15/</a></td><td align="right">2026-09-15 10:00  </td></tr>
</table></body></html>`

// Trimmed from the real release directory listing.
const releasePage = `<html><body><table>
<tr><td><a href="?C=S;O=A">Size</a></td></tr>
<tr><td><a href="/raspios_lite_arm64/images/">Parent Directory</a></td></tr>
<tr><td><a href="2026-12-11-raspios-trixie-arm64-lite.bmap">...</a></td></tr>
<tr><td><a href="2026-12-11-raspios-trixie-arm64-lite.img.xz">...</a></td></tr>
<tr><td><a href="2026-12-11-raspios-trixie-arm64-lite.img.xz.sha1">...</a></td></tr>
<tr><td><a href="2026-12-11-raspios-trixie-arm64-lite.img.xz.sha256">...</a></td></tr>
<tr><td><a href="2026-12-11-raspios-trixie-arm64-lite.img.xz.sig">...</a></td></tr>
<tr><td><a href="2026-12-11-raspios-trixie-arm64-lite.img.xz.torrent">...</a></td></tr>
<tr><td><a href="2026-12-11-raspios-trixie-arm64-lite.sbom.xz">...</a></td></tr>
</table></body></html>`

func TestPickLatestRelease(t *testing.T) {
	got, err := pickLatestRelease(indexPage, "arm64")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Newest wins even though it is not last in document order.
	if want := "raspios_lite_arm64-2026-12-11"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestPickLatestReleaseWrongArch(t *testing.T) {
	// An arm64 index must not satisfy a request for armhf.
	if _, err := pickLatestRelease(indexPage, "armhf"); err == nil {
		t.Error("expected an error for an architecture with no releases")
	}
}

func TestPickArchiveName(t *testing.T) {
	got, err := pickArchiveName(releasePage, "arm64")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Must be the archive itself, not .sha256/.sig/.torrent/.sbom.xz.
	if want := "2026-12-11-raspios-trixie-arm64-lite.img.xz"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestPickArchiveNameMissing(t *testing.T) {
	page := `<a href="2026-12-11-raspios-trixie-arm64-lite.img.xz.sha256">x</a>`
	if _, err := pickArchiveName(page, "arm64"); err == nil {
		t.Error("expected an error when only sibling files are listed")
	}
}

func TestParseSHA256(t *testing.T) {
	const sum = "90ecad90745ae6eaaed5d3ae1641496ad076d77a9117a752ed98afbbd6ad92d4"
	body := sum + "  2026-12-11-raspios-trixie-arm64-lite.img.xz\n"

	got, err := parseSHA256(body, "2026-12-11-raspios-trixie-arm64-lite.img.xz")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != sum {
		t.Errorf("got %q, want %q", got, sum)
	}
}

func TestParseSHA256BinaryMarker(t *testing.T) {
	const sum = "90ecad90745ae6eaaed5d3ae1641496ad076d77a9117a752ed98afbbd6ad92d4"
	body := sum + " *image.img.xz\n"

	got, err := parseSHA256(body, "image.img.xz")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != sum {
		t.Errorf("got %q, want %q", got, sum)
	}
}

func TestParseSHA256Errors(t *testing.T) {
	const sum = "90ecad90745ae6eaaed5d3ae1641496ad076d77a9117a752ed98afbbd6ad92d4"

	tests := []struct {
		name, body, file string
	}{
		{"wrong file", sum + "  other.img.xz\n", "image.img.xz"},
		{"truncated hash", "deadbeef  image.img.xz\n", "image.img.xz"},
		{"non-hex hash", "zz" + sum[2:] + "  image.img.xz\n", "image.img.xz"},
		{"empty body", "", "image.img.xz"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := parseSHA256(tt.body, tt.file); err == nil {
				t.Errorf("expected an error, got %q", got)
			}
		})
	}
}

func TestHumanBytes(t *testing.T) {
	tests := []struct {
		in   int64
		want string
	}{
		{0, "0 B"},
		{512, "512 B"},
		{1536, "1.5 KiB"},
		{549090824, "523.7 MiB"},
		{2 << 30, "2.0 GiB"},
		{3 << 40, "3.0 TiB"}, // TiB is the largest unit in the table
	}
	for _, tt := range tests {
		if got := humanBytes(tt.in); got != tt.want {
			t.Errorf("humanBytes(%d) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
