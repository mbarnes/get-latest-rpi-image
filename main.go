// Command get-latest-rpi-image downloads and extracts the latest Raspberry Pi
// OS Lite image, skipping the work if the extracted image is already on disk.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ulikunitz/xz"
)

// baseURLFormat is a variable rather than a constant so that tests can point
// the program at a local server.
var baseURLFormat = "https://downloads.raspberrypi.org/raspios_lite_%s/images/"

// metadataTimeout bounds the small HTML/checksum requests. The image download
// itself is not bounded by a deadline, only by the transport's idle timeouts.
const metadataTimeout = 60 * time.Second

// archPattern guards the architecture before it is interpolated into a URL.
var archPattern = regexp.MustCompile(`^[a-z0-9_]+$`)

var httpClient = &http.Client{
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		TLSHandshakeTimeout:   30 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       90 * time.Second,
	},
}

// keepFlag is the -keep value: how many images to retain after a successful
// download, or zero when the option is omitted, meaning keep all.
//
// It is a custom flag type only so that an explicit "-keep 0" can be
// rejected. With a plain flag.Int, zero is also the default, so the two are
// indistinguishable and the option could not be omitted.
type keepFlag int

func (k *keepFlag) String() string { return strconv.Itoa(int(*k)) }

func (k *keepFlag) Set(s string) error {
	n, err := strconv.Atoi(s)
	if err != nil {
		return fmt.Errorf("%q is not a number", s)
	}
	if n < 1 {
		return errors.New("must be 1 or more; omit -keep to keep all images")
	}
	*k = keepFlag(n)
	return nil
}

func main() {
	arch := flag.String("arch", "arm64", "Raspberry Pi OS architecture (e.g. arm64, armhf)")
	dir := flag.String("dir", "", "directory holding image files (default: current directory)")
	var keep keepFlag
	flag.Var(&keep, "keep", "after a successful download, keep only the N newest images\n"+
		"for this architecture, by the date in the file name")
	flag.Parse()

	if err := run(*arch, *dir, int(keep)); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

// run downloads the latest image for arch into dir. A keep of 1 or more prunes
// older images afterwards; anything less leaves them all in place.
func run(arch, dir string, keep int) error {
	if !archPattern.MatchString(arch) {
		return fmt.Errorf("invalid architecture %q", arch)
	}

	if dir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("determining current directory: %w", err)
		}
		dir = cwd
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("creating image directory: %w", err)
	}

	baseURL := fmt.Sprintf(baseURLFormat, arch)

	releaseURL, err := latestReleaseURL(baseURL, arch)
	if err != nil {
		return err
	}

	archiveName, err := imageArchiveName(releaseURL, arch)
	if err != nil {
		return err
	}

	// The extracted image is the artifact we care about: "<name>.img" for an
	// archive named "<name>.img.xz".
	imageName := strings.TrimSuffix(archiveName, ".xz")
	imagePath := filepath.Join(dir, imageName)

	if _, err := os.Stat(imagePath); err == nil {
		// Already up to date. Stay silent so that a cron job only produces
		// output on the runs that actually did something, and leave the
		// directory untouched: in particular, do not prune.
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("checking for %s: %w", imagePath, err)
	}

	fmt.Printf("Latest image: %s\n", imageName)

	archiveURL := releaseURL + archiveName
	archivePath := filepath.Join(dir, archiveName)

	wantSum, err := expectedSHA256(archiveURL+".sha256", archiveName)
	if err != nil {
		return err
	}

	gotSum, err := downloadArchive(archiveURL, archivePath)
	if err != nil {
		return err
	}

	if gotSum != wantSum {
		// Remove the bad download so that a re-run starts from scratch rather
		// than resuming on top of corrupt bytes.
		os.Remove(archivePath)
		return fmt.Errorf("checksum mismatch for %s: got %s, want %s", archiveName, gotSum, wantSum)
	}
	fmt.Printf("SHA256 verified: %s\n", gotSum)

	if err := extract(archivePath, imagePath); err != nil {
		return err
	}

	if err := os.Remove(archivePath); err != nil {
		return fmt.Errorf("removing %s: %w", archivePath, err)
	}

	fmt.Printf("Extracted to %s\n", imagePath)

	// Only reached once the new image is safely on disk. Every failure above
	// returns early, so a failed download never deletes an older image.
	removed, err := pruneOldImages(dir, arch, keep, imageName)
	for _, name := range removed {
		fmt.Printf("Removed old image %s\n", name)
	}
	return err
}

// imagePattern matches the extracted image files this tool produces for arch.
func imagePattern(arch string) *regexp.Regexp {
	return regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-raspios-[a-z0-9.]+-` +
		regexp.QuoteMeta(arch) + `-lite\.img$`)
}

// pruneOldImages deletes all but the keep newest images for arch in dir and
// returns the names it removed.
//
// Ordering is by the release date embedded in each file name, never by a
// filesystem timestamp, so re-downloading or copying a file around does not
// change which images are considered newest. keep <= 0 disables pruning, and
// the file named by protect is never removed. Only images matching this
// tool's own naming scheme for arch are candidates, so images for other
// architectures and unrelated files in the directory are left alone.
func pruneOldImages(dir, arch string, keep int, protect string) ([]string, error) {
	if keep <= 0 {
		return nil, nil
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", dir, err)
	}

	pattern := imagePattern(arch)
	var images []string
	for _, e := range entries {
		if !e.IsDir() && pattern.MatchString(e.Name()) {
			images = append(images, e.Name())
		}
	}

	// The names begin with a fixed-width YYYY-MM-DD date, so sorting them in
	// reverse lexical order puts the newest release first.
	sort.Sort(sort.Reverse(sort.StringSlice(images)))

	if len(images) <= keep {
		return nil, nil
	}

	var removed []string
	for _, name := range images[keep:] {
		if name == protect {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			return removed, fmt.Errorf("removing %s: %w", name, err)
		}
		removed = append(removed, name)
	}
	return removed, nil
}

// get issues a GET request with the given context and headers applied.
func get(ctx context.Context, url string, hdr map[string]string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	return httpClient.Do(req)
}

// fetchText retrieves a small document such as a directory listing or a
// checksum file.
func fetchText(url string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), metadataTimeout)
	defer cancel()

	resp, err := get(ctx, url, nil)
	if err != nil {
		return "", fmt.Errorf("fetching %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("fetching %s: unexpected status %s", url, resp.Status)
	}

	// Generous cap: these documents are listings and checksums, not images.
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", url, err)
	}
	return string(body), nil
}

var hrefPattern = regexp.MustCompile(`(?i)href="([^"]+)"`)

// hrefs extracts the link targets from an Apache-style directory listing.
func hrefs(page string) []string {
	matches := hrefPattern.FindAllStringSubmatch(page, -1)
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		out = append(out, m[1])
	}
	return out
}

// latestReleaseURL finds the most recent "raspios_lite_<arch>-YYYY-MM-DD/"
// subdirectory of the image index.
func latestReleaseURL(baseURL, arch string) (string, error) {
	page, err := fetchText(baseURL)
	if err != nil {
		return "", err
	}

	latest, err := pickLatestRelease(page, arch)
	if err != nil {
		return "", fmt.Errorf("%w at %s (is %q a valid architecture?)", err, baseURL, arch)
	}
	return baseURL + latest + "/", nil
}

// pickLatestRelease selects the newest "raspios_lite_<arch>-YYYY-MM-DD"
// directory name linked from an image index page.
func pickLatestRelease(page, arch string) (string, error) {
	// Dates are zero-padded, so lexical ordering matches chronological order.
	pattern := regexp.MustCompile(`^(raspios_lite_` + regexp.QuoteMeta(arch) + `-\d{4}-\d{2}-\d{2})/$`)

	var releases []string
	for _, href := range hrefs(page) {
		if m := pattern.FindStringSubmatch(href); m != nil {
			releases = append(releases, m[1])
		}
	}
	if len(releases) == 0 {
		return "", errors.New("no releases found")
	}

	sort.Strings(releases)
	return releases[len(releases)-1], nil
}

// imageArchiveName finds the "*-lite.img.xz" file within a release directory.
func imageArchiveName(releaseURL, arch string) (string, error) {
	page, err := fetchText(releaseURL)
	if err != nil {
		return "", err
	}

	name, err := pickArchiveName(page, arch)
	if err != nil {
		return "", fmt.Errorf("%w at %s", err, releaseURL)
	}
	return name, nil
}

// pickArchiveName selects the lite image archive linked from a release page.
func pickArchiveName(page, arch string) (string, error) {
	// Anchored so that sibling files such as ".img.xz.sha256" do not match.
	pattern := regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}-raspios-[a-z0-9.]+-` +
		regexp.QuoteMeta(arch) + `-lite\.img\.xz)$`)

	for _, href := range hrefs(page) {
		if m := pattern.FindStringSubmatch(href); m != nil {
			return m[1], nil
		}
	}
	return "", errors.New("no lite image archive found")
}

// expectedSHA256 reads a "<hash>  <filename>" checksum file and returns the
// hash recorded for the named file.
func expectedSHA256(url, filename string) (string, error) {
	body, err := fetchText(url)
	if err != nil {
		return "", err
	}

	sum, err := parseSHA256(body, filename)
	if err != nil {
		return "", fmt.Errorf("%w in %s", err, url)
	}
	return sum, nil
}

// parseSHA256 extracts the digest recorded for filename in the body of a
// sha256sum-style checksum file.
func parseSHA256(body, filename string) (string, error) {
	for _, line := range strings.Split(body, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		sum := strings.ToLower(fields[0])
		// The name may carry a "*" binary-mode marker.
		name := strings.TrimPrefix(fields[1], "*")
		if name != filename {
			continue
		}
		if len(sum) != hex.EncodedLen(sha256.Size) {
			return "", fmt.Errorf("malformed checksum %q", fields[0])
		}
		if _, err := hex.DecodeString(sum); err != nil {
			return "", fmt.Errorf("malformed checksum %q", fields[0])
		}
		return sum, nil
	}
	return "", fmt.Errorf("no checksum for %s", filename)
}

// downloadArchive fetches url into path, resuming a partial file if one is
// present, and returns the SHA-256 of the complete archive.
func downloadArchive(url, path string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return "", fmt.Errorf("opening %s: %w", path, err)
	}
	defer f.Close()

	// Hash whatever was already downloaded so the digest covers the whole file.
	hash := sha256.New()
	have, err := io.Copy(hash, f)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", path, err)
	}

	var hdr map[string]string
	if have > 0 {
		hdr = map[string]string{"Range": fmt.Sprintf("bytes=%d-", have)}
	}

	resp, err := get(context.Background(), url, hdr)
	if err != nil {
		return "", fmt.Errorf("downloading %s: %w", url, err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusPartialContent:
		fmt.Printf("Resuming download at %s\n", humanBytes(have))
	case resp.StatusCode == http.StatusOK:
		// The server ignored the range request (or there was nothing to
		// resume); start the file over from the beginning.
		if have > 0 {
			fmt.Println("Server did not honor resume, restarting download")
			if err := f.Truncate(0); err != nil {
				return "", fmt.Errorf("truncating %s: %w", path, err)
			}
			hash.Reset()
			have = 0
		}
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable:
		// Already have the whole file; fall through to the digest below.
		fmt.Println("Download already complete")
		return hex.EncodeToString(hash.Sum(nil)), nil
	default:
		return "", fmt.Errorf("downloading %s: unexpected status %s", url, resp.Status)
	}

	if _, err := f.Seek(have, io.SeekStart); err != nil {
		return "", fmt.Errorf("seeking in %s: %w", path, err)
	}

	total := have
	if resp.ContentLength >= 0 {
		total += resp.ContentLength
	} else {
		total = 0 // unknown
	}

	pr := &progressReader{r: resp.Body, done: have, total: total, label: "Downloading"}
	defer pr.finish()

	// Write to the file and the hash in one pass.
	if _, err := io.Copy(io.MultiWriter(f, hash), pr); err != nil {
		return "", fmt.Errorf("downloading %s: %w", url, err)
	}

	return hex.EncodeToString(hash.Sum(nil)), nil
}

// extract decompresses the xz archive at src into dst, writing to a temporary
// file so that an interrupted run never leaves a short image in place.
func extract(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("opening %s: %w", src, err)
	}
	defer in.Close()

	tmp := dst + ".partial"
	out, err := os.Create(tmp)
	if err != nil {
		return fmt.Errorf("creating %s: %w", tmp, err)
	}
	defer func() {
		out.Close()
		os.Remove(tmp) // no-op once the rename below has succeeded
	}()

	xzr, err := xz.NewReader(in)
	if err != nil {
		return fmt.Errorf("reading %s: %w", src, err)
	}

	pr := &progressReader{r: xzr, label: "Extracting"}
	if _, err := io.Copy(out, pr); err != nil {
		pr.finish()
		return fmt.Errorf("extracting %s: %w", src, err)
	}
	pr.finish()

	if err := out.Close(); err != nil {
		return fmt.Errorf("writing %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		return fmt.Errorf("renaming %s: %w", tmp, err)
	}
	return nil
}

// progressReader reports read progress to stderr, at most a few times a second.
type progressReader struct {
	r     io.Reader
	label string
	done  int64
	total int64 // 0 when unknown
	last  time.Time
	shown bool
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.done += int64(n)
	if time.Since(p.last) >= 200*time.Millisecond {
		p.last = time.Now()
		p.print()
	}
	return n, err
}

// showProgress reports whether stderr is a terminal. Under cron it is a pipe
// or a file, where the \r-based progress line is unreadable noise rather than
// a live indicator, so it is suppressed.
var showProgress = func() bool {
	fi, err := os.Stderr.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}()

func (p *progressReader) print() {
	if !showProgress {
		return
	}
	if p.total > 0 {
		fmt.Fprintf(os.Stderr, "\r%s: %s / %s (%.1f%%)   ",
			p.label, humanBytes(p.done), humanBytes(p.total),
			100*float64(p.done)/float64(p.total))
	} else {
		fmt.Fprintf(os.Stderr, "\r%s: %s   ", p.label, humanBytes(p.done))
	}
	p.shown = true
}

// finish emits the final tally and ends the progress line.
func (p *progressReader) finish() {
	p.print()
	if p.shown {
		fmt.Fprintln(os.Stderr)
	}
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 3; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGT"[exp])
}
